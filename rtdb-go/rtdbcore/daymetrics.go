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
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/recovery"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/wal"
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

// ListMetricMetadata returns the per-metric metadata stored in metrics.json with value types
// refreshed from segment summaries / the write buffer. It mirrors Node's Engine.listMetricMetadata.
func (e *Engine) ListMetricMetadata(ctx context.Context, database string) ([]store.DatabaseMetricInfo, error) {
	summaries, err := e.ListMetrics(ctx, database)
	if err != nil {
		return nil, err
	}
	previous := []store.DatabaseMetricInfo(nil)
	if existing, ok := store.ReadValidDatabaseMetricsFile(filepath.Join(e.dataDir, database), database); ok {
		previous = existing.MetricInfo
	}
	prior := make(map[string]store.DatabaseMetricInfo, len(previous))
	for _, entry := range previous {
		prior[entry.Name] = entry
	}
	updated := make([]store.DatabaseMetricInfo, 0, len(summaries))
	for _, summary := range summaries {
		entry := store.DatabaseMetricInfo{
			Name: summary.Metric, ValueType: int(summary.ValueType), Tags: map[string]string{},
		}
		if old, ok := prior[summary.Metric]; ok {
			entry.Label, entry.Unit = old.Label, old.Unit
			for key, value := range old.Tags {
				entry.Tags[key] = value
			}
		}
		updated = append(updated, entry)
	}
	e.persistMetricMetadata(database, updated)
	return updated, nil
}

// writeLabelState mirrors Node's Engine.writeLabelState: labels already persisted in metrics.json,
// and labels from write points awaiting a metrics.json record. Guarded by writeMu.
type writeLabelState struct {
	loaded  bool
	known   map[string]struct{}
	pending map[string]string
}

// mergePendingWriteLabels fills empty labels in `info` from pending write-point labels; operator
// labels and already-written labels are never overwritten. The caller holds writeMu.
func (e *Engine) mergePendingWriteLabels(database string, info []store.DatabaseMetricInfo) {
	state := e.writeLabelState[database]
	if state == nil || len(state.pending) == 0 {
		return
	}
	for index := range info {
		entry := &info[index]
		if entry.Label != "" {
			state.known[entry.Name] = struct{}{}
			continue
		}
		label, ok := state.pending[entry.Name]
		if !ok {
			continue
		}
		entry.Label = label
		delete(state.pending, entry.Name)
		state.known[entry.Name] = struct{}{}
	}
}

// applyWritePointLabels persists display labels carried by WritePoint.Name into the empty labels of
// `{db}/metrics.json`'s metricInfo (first non-empty name wins). It mirrors Node's implementation:
// steady-state writes with already-known labels perform no disk I/O. The caller holds writeMu.
func (e *Engine) applyWritePointLabels(database string, points []types.WritePoint) {
	incoming := make(map[string]string)
	for _, point := range points {
		if point.Name != "" {
			if _, ok := incoming[point.Metric]; !ok {
				incoming[point.Metric] = point.Name
			}
		}
	}
	if len(incoming) == 0 {
		return
	}
	state := e.writeLabelState[database]
	if state == nil {
		state = &writeLabelState{
			known:   make(map[string]struct{}),
			pending: make(map[string]string),
		}
		e.writeLabelState[database] = state
	}
	if !state.loaded {
		dir := filepath.Join(e.dataDir, database)
		if existing, ok := store.ReadValidDatabaseMetricsFile(dir, database); ok {
			for _, info := range existing.MetricInfo {
				if info.Label != "" {
					state.known[info.Name] = struct{}{}
				}
			}
		}
		state.loaded = true
	}
	added := false
	for name, label := range incoming {
		if _, ok := state.known[name]; ok {
			continue
		}
		if _, ok := state.pending[name]; ok {
			continue
		}
		state.pending[name] = label
		added = true
	}
	if !added {
		return
	}
	dir := filepath.Join(e.dataDir, database)
	record, ok := store.ReadValidDatabaseMetricsFile(dir, database)
	if !ok {
		return // no metrics.json yet; pending labels flush on the next metadata persist
	}
	updated := make([]store.DatabaseMetricInfo, len(record.MetricInfo))
	changed := false
	for index, entry := range record.MetricInfo {
		updated[index] = entry
		if entry.Label != "" {
			state.known[entry.Name] = struct{}{}
			continue
		}
		label, ok := state.pending[entry.Name]
		if !ok {
			continue
		}
		entry.Label = label
		updated[index] = entry
		delete(state.pending, entry.Name)
		state.known[entry.Name] = struct{}{}
		changed = true
	}
	if changed {
		record.MetricInfo = updated
		record.Fingerprint = store.ComputeDatabaseMetricsFingerprint(record.Days, updated)
		store.WriteDatabaseMetricsFile(filepath.Join(dir, format.DatabaseMetricsFileName), record)
	}
}

// persistMetricMetadata writes metrics.json from the authoritative inventory (segments + write buffer)
// supplied by the caller. BuildDatabaseMetricsRecord only unions day snapshots, so buffered metric
// keys would be dropped; refreshed day entries remain the fingerprint input.
func (e *Engine) persistMetricMetadata(database string, info []store.DatabaseMetricInfo) {
	e.mergePendingWriteLabels(database, info)
	refresh, refreshErr := e.refreshMetricMetadataForDatabase(database, nil, nil, nil)
	if refreshErr == nil && refresh.Persisted {
		e.metricMetadataVerified[database] = true
	}
	days := daySnapshotsForInfo(e, database)
	recordDays := make([]store.DatabaseMetricsDayEntry, 0, len(days))
	for _, snapshot := range days {
		recordDays = append(recordDays, store.DatabaseMetricsDayEntry{Day: snapshot.Day, Fingerprint: snapshot.Fingerprint})
	}
	sort.Slice(recordDays, func(i, j int) bool { return recordDays[i].Day < recordDays[j].Day })
	ordered := append([]store.DatabaseMetricInfo(nil), info...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })
	names := make([]string, 0, len(ordered))
	for _, entry := range ordered {
		names = append(names, entry.Name)
	}
	record := store.DatabaseMetricsFileRecord{
		Version:     store.DatabaseMetricsVersion,
		Database:    database,
		Days:        recordDays,
		Metrics:     names,
		MetricInfo:  ordered,
		Fingerprint: store.ComputeDatabaseMetricsFingerprint(recordDays, ordered),
	}
	store.WriteDatabaseMetricsFile(filepath.Join(e.dataDir, database, format.DatabaseMetricsFileName), record)
	delete(e.metricCounts, database)
}

// UpdateMetricMetadata merges operator-supplied display metadata (label / unit / tags) into
// metrics.json. Value types are always probed by the engine and cannot be overwritten by callers.
func (e *Engine) UpdateMetricMetadata(
	ctx context.Context,
	database string,
	updates []store.DatabaseMetricInfo,
) ([]store.DatabaseMetricInfo, error) {
	current, err := e.ListMetricMetadata(ctx, database)
	if err != nil {
		return nil, err
	}
	known := make(map[string]struct{}, len(current))
	for _, entry := range current {
		known[entry.Name] = struct{}{}
	}
	for _, update := range updates {
		if _, ok := known[update.Name]; !ok {
			return nil, rtdberrors.New(rtdberrors.CodeMetricNotFound, "engine: metric does not exist: %s", update.Name)
		}
	}
	byName := make(map[string]store.DatabaseMetricInfo, len(current))
	for _, entry := range current {
		byName[entry.Name] = entry
	}
	for _, update := range updates {
		entry := byName[update.Name]
		entry.Label, entry.Unit = update.Label, update.Unit
		entry.Tags = make(map[string]string, len(update.Tags))
		for key, value := range update.Tags {
			entry.Tags[key] = value
		}
		byName[update.Name] = entry
	}
	ordered := make([]store.DatabaseMetricInfo, 0, len(byName))
	for _, entry := range byName {
		ordered = append(ordered, entry)
	}
	e.persistMetricMetadata(database, ordered)
	return ordered, nil
}

func daySnapshotsForInfo(e *Engine, database string) []store.DatabaseMetricsDaySnapshot {
	days, err := store.ListDayDirectories(e.dataDir, database)
	if err != nil {
		return nil
	}
	// Buffered metric keys are stable inventory data; merge them into the open days so a
	// freshly written metric is visible before its first block is flushed. This mirrors
	// Node's overlayMetricsForOpenDays path in listMetricMetadata / updateMetricMetadata.
	today := format.DateNumberFromTimestamp(time.Now().UnixMilli())
	activeDay := uint32(0)
	var buffered []string
	if context, ok := e.existingDatabase(database); ok {
		buffered = context.writer.bufferedMetricNames()
		if day := context.writer.appender.ActiveDay(); day != 0 {
			activeDay = day
		}
	}
	snapshots := make([]store.DatabaseMetricsDaySnapshot, 0, len(days))
	for _, day := range days {
		var extra []string
		if len(buffered) > 0 && (day == today || day == activeDay) {
			extra = buffered
		}
		loaded, err := store.LoadDayMetrics(store.DayMetricsLoadOptions{
			DataDir: e.dataDir, Database: database, DateNumber: day, Persist: false, ExtraMetrics: extra,
		})
		if err != nil || len(loaded.Metrics) == 0 {
			continue
		}
		snapshots = append(snapshots, store.DatabaseMetricsDaySnapshot{
			Day: day, Fingerprint: loaded.Fingerprint, Metrics: loaded.Metrics,
		})
	}
	return snapshots
}

// MetricCount returns the distinct metric (tag) count of a database: the union stored in
// `{database}/metrics.json` plus the runtime overlay of open days and the write buffer.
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
		generationChanged := false
		if entry, ok := e.metricCounts[database]; ok {
			if entry.generation == generation && entry.today == today && entry.activeDay == activeDay &&
				entry.committedBlocks == committedBlocks && equalUint32Slices(entry.dateNumbers, dateNumbers) {
				count := len(entry.names)
				e.writeMu.Unlock()
				return count, nil
			}
			if entry.generation != generation {
				generationChanged = true
			}
		}
		verified := e.metricMetadataVerified[database]
		epoch := e.metricMetadataEpoch[database]
		overlay := overlayMetricNamesForDays(today, activeDay, buffered)
		e.writeMu.Unlock()

		// Every existing day, today and the active segment's day included, is part of the persisted union.
		persistedDays := make([]uint32, 0, len(dateNumbers))
		for _, dateNumber := range dateNumbers {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return 0, rtdberrors.Wrap(rtdberrors.CodeInternal, err, "engine: metric count canceled")
				}
			}
			hasSegments, err := store.DayDirectoryHasPersistableInventory(e.dayDirectoryPath(database, dateNumber), dateNumber)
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
		if recordValid && datesMatch && verified && !generationChanged {
			baseMetrics = existingRecord.Metrics
		} else {
			refresh, err := e.refreshMetricMetadataForDatabase(database, nil, nil, overlay)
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
// invalid. Today and the active segment's day are persisted as well, with buffered metric keys merged in. `metrics.json` is rewritten atomically and engine caches are cleared. Idempotent and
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
	activeDay := uint32(0)
	var buffered []string
	if context, ok := e.existingDatabase(database); ok {
		buffered = context.writer.bufferedMetricNames()
		if day := context.writer.appender.ActiveDay(); day != 0 {
			activeDay = day
		}
	}
	overlay := overlayMetricNamesForDays(today, activeDay, buffered)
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
		forcedDays[dateNumber] = struct{}{}
	}
	rebuiltSet := make(map[uint32]struct{})
	refresh, err := e.refreshMetricMetadataForDatabase(database, nil, forcedDays, overlay)
	if err != nil {
		return MetricMetadataRebuildResult{}, err
	}
	for _, dateNumber := range refresh.RebuiltDays {
		rebuiltSet[dateNumber] = struct{}{}
	}
	for _, dateNumber := range selectedDays {
		rebuiltSet[dateNumber] = struct{}{}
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
	for _, metric := range buffered {
		names[metric] = struct{}{}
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
	overlay map[uint32][]string,
) (store.DatabaseMetricsRefreshResult, error) {
	return store.RefreshDatabaseMetrics(store.DatabaseMetricsRefreshOptions{
		DataDir:        e.dataDir,
		Database:       database,
		ExcludedDays:   excludedDays,
		ForcedDays:     forcedDays,
		OverlayMetrics: overlay,
		Persist:        true,
	})
}

// tryRefreshDatabaseMetricsLocked rebuilds the database-level metadata immediately after a
// structural change (restore, retention deletion). The caller holds writeMu. Fails soft: caches and
// verification are cleared so the next metric count retries.
func (e *Engine) tryRefreshDatabaseMetricsLocked(database string) {
	today := format.DateNumberFromTimestamp(time.Now().UnixMilli())
	activeDay := uint32(0)
	var buffered []string
	if context, ok := e.existingDatabase(database); ok {
		buffered = context.writer.bufferedMetricNames()
		if day := context.writer.appender.ActiveDay(); day != 0 {
			activeDay = day
		}
	}
	e.refreshDatabaseMetricsLocked(database, overlayMetricNamesForDays(today, activeDay, buffered))
}

// preloadMetricMetadataFromRecovery eagerly loads and merges one database's metric metadata during
// startup, before the flush loop starts. WAL replay entries are grouped by their target day and
// merged as stable keys so today's (or any WAL-only day's) sidecar exists before the first query.
// Fails soft: caches and verification are cleared so the next metric count retries.
func (e *Engine) preloadMetricMetadataFromRecovery(report recovery.DatabaseReport) {
	overlay := overlayMetricNamesFromWalEntries(report.ReplayedEntries)
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	e.refreshDatabaseMetricsLocked(report.Database, overlay)
}

// refreshDatabaseMetricsLocked performs the day -> database metadata refresh and updates the engine
// verification/cache state. The caller holds writeMu; the disk scan itself is startup-only here.
func (e *Engine) refreshDatabaseMetricsLocked(database string, overlay map[uint32][]string) {
	refresh, err := e.refreshMetricMetadataForDatabase(database, nil, nil, overlay)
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

// overlayMetricNamesForDays maps buffered metric keys to the open days whose sidecar should receive them.
func overlayMetricNamesForDays(today uint32, activeDay uint32, buffered []string) map[uint32][]string {
	if len(buffered) == 0 {
		return nil
	}
	overlay := map[uint32][]string{today: buffered}
	if activeDay != 0 {
		overlay[activeDay] = buffered
	}
	return overlay
}

// overlayMetricNamesFromWalEntries groups WAL replay metric keys by their local target day. Only the
// stable metric name is retained; values, timestamps and quality are metadata-changing inputs and
// must never be persisted.
func overlayMetricNamesFromWalEntries(entries []wal.Entry) map[uint32][]string {
	if len(entries) == 0 {
		return nil
	}
	overlay := make(map[uint32][]string)
	for _, entry := range entries {
		day := format.DateNumberFromTimestamp(entry.Timestamp)
		names := overlay[day]
		if !containsMetricName(names, entry.MetricName) {
			overlay[day] = append(names, entry.MetricName)
		}
	}
	return overlay
}

func containsMetricName(names []string, metricName string) bool {
	for _, name := range names {
		if name == metricName {
			return true
		}
	}
	return false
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
