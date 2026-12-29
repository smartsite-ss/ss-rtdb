// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"math"
	"sort"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

// RollupAggregate selects the aggregate primitive used by the scheduled rollup.
type RollupAggregate string

// Rollup aggregate operators.
const (
	RollupAvg   RollupAggregate = "avg"
	RollupSum   RollupAggregate = "sum"
	RollupMin   RollupAggregate = "min"
	RollupMax   RollupAggregate = "max"
	RollupCount RollupAggregate = "count"
	RollupLast  RollupAggregate = "last"
)

// RollupOptions configures the scheduled rollup into a summary database (optimization plan §9.2.4).
// Zero values are replaced by Defaults during Normalize.
type RollupOptions struct {
	Enabled         bool
	TargetDatabase  string
	SourceDatabases []string
	WindowMs        int
	IntervalMs      int
	LookbackWindows int
	Aggregate       RollupAggregate
}

// DefaultRollupOptions mirrors ROLLUP_DEFAULTS of the reference implementation.
var DefaultRollupOptions = RollupOptions{
	Enabled:         false,
	TargetDatabase:  "rollup",
	SourceDatabases: []string{},
	WindowMs:        60_000,
	IntervalMs:      60_000,
	LookbackWindows: 3,
	Aggregate:       RollupAvg,
}

// RollupResult reports one rollup tick.
type RollupResult struct {
	Enabled         bool     `json:"enabled"`
	WindowStart     int64    `json:"windowStart"`
	RangeStart      int64    `json:"rangeStart"`
	SourceDatabases []string `json:"sourceDatabases"`
	Metrics         int      `json:"metrics"`
	Points          int      `json:"points"`
	Accepted        int      `json:"accepted"`
}

func clampRollupInteger(value, min, max, fallback int) int {
	if value == 0 {
		return fallback
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func validRollupAggregate(value RollupAggregate) bool {
	switch value {
	case RollupAvg, RollupSum, RollupMin, RollupMax, RollupCount, RollupLast:
		return true
	default:
		return false
	}
}

// normalizeRollupOptions fills defaults, clamps numeric bounds, drops invalid or duplicated source
// databases and excludes the target database from the source list (mirrors normalizeRollupOptions
// in the Node reference implementation).
func normalizeRollupOptions(input RollupOptions) RollupOptions {
	options := input
	if !store.ValidateDatabaseName(options.TargetDatabase) {
		options.TargetDatabase = DefaultRollupOptions.TargetDatabase
	}
	sources := make([]string, 0, len(options.SourceDatabases))
	seen := make(map[string]struct{}, len(options.SourceDatabases))
	for _, candidate := range options.SourceDatabases {
		if !store.ValidateDatabaseName(candidate) || candidate == options.TargetDatabase {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		sources = append(sources, candidate)
	}
	options.SourceDatabases = sources
	options.WindowMs = clampRollupInteger(options.WindowMs, 1_000, 86_400_000, DefaultRollupOptions.WindowMs)
	options.IntervalMs = clampRollupInteger(options.IntervalMs, 1_000, 3_600_000, DefaultRollupOptions.IntervalMs)
	options.LookbackWindows = clampRollupInteger(options.LookbackWindows, 1, 1_440, DefaultRollupOptions.LookbackWindows)
	if !validRollupAggregate(options.Aggregate) {
		options.Aggregate = DefaultRollupOptions.Aggregate
	}
	return options
}

// RunRollup runs one scheduled-rollup tick at the current wall clock.
func (e *Engine) RunRollup(ctx context.Context) (RollupResult, error) {
	return e.RunRollupAt(ctx, time.Now().UnixMilli())
}

// RunRollupAt runs one scheduled-rollup tick aligned to the epoch window grid: the completed windows
// ending at or before the current window start (the trailing LookbackWindows windows) are recomputed
// for every numeric metric of the selected source databases and written into TargetDatabase under the
// same metric names. Writes are ordinary idempotent writes keyed by (metric, windowStart), so a
// repeated tick only produces duplicates. A disabled rollup returns a zeroed result.
func (e *Engine) RunRollupAt(ctx context.Context, nowMs int64) (RollupResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.ready(ctx); err != nil {
		return RollupResult{}, err
	}
	options := e.options.Rollup
	result := RollupResult{
		Enabled:         options.Enabled,
		SourceDatabases: []string{},
	}
	if !options.Enabled {
		return result, nil
	}
	windowMs := int64(options.WindowMs)
	windowStart := nowMs - ((nowMs%windowMs)+windowMs)%windowMs
	rangeStart := windowStart - int64(options.LookbackWindows)*windowMs
	result.WindowStart = windowStart
	result.RangeStart = rangeStart

	databases, err := e.ListDatabases(ctx)
	if err != nil {
		return RollupResult{}, err
	}
	existing := make([]string, 0, len(databases))
	for _, database := range databases {
		if database != options.TargetDatabase {
			existing = append(existing, database)
		}
	}
	sort.Strings(existing)
	sources := existing
	if len(options.SourceDatabases) > 0 {
		allowed := make(map[string]struct{}, len(existing))
		for _, database := range existing {
			allowed[database] = struct{}{}
		}
		sources = make([]string, 0, len(options.SourceDatabases))
		for _, database := range options.SourceDatabases {
			if _, ok := allowed[database]; ok {
				sources = append(sources, database)
			}
		}
	}
	result.SourceDatabases = append([]string(nil), sources...)

	points := make([]types.WritePoint, 0)
	rolledBySource := make(map[string][]string)
	for _, sourceDatabase := range sources {
		summaries, listErr := e.ListMetrics(ctx, sourceDatabase)
		if listErr != nil {
			continue
		}
		sort.Slice(summaries, func(left, right int) bool { return summaries[left].Metric < summaries[right].Metric })
		rolled := make([]string, 0)
		for _, summary := range summaries {
			if summary.ValueType != types.TypeFloat64 && summary.ValueType != types.TypeInt64 {
				continue
			}
			// Skip metrics without any point inside the completed range: a stale point before the
			// range would otherwise be flat-extrapolated into every trailing window by avg.
			if summary.LastTs < rangeStart || summary.FirstTs > windowStart-1 {
				continue
			}
			windows, aggregateErr := e.QueryAggregate(ctx, sourceDatabase, summary.Metric, types.AggregateOptions{
				Start:    rangeStart,
				End:      windowStart,
				Type:     string(options.Aggregate),
				WindowMs: windowMs,
			})
			if aggregateErr != nil {
				continue
			}
			produced := false
			for _, window := range windows {
				if window.Start < rangeStart || window.End > windowStart || window.Count <= 0 {
					continue
				}
				value, ok := rollupNumericValue(window.Value)
				if !ok {
					continue
				}
				points = append(points, types.WritePoint{
					Metric: summary.Metric,
					Point:  types.Point{Timestamp: window.Start, Value: types.Float64(value)},
				})
				produced = true
			}
			if produced {
				rolled = append(rolled, summary.Metric)
			}
		}
		if len(rolled) > 0 {
			rolledBySource[sourceDatabase] = rolled
		}
	}

	for _, names := range rolledBySource {
		result.Metrics += len(names)
	}
	result.Points = len(points)
	if len(points) == 0 {
		return result, nil
	}
	written, writeErr := e.WriteBatch(ctx, options.TargetDatabase, points)
	if writeErr != nil {
		return result, writeErr
	}
	result.Accepted = written.Accepted
	if metaErr := e.syncRollupMetadata(ctx, options.TargetDatabase, rolledBySource); metaErr != nil {
		return result, metaErr
	}
	return result, nil
}

// rollupNumericValue converts an aggregate window value to a finite f64 for the rollup target.
func rollupNumericValue(value types.Value) (float64, bool) {
	var numeric float64
	switch value.Type() {
	case types.TypeFloat64:
		f64, _ := value.AsFloat64()
		if math.IsNaN(f64) || math.IsInf(f64, 0) {
			return 0, false
		}
		numeric = f64
	case types.TypeInt64:
		i64, _ := value.AsInt64()
		numeric = float64(i64)
	default:
		return 0, false
	}
	return numeric, true
}

func sameTagMaps(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

// syncRollupMetadata copies display metadata (label / unit / tags) of rolled-up metrics to the target database.
func (e *Engine) syncRollupMetadata(ctx context.Context, targetDatabase string, rolledBySource map[string][]string) error {
	targetInfo, err := e.ListMetricMetadata(ctx, targetDatabase)
	if err != nil {
		return err
	}
	targetByName := make(map[string]store.DatabaseMetricInfo, len(targetInfo))
	for _, entry := range targetInfo {
		targetByName[entry.Name] = entry
	}
	updates := make([]store.DatabaseMetricInfo, 0)
	for sourceDatabase, metricNames := range rolledBySource {
		sourceInfo, sourceErr := e.ListMetricMetadata(ctx, sourceDatabase)
		if sourceErr != nil {
			continue
		}
		sourceByName := make(map[string]store.DatabaseMetricInfo, len(sourceInfo))
		for _, entry := range sourceInfo {
			sourceByName[entry.Name] = entry
		}
		for _, metricName := range metricNames {
			source, sourceOK := sourceByName[metricName]
			target, targetOK := targetByName[metricName]
			if !sourceOK || !targetOK {
				continue
			}
			if source.Label == target.Label && source.Unit == target.Unit && sameTagMaps(source.Tags, target.Tags) {
				continue
			}
			tags := make(map[string]string, len(source.Tags))
			for key, value := range source.Tags {
				tags[key] = value
			}
			updates = append(updates, store.DatabaseMetricInfo{
				Name:  metricName,
				Label: source.Label,
				Unit:  source.Unit,
				Tags:  tags,
			})
		}
	}
	if len(updates) == 0 {
		return nil
	}
	_, err = e.UpdateMetricMetadata(ctx, targetDatabase, updates)
	return err
}

// rollupLoop runs the background tickers: hourly retention sweep and (when enabled) the scheduled
// rollup interval. It stops when the engine closes.
func (e *Engine) rollupLoop() {
	defer close(e.rollupDone)
	retentionTicker := time.NewTicker(time.Hour)
	defer retentionTicker.Stop()
	var rollupTicker *time.Ticker
	var rollupTicks <-chan time.Time
	if e.options.Rollup.Enabled {
		rollupTicker = time.NewTicker(time.Duration(e.options.Rollup.IntervalMs) * time.Millisecond)
		defer rollupTicker.Stop()
		rollupTicks = rollupTicker.C
	}
	for {
		select {
		case <-e.stopCh:
			return
		case <-retentionTicker.C:
			_, _ = e.RunRetention(context.Background())
		case <-rollupTicks:
			_, _ = e.RunRollup(context.Background())
		}
	}
}
