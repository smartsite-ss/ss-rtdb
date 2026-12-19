// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"time"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
)

// maxMetricCountAttempts bounds how many times MetricCount retries when writes race with the disk
// scan. New metric names are rare, so repeated retries only happen under extreme concurrent
// high-cardinality writes; the last attempt returns the best estimate instead of blocking forever.
const maxMetricCountAttempts = 8

// metricCountEntry caches the distinct metric-name union of one database. The caller must hold
// writeMu when reading or writing this entry.
type metricCountEntry struct {
	generation      int64
	dateNumbers     []uint32
	today           uint32
	activeDay       uint32
	committedBlocks int64
	names           map[string]struct{}
}

// MetricMetadataRebuildOptions selects the inclusive day range of RebuildMetricMetadata (nil side =
// unbounded).
type MetricMetadataRebuildOptions struct {
	StartDay *uint32
	EndDay   *uint32
}

// MetricMetadataRebuildResult is the result of RebuildMetricMetadata (fields match the Node result).
type MetricMetadataRebuildResult struct {
	Database    string   `json:"database"`
	StartDay    *uint32  `json:"startDay"`
	EndDay      *uint32  `json:"endDay"`
	RebuiltDays []uint32 `json:"rebuiltDays"`
	MetricCount int      `json:"metricCount"`
}

// MetricCount returns the distinct metric (tag) count of a database: the union stored in
// `{database}/metrics.json` (aggregated from every persisted day sidecar) plus the runtime overlay
// for today's day and the active segment's day and metrics still held in the write buffer. Archived
// and retention-deleted day directories are absent and therefore excluded. The result equals
// ListMetrics(database)'s length.
//
// Fast path: validate metrics.json (structure / version / sort order / database fingerprint) and
// compare its day set with the existing non-empty, non-active/non-today day directories; the union is
// used directly without reading day sidecars. Missing / invalid / stale metadata, or a database not
// yet verified in this session, triggers a rebuild from the day sidecars (invalid days rebuilt from
// segments) that cascades the day files into metrics.json in the same operation.
//
// The disk scan runs without holding writeMu so a cold rebuild never blocks writers; new metric
// names, day-directory changes, committed blocks, today/active-day changes and metadata invalidations
// during the scan trigger a retry under a dedicated serialization mutex (metricCountScanMu).
func (e *Engine) MetricCount(ctx context.Context, database string) (int, error) {
	if err := e.ready(ctx); err != nil {
		return 0, err
	}
	if !store.ValidateDatabaseName(database) {
		return 0, rtdberrors.New(rtdberrors.CodeInternal, "engine: invalid database name %q", database)
	}

	e.metricCountScanMu.Lock()
	defer e.metricCountScanMu.Unlock()

	for attempt := 0; attempt < maxMetricCountAttempts; attempt++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: metric count canceled")
			}
		}

		today := format.DateNumberFromTimestamp(time.Now().UnixMilli())
		e.writeMu.Lock()
		dateNumbers, err := store.ListDayDirectories(e.dataDir, database)
		if err != nil {
			e.writeMu.Unlock()
			return 0, err
		}
		generation := int64(0)
		var buffered []string
		activeDay := uint32(0)
		committedBlocks := int64(0)
		if context, ok := e.existingDatabase(database); ok {
			generation = context.metricGeneration
			buffered = context.writer.bufferedMetricNames()
			committedBlocks = context.writer.committedBlocks
			if day := context.writer.appender.ActiveDay(); day != 0 {
				activeDay = day
			}
		}
		if entry, ok := e.metricCounts[database]; ok && entry.generation == generation &&
			entry.today == today && entry.activeDay == activeDay &&
			entry.committedBlocks == committedBlocks && equalUint32Slices(entry.dateNumbers, dateNumbers) {
			count := len(entry.names)
			e.writeMu.Unlock()
			return count, nil
		}
		verified := e.metricMetadataVerified[database]
		epoch := e.metricMetadataEpoch[database]
		e.writeMu.Unlock()

		excluded := map[uint32]struct{}{today: {}}
		if activeDay != 0 {
			excluded[activeDay] = struct{}{}
		}
		persistedDays := make([]uint32, 0, len(dateNumbers))
		for _, dateNumber := range dateNumbers {
			if _, isExcluded := excluded[dateNumber]; isExcluded {
				continue
			}
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return 0, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: metric count canceled")
				}
			}
			hasSegments, err := store.DayDirectoryHasSegmentFiles(e.dayDirectoryPath(database, dateNumber), dateNumber)
			if err != nil {
				return 0, err
			}
			if hasSegments {
				persistedDays = append(persistedDays, dateNumber)
			}
		}

		databaseDirectory := filepath.Join(e.dataDir, database)
		existingRecord, recordValid := store.ReadValidDatabaseMetricsFile(databaseDirectory, database)
		datesMatch := recordValid && len(existingRecord.Days) == len(persistedDays)
		if datesMatch {
			for index, entry := range existingRecord.Days {
				if entry.Day != persistedDays[index] {
					datesMatch = false
					break
				}
			}
		}

		var baseMetrics []string
		persisted := true
		if recordValid && datesMatch && verified {
			baseMetrics = existingRecord.Metrics
		} else {
			refresh, err := e.refreshMetricMetadataForDatabase(database, excluded, nil)
			if err != nil {
				return 0, err
			}
			baseMetrics = refresh.Record.Metrics
			persisted = refresh.Persisted
		}

		names := make(map[string]struct{}, len(baseMetrics)+len(buffered)+16)
		for _, metric := range baseMetrics {
			names[metric] = struct{}{}
		}
		for _, metric := range buffered {
			names[metric] = struct{}{}
		}
		for _, dateNumber := range dateNumbers {
			if _, isExcluded := excluded[dateNumber]; !isExcluded {
				continue
			}
			hasSegments, err := store.DayDirectoryHasSegmentFiles(e.dayDirectoryPath(database, dateNumber), dateNumber)
			if err != nil {
				return 0, err
			}
			if !hasSegments {
				continue
			}
			snapshot, err := store.ReadDayMetricsFromSegments(store.DayMetricsSegmentReadOptions{
				DataDir:    e.dataDir,
				Database:   database,
				DateNumber: dateNumber,
			})
			if err != nil {
				return 0, err
			}
			for _, metric := range snapshot.Metrics {
				names[metric] = struct{}{}
			}
		}

		currentToday := format.DateNumberFromTimestamp(time.Now().UnixMilli())
		e.writeMu.Lock()
		currentDays, err := store.ListDayDirectories(e.dataDir, database)
		if err != nil {
			e.writeMu.Unlock()
			return 0, err
		}
		currentGeneration := int64(0)
		var currentBuffered []string
		currentActiveDay := uint32(0)
		currentCommitted := int64(0)
		if context, ok := e.existingDatabase(database); ok {
			currentGeneration = context.metricGeneration
			currentBuffered = context.writer.bufferedMetricNames()
			currentCommitted = context.writer.committedBlocks
			if day := context.writer.appender.ActiveDay(); day != 0 {
				currentActiveDay = day
			}
		}
		consistent := equalUint32Slices(currentDays, dateNumbers) && currentGeneration == generation &&
			currentCommitted == committedBlocks && currentActiveDay == activeDay &&
			currentToday == today && e.metricMetadataEpoch[database] == epoch
		if consistent || attempt == maxMetricCountAttempts-1 {
			for _, metric := range currentBuffered {
				names[metric] = struct{}{}
			}
			if consistent {
				if persisted {
					e.metricMetadataVerified[database] = true
				} else {
					delete(e.metricMetadataVerified, database)
				}
				e.metricCounts[database] = &metricCountEntry{
					generation:      generation,
					dateNumbers:     append([]uint32(nil), dateNumbers...),
					today:           today,
					activeDay:       activeDay,
					committedBlocks: committedBlocks,
					names:           names,
				}
			}
			count := len(names)
			e.writeMu.Unlock()
			return count, nil
		}
		e.writeMu.Unlock()
	}
	return 0, nil
}

// RebuildMetricMetadata rebuilds the derived metric metadata of a database, optionally limited to an
// inclusive day range. Days inside the range are force-rebuilt from segments (existing day sidecars
// ignored); days outside the range reuse valid day sidecars and are rebuilt only when missing or
// invalid. Today and the active segment's day are never persisted but still reflected in the returned
// metric count. `metrics.json` is rewritten atomically and engine caches are cleared. Idempotent and
// crash-safe.
func (e *Engine) RebuildMetricMetadata(ctx context.Context, database string, options MetricMetadataRebuildOptions) (MetricMetadataRebuildResult, error) {
	if err := e.ready(ctx); err != nil {
		return MetricMetadataRebuildResult{}, err
	}
	if !store.ValidateDatabaseName(database) {
		return MetricMetadataRebuildResult{}, rtdberrors.New(rtdberrors.CodeInternal, "engine: invalid database name %q", database)
	}
	if err := validateMetricMetadataDay(options.StartDay, "startDay"); err != nil {
		return MetricMetadataRebuildResult{}, err
	}
	if err := validateMetricMetadataDay(options.EndDay, "endDay"); err != nil {
		return MetricMetadataRebuildResult{}, err
	}
	if options.StartDay != nil && options.EndDay != nil && *options.StartDay > *options.EndDay {
		return MetricMetadataRebuildResult{}, rtdberrors.New(rtdberrors.CodeInvalidRange,
			"engine: startDay must not be after endDay: %d > %d", *options.StartDay, *options.EndDay)
	}

	e.metricCountScanMu.Lock()
	defer e.metricCountScanMu.Unlock()
	e.writeMu.Lock()
	defer e.writeMu.Unlock()

	today := format.DateNumberFromTimestamp(time.Now().UnixMilli())
	excluded := map[uint32]struct{}{today: {}}
	activeDay := uint32(0)
	if day, ok := e.activeSegmentDay(database); ok {
		activeDay = day
		excluded[day] = struct{}{}
	}
	existingDays, err := store.ListDayDirectories(e.dataDir, database)
	if err != nil {
		return MetricMetadataRebuildResult{}, err
	}
	selectedDays := make([]uint32, 0, len(existingDays))
	forcedDays := make(map[uint32]struct{})
	for _, dateNumber := range existingDays {
		if options.StartDay != nil && dateNumber < *options.StartDay {
			continue
		}
		if options.EndDay != nil && dateNumber > *options.EndDay {
			continue
		}
		selectedDays = append(selectedDays, dateNumber)
		if _, isExcluded := excluded[dateNumber]; !isExcluded {
			forcedDays[dateNumber] = struct{}{}
		}
	}
	rebuiltSet := make(map[uint32]struct{})
	for _, dateNumber := range selectedDays {
		if _, isExcluded := excluded[dateNumber]; !isExcluded {
			continue
		}
		// Today / active day: rebuild from segments for the result only (never persist a sidecar).
		hasSegments, err := store.DayDirectoryHasSegmentFiles(e.dayDirectoryPath(database, dateNumber), dateNumber)
		if err != nil {
			return MetricMetadataRebuildResult{}, err
		}
		if hasSegments {
			if _, err := store.ReadDayMetricsFromSegments(store.DayMetricsSegmentReadOptions{
				DataDir:    e.dataDir,
				Database:   database,
				DateNumber: dateNumber,
			}); err != nil {
				return MetricMetadataRebuildResult{}, err
			}
		}
		rebuiltSet[dateNumber] = struct{}{}
	}
	refresh, err := e.refreshMetricMetadataForDatabase(database, excluded, forcedDays)
	if err != nil {
		return MetricMetadataRebuildResult{}, err
	}
	for _, dateNumber := range refresh.RebuiltDays {
		rebuiltSet[dateNumber] = struct{}{}
	}
	for _, dateNumber := range selectedDays {
		if _, isExcluded := excluded[dateNumber]; !isExcluded {
			rebuiltSet[dateNumber] = struct{}{}
		}
	}
	rebuiltDays := make([]uint32, 0, len(rebuiltSet))
	for dateNumber := range rebuiltSet {
		rebuiltDays = append(rebuiltDays, dateNumber)
	}
	sort.Slice(rebuiltDays, func(left, right int) bool { return rebuiltDays[left] < rebuiltDays[right] })

	delete(e.metricCounts, database)
	delete(e.metricSnapshots, database)
	if refresh.Persisted {
		e.metricMetadataVerified[database] = true
	} else {
		delete(e.metricMetadataVerified, database)
	}

	names := make(map[string]struct{}, len(refresh.Record.Metrics)+16)
	for _, metric := range refresh.Record.Metrics {
		names[metric] = struct{}{}
	}
	for _, dateNumber := range existingDays {
		if _, isExcluded := excluded[dateNumber]; !isExcluded {
			continue
		}
		hasSegments, err := store.DayDirectoryHasSegmentFiles(e.dayDirectoryPath(database, dateNumber), dateNumber)
		if err != nil {
			return MetricMetadataRebuildResult{}, err
		}
		if !hasSegments {
			continue
		}
		snapshot, err := store.ReadDayMetricsFromSegments(store.DayMetricsSegmentReadOptions{
			DataDir:    e.dataDir,
			Database:   database,
			DateNumber: dateNumber,
		})
		if err != nil {
			return MetricMetadataRebuildResult{}, err
		}
		for _, metric := range snapshot.Metrics {
			names[metric] = struct{}{}
		}
	}
	generation := int64(0)
	committedBlocks := int64(0)
	if context, ok := e.existingDatabase(database); ok {
		generation = context.metricGeneration
		committedBlocks = context.writer.committedBlocks
		for _, metric := range context.writer.bufferedMetricNames() {
			names[metric] = struct{}{}
		}
	}
	e.metricCounts[database] = &metricCountEntry{
		generation:      generation,
		dateNumbers:     append([]uint32(nil), existingDays...),
		today:           today,
		activeDay:       activeDay,
		committedBlocks: committedBlocks,
		names:           names,
	}
	return MetricMetadataRebuildResult{
		Database:    database,
		StartDay:    options.StartDay,
		EndDay:      options.EndDay,
		RebuiltDays: rebuiltDays,
		MetricCount: len(names),
	}, nil
}

func validateMetricMetadataDay(day *uint32, fieldName string) error {
	if day == nil {
		return nil
	}
	if *day < 10000101 || *day > 99991231 {
		return rtdberrors.New(rtdberrors.CodeInvalidRange,
			"engine: %s must be a valid yyyyMMdd day in local time: %d", fieldName, *day)
	}
	if _, err := format.TimestampFromDateNumber(*day); err != nil {
		return rtdberrors.New(rtdberrors.CodeInvalidRange,
			"engine: %s must be a valid yyyyMMdd day in local time: %d", fieldName, *day)
	}
	return nil
}

func (e *Engine) dayDirectoryPath(database string, dateNumber uint32) string {
	return filepath.Join(e.dataDir, database, fmt.Sprintf("%08d", dateNumber))
}

// refreshMetricMetadataForDatabase refreshes the day sidecars + database-level metadata of one
// database through the store helper.
func (e *Engine) refreshMetricMetadataForDatabase(
	database string,
	excludedDays map[uint32]struct{},
	forcedDays map[uint32]struct{},
) (store.DatabaseMetricsRefreshResult, error) {
	return store.RefreshDatabaseMetrics(store.DatabaseMetricsRefreshOptions{
		DataDir:      e.dataDir,
		Database:     database,
		ExcludedDays: excludedDays,
		ForcedDays:   forcedDays,
		Persist:      true,
	})
}

// tryRefreshDatabaseMetricsLocked rebuilds the database-level metadata immediately after a
// structural change (restore, retention deletion). The caller holds writeMu. Fails soft: caches and
// verification are cleared so the next metric count retries.
func (e *Engine) tryRefreshDatabaseMetricsLocked(database string) {
	today := format.DateNumberFromTimestamp(time.Now().UnixMilli())
	excluded := map[uint32]struct{}{today: {}}
	if activeDay, ok := e.activeSegmentDay(database); ok {
		excluded[activeDay] = struct{}{}
	}
	refresh, err := e.refreshMetricMetadataForDatabase(database, excluded, nil)
	delete(e.metricCounts, database)
	delete(e.metricSnapshots, database)
	if err != nil {
		log.Printf("[ss-rtdb] Failed to rebuild the metric metadata for database %s: %v", database, err)
		delete(e.metricMetadataVerified, database)
		e.metricMetadataEpoch[database]++
		return
	}
	if refresh.Persisted {
		e.metricMetadataVerified[database] = true
	} else {
		delete(e.metricMetadataVerified, database)
	}
}

func equalUint32Slices(left []uint32, right []uint32) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
