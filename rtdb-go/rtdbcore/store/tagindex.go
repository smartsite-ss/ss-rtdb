// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// Persistent inverted tag index: `{database}/tag-index.json` (derived cache, mirrors the Node
// core/src/tag-index.ts module). Entries map each `(tagKey, tagValue)` pair to the sorted metric
// names carrying it; the stored fingerprint ties the cache to the metrics.json it was built from.
const (
	// TagIndexFileName is the tag index file name under the database directory.
	TagIndexFileName = "tag-index.json"
	// TagIndexVersion is the tag index format version written by this implementation.
	TagIndexVersion = 1
	// TagIndexMaxBytes bounds the tag index file size accepted on read.
	TagIndexMaxBytes int64 = 64 * 1024 * 1024
)

// TagIndexEntry is one inverted index entry.
type TagIndexEntry struct {
	Key     string
	Value   string
	Metrics []string
}

// TagIndexRecord is the parsed tag index document.
type TagIndexRecord struct {
	Version     int
	Database    string
	Fingerprint string
	Entries     []TagIndexEntry
}

// TagIndexFilePath returns `{databaseDirectory}/tag-index.json`.
func TagIndexFilePath(databaseDirectory string) string {
	return filepath.Join(databaseDirectory, TagIndexFileName)
}

// BuildTagIndex builds the inverted index from a validated database metrics record.
func BuildTagIndex(record DatabaseMetricsFileRecord) TagIndexRecord {
	type bucket struct {
		key     string
		value   string
		metrics map[string]struct{}
	}
	buckets := map[string]*bucket{}
	for _, info := range record.MetricInfo {
		for key, value := range info.Tags {
			bucketKey := key + "\x00" + value
			existing, found := buckets[bucketKey]
			if !found {
				existing = &bucket{key: key, value: value, metrics: map[string]struct{}{}}
				buckets[bucketKey] = existing
			}
			existing.metrics[info.Name] = struct{}{}
		}
	}
	entries := make([]TagIndexEntry, 0, len(buckets))
	for _, item := range buckets {
		metrics := make([]string, 0, len(item.metrics))
		for name := range item.metrics {
			metrics = append(metrics, name)
		}
		sort.Slice(metrics, func(left, right int) bool { return metrics[left] < metrics[right] })
		entries = append(entries, TagIndexEntry{Key: item.key, Value: item.value, Metrics: metrics})
	}
	sort.Slice(entries, func(left, right int) bool {
		if entries[left].Key != entries[right].Key {
			return entries[left].Key < entries[right].Key
		}
		return entries[left].Value < entries[right].Value
	})
	return TagIndexRecord{
		Version:     TagIndexVersion,
		Database:    record.Database,
		Fingerprint: record.Fingerprint,
		Entries:     entries,
	}
}

// EncodeTagIndexFile serializes the tag index canonically (byte-identical with the Node encoder).
func EncodeTagIndexFile(record TagIndexRecord) []byte {
	buffer := make([]byte, 0, 128+len(record.Entries)*48)
	buffer = append(buffer, `{"version":`...)
	buffer = strconv.AppendInt(buffer, int64(record.Version), 10)
	buffer = append(buffer, `,"database":`...)
	buffer = appendCanonicalJSONString(buffer, record.Database)
	buffer = append(buffer, `,"fingerprint":`...)
	buffer = appendCanonicalJSONString(buffer, record.Fingerprint)
	buffer = append(buffer, `,"entries":[`...)
	for index, entry := range record.Entries {
		if index > 0 {
			buffer = append(buffer, ',')
		}
		buffer = append(buffer, `{"key":`...)
		buffer = appendCanonicalJSONString(buffer, entry.Key)
		buffer = append(buffer, `,"value":`...)
		buffer = appendCanonicalJSONString(buffer, entry.Value)
		buffer = append(buffer, `,"metrics":[`...)
		for metricIndex, metric := range entry.Metrics {
			if metricIndex > 0 {
				buffer = append(buffer, ',')
			}
			buffer = appendCanonicalJSONString(buffer, metric)
		}
		buffer = append(buffer, "]}"...)
	}
	buffer = append(buffer, "]}"...)
	return buffer
}

// ReadValidTagIndexFile reads and validates `{databaseDirectory}/tag-index.json`; ok=false when
// missing, unreadable, too large or malformed.
func ReadValidTagIndexFile(databaseDirectory string, database string) (TagIndexRecord, bool) {
	filePath := filepath.Join(databaseDirectory, TagIndexFileName)
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > TagIndexMaxBytes {
		return TagIndexRecord{}, false
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		return TagIndexRecord{}, false
	}
	var parsed map[string]any
	if err := json.Unmarshal(content, &parsed); err != nil || parsed == nil {
		return TagIndexRecord{}, false
	}
	return validateTagIndexRecord(parsed, database)
}

func validateTagIndexRecord(parsed map[string]any, database string) (TagIndexRecord, bool) {
	rawVersion, isNumber := parsed["version"].(float64)
	if !isNumber || int(rawVersion) != TagIndexVersion || rawVersion != float64(int(rawVersion)) {
		return TagIndexRecord{}, false
	}
	recordDatabase, isString := parsed["database"].(string)
	if !isString || recordDatabase != database {
		return TagIndexRecord{}, false
	}
	fingerprint, isString := parsed["fingerprint"].(string)
	if !isString || len(fingerprint) != 64 {
		return TagIndexRecord{}, false
	}
	for index := 0; index < len(fingerprint); index++ {
		character := fingerprint[index]
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return TagIndexRecord{}, false
		}
	}
	rawEntries, isArray := parsed["entries"].([]any)
	if !isArray {
		return TagIndexRecord{}, false
	}
	entries := make([]TagIndexEntry, 0, len(rawEntries))
	var previousKey, previousValue string
	hasPrevious := false
	for _, rawEntry := range rawEntries {
		item, isObject := rawEntry.(map[string]any)
		if !isObject {
			return TagIndexRecord{}, false
		}
		key, keyOK := item["key"].(string)
		value, valueOK := item["value"].(string)
		if !keyOK || !valueOK {
			return TagIndexRecord{}, false
		}
		if hasPrevious {
			if previousKey > key || (previousKey == key && previousValue >= value) {
				return TagIndexRecord{}, false
			}
		}
		rawMetrics, metricsOK := item["metrics"].([]any)
		if !metricsOK {
			return TagIndexRecord{}, false
		}
		metrics := make([]string, 0, len(rawMetrics))
		previousMetric := ""
		hasMetric := false
		for _, rawMetric := range rawMetrics {
			metric, metricOK := rawMetric.(string)
			if !metricOK {
				return TagIndexRecord{}, false
			}
			if hasMetric && previousMetric >= metric {
				return TagIndexRecord{}, false
			}
			metrics = append(metrics, metric)
			previousMetric = metric
			hasMetric = true
		}
		entries = append(entries, TagIndexEntry{Key: key, Value: value, Metrics: metrics})
		previousKey = key
		previousValue = value
		hasPrevious = true
	}
	return TagIndexRecord{Version: TagIndexVersion, Database: database, Fingerprint: fingerprint, Entries: entries}, true
}

// WriteTagIndexFile writes tag-index.json atomically when the content differs; write failures are
// logged and reported as false (derived cache).
func WriteTagIndexFile(filePath string, record TagIndexRecord) bool {
	content := EncodeTagIndexFile(record)
	if existing, err := os.ReadFile(filePath); err == nil && bytes.Equal(existing, content) {
		return true
	}
	if err := atomicWriteFile(filePath, content); err != nil {
		return false
	}
	return true
}

// QueryTagIndex returns the metric names matching all (key, value) pairs (AND), sorted by UTF-8 bytes.
// The cache is rebuilt from record and written back when missing or tied to another fingerprint.
func QueryTagIndex(databaseDirectory string, record DatabaseMetricsFileRecord, filter [][2]string) []string {
	index, ok := ReadValidTagIndexFile(databaseDirectory, record.Database)
	if !ok || index.Fingerprint != record.Fingerprint {
		index = BuildTagIndex(record)
		if info, err := os.Stat(databaseDirectory); err == nil && info.IsDir() {
			WriteTagIndexFile(TagIndexFilePath(databaseDirectory), index)
		}
	}
	lookup := make(map[string][]string, len(index.Entries))
	for _, entry := range index.Entries {
		lookup[entry.Key+"\x00"+entry.Value] = entry.Metrics
	}
	var candidates []string
	for filterIndex, pair := range filter {
		matches, found := lookup[pair[0]+"\x00"+pair[1]]
		if !found {
			return []string{}
		}
		if filterIndex == 0 {
			candidates = append([]string(nil), matches...)
			continue
		}
		allowed := make(map[string]struct{}, len(matches))
		for _, name := range matches {
			allowed[name] = struct{}{}
		}
		filtered := candidates[:0]
		for _, name := range candidates {
			if _, ok := allowed[name]; ok {
				filtered = append(filtered, name)
			}
		}
		candidates = filtered
		if len(candidates) == 0 {
			return []string{}
		}
	}
	sort.Slice(candidates, func(left, right int) bool { return candidates[left] < candidates[right] })
	return candidates
}
