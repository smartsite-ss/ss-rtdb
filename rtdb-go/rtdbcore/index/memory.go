// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package index keeps the read-side views of a database: an immutable snapshot of the block map
// (one entry per block, grouped by metric) and a byte-bounded LRU of decoded blocks. The snapshot
// is rebuilt from the segment indexes when the writer commits new blocks; blocks are append-only,
// so a decoded block never becomes stale and the LRU needs no per-block invalidation.
package index

import (
	"container/list"
	"sort"
	"sync"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/codec"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/store"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"
)

// Snapshot is one database's block map at a point in time. It is read-only once built and safe for
// concurrent readers.
type Snapshot struct {
	database string
	blocks   []store.BlockRef
	offsets  map[string]blockRange
	metrics  []string
}

// blockRange is the half-open slice of `blocks` holding one metric's blocks.
type blockRange struct {
	start int
	end   int
}

// Build scans every segment of a database and groups the resulting block references by metric.
// Blocks of one metric are ordered by (TimestampMin, DateNumber, Sequence, Offset), which is the
// order a merge cursor needs: within a metric the segment order and the day order agree.
func Build(dataDir string, database string) (*Snapshot, error) {
	refs, err := store.ScanBlockRefs(dataDir, database)
	if err != nil {
		return nil, err
	}
	sort.Slice(refs, func(left, right int) bool {
		return lessBlockRef(refs[left], refs[right])
	})
	snapshot := &Snapshot{
		database: database,
		blocks:   refs,
		offsets:  make(map[string]blockRange, 16),
		metrics:  make([]string, 0, 16),
	}
	for position := 0; position < len(refs); {
		metric := refs[position].MetricName
		end := position
		for end < len(refs) && refs[end].MetricName == metric {
			end++
		}
		snapshot.offsets[metric] = blockRange{start: position, end: end}
		snapshot.metrics = append(snapshot.metrics, metric)
		position = end
	}
	return snapshot, nil
}

func lessBlockRef(left store.BlockRef, right store.BlockRef) bool {
	if left.MetricName != right.MetricName {
		return left.MetricName < right.MetricName
	}
	if left.TimestampMin != right.TimestampMin {
		return left.TimestampMin < right.TimestampMin
	}
	if left.TimestampMax != right.TimestampMax {
		return left.TimestampMax < right.TimestampMax
	}
	if left.DateNumber != right.DateNumber {
		return left.DateNumber < right.DateNumber
	}
	if left.Sequence != right.Sequence {
		return left.Sequence < right.Sequence
	}
	return left.Offset < right.Offset
}

// Database returns the database this snapshot describes.
func (s *Snapshot) Database() string { return s.database }

// Metrics returns the metric names in ascending order.
func (s *Snapshot) Metrics() []string {
	out := make([]string, len(s.metrics))
	copy(out, s.metrics)
	return out
}

// BlockCount returns how many blocks the snapshot holds.
func (s *Snapshot) BlockCount() int { return len(s.blocks) }

// HasMetric reports whether the snapshot holds at least one block of the metric.
func (s *Snapshot) HasMetric(metric string) bool {
	_, ok := s.offsets[metric]
	return ok
}

// BlocksOf returns every block of one metric ordered by start timestamp.
func (s *Snapshot) BlocksOf(metric string) []store.BlockRef {
	window, ok := s.offsets[metric]
	if !ok {
		return nil
	}
	return s.blocks[window.start:window.end]
}

// Locate returns the blocks of one metric that overlap the inclusive time range [start, end].
// Adjacent blocks of a metric are sorted by TimestampMin, so the scan stops at the first block
// that starts after `end`.
func (s *Snapshot) Locate(metric string, start int64, end int64) []store.BlockRef {
	window, ok := s.offsets[metric]
	if !ok {
		return nil
	}
	out := make([]store.BlockRef, 0, 8)
	for position := window.start; position < window.end; position++ {
		block := s.blocks[position]
		if block.TimestampMin > end {
			break
		}
		if block.TimestampMax < start {
			continue
		}
		out = append(out, block)
	}
	return out
}

// Summaries aggregates the block map into per-metric summaries (first/last timestamp and value
// type). The value type comes from the block header probe, so no payload is decoded.
func (s *Snapshot) Summaries() []types.MetricSummary {
	out := make([]types.MetricSummary, 0, len(s.metrics))
	for _, metric := range s.metrics {
		window := s.offsets[metric]
		summary := types.MetricSummary{
			Metric:    metric,
			FirstTs:   s.blocks[window.start].TimestampMin,
			LastTs:    s.blocks[window.start].TimestampMax,
			ValueType: types.ValueType(s.blocks[window.start].ValueType),
		}
		for position := window.start + 1; position < window.end; position++ {
			block := s.blocks[position]
			if block.TimestampMin < summary.FirstTs {
				summary.FirstTs = block.TimestampMin
			}
			if block.TimestampMax > summary.LastTs {
				summary.LastTs = block.TimestampMax
			}
		}
		out = append(out, summary)
	}
	return out
}

// BlockKey identifies one decoded block. Blocks are append-only, so the offset alone is stable.
type BlockKey struct {
	Database   string
	DateNumber uint32
	Sequence   int
	Offset     uint64
}

// DecodedBlock is a decoded block payload plus the block-level receive window.
type DecodedBlock struct {
	Timestamps []int64
	Values     codec.Values
	Quality    []uint8
	Received   *types.ReceivedWindow
}

type cacheEntry struct {
	key   BlockKey
	block DecodedBlock
	size  int64
}

// Cache is a byte-bounded LRU of decoded blocks. A nil *Cache is valid and never caches anything,
// which keeps the decoder call sites free of nil checks.
type Cache struct {
	mu       sync.Mutex
	maxBytes int64
	bytes    int64
	entries  map[BlockKey]*list.Element
	order    *list.List
}

// NewCache returns a cache holding at most maxBytes of decoded blocks.
func NewCache(maxBytes int64) *Cache {
	return &Cache{
		maxBytes: maxBytes,
		entries:  make(map[BlockKey]*list.Element, 64),
		order:    list.New(),
	}
}

// Get returns a cached block and promotes it to the front of the LRU.
func (c *Cache) Get(key BlockKey) (DecodedBlock, bool) {
	if c == nil {
		return DecodedBlock{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.entries[key]
	if !ok {
		return DecodedBlock{}, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*cacheEntry).block, true
}

// Put stores a decoded block, evicting least recently used entries to stay under the budget.
func (c *Cache) Put(key BlockKey, block DecodedBlock) {
	if c == nil {
		return
	}
	size := decodedBlockBytes(block)
	if size <= 0 || size > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.entries[key]; ok {
		c.order.Remove(element)
		c.bytes -= element.Value.(*cacheEntry).size
		delete(c.entries, key)
	}
	element := c.order.PushFront(&cacheEntry{key: key, block: block, size: size})
	c.entries[key] = element
	c.bytes += size
	for c.bytes > c.maxBytes {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		entry := oldest.Value.(*cacheEntry)
		c.order.Remove(oldest)
		delete(c.entries, entry.key)
		c.bytes -= entry.size
	}
}

// Bytes reports the bytes currently held by the cache.
func (c *Cache) Bytes() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

// InvalidateDatabase drops every cached block of one database (used after retention deletes days).
func (c *Cache) InvalidateDatabase(database string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, element := range c.entries {
		if key.Database != database {
			continue
		}
		entry := element.Value.(*cacheEntry)
		c.order.Remove(element)
		c.bytes -= entry.size
		delete(c.entries, key)
	}
}

func decodedBlockBytes(block DecodedBlock) int64 {
	size := int64(len(block.Timestamps)) * 8
	switch block.Values.Type {
	case codec.TypeFloat64:
		size += int64(len(block.Values.F64)) * 8
	case codec.TypeInt64:
		size += int64(len(block.Values.I64)) * 8
	case codec.TypeBool:
		size += int64(len(block.Values.Bool))
	case codec.TypeString:
		for _, value := range block.Values.Str {
			size += int64(len(value)) + 16
		}
	}
	size += int64(len(block.Quality))
	if block.Received != nil {
		size += 16
	}
	return size
}
