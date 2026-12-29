// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package rtdbcore is the Go embedded engine. This file only carries the configuration surface of G1a:
// defaults, clamps and enum validation (Detailed Design §6.2). The engine assembly itself arrives with
// the write path in G1b.
package rtdbcore

import (
	"fmt"
	"path/filepath"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// FsyncPolicy controls the WAL group fsync.
type FsyncPolicy string

// Fsync policy values.
const (
	FsyncPolicyWAL  FsyncPolicy = "wal"
	FsyncPolicyNone FsyncPolicy = "none"
)

// QualityStorePolicy selects which quality levels are persisted.
type QualityStorePolicy string

// Quality store policies.
const (
	QualityStoreAll           QualityStorePolicy = "all"
	QualityStoreGoodUncertain QualityStorePolicy = "good-uncertain"
	QualityStoreGood          QualityStorePolicy = "good"
)

// QualityOnReject selects the behavior when a batch falls below the store threshold.
type QualityOnReject string

// Quality rejection policies.
const (
	QualityReject QualityOnReject = "reject"
	QualityDrop   QualityOnReject = "drop"
)

// Options are the engine options of Form A (embedded) integration. Zero values are replaced by
// Defaults during Normalize.
type Options struct {
	DataDir             string
	RetentionDays       int
	ArchiveBeforeDelete bool
	ArchiveDir          string
	SegmentMaxBytes     int64
	SegmentMaxPerDay    int
	BlockTargetPoints   int
	BlockMinPoints      int
	FlushIntervalMs     int
	MaxBufferBytes      int64
	MaxPendingPoints    int
	CacheBlocks         int
	CacheFdGroups       int
	// WALDisabled turns the write-ahead log off (only for scenarios where data can be reloaded).
	// The zero value keeps the WAL enabled, matching the reference default.
	WALDisabled bool
	// ReceivedTimeDisabled drops the per-block server receive-time window (16 bytes, flag bit3).
	// The zero value keeps the window enabled for v1; format v2 omits it by default. ReceivedTime,
	// when non-nil, overrides both defaults explicitly (the server config maps write.receivedTime here).
	ReceivedTimeDisabled bool
	ReceivedTime         *bool
	// FormatVersion selects the written segment format: 1 (default) or 2 (opt-in, see
	// spec/format/segment-v2.md). Existing segments of either version stay readable.
	FormatVersion uint16
	FsyncPolicy   FsyncPolicy
	// MinFreeBytes is the disk low-watermark write guard in bytes: while the free space of the
	// data-root filesystem stays below this threshold, WriteBatch fails with E_IO before touching
	// the WAL. 0 disables the guard (default 0).
	MinFreeBytes    int64
	QualityStore    QualityStorePolicy
	QualityOnReject QualityOnReject
	// Rollup configures the scheduled rollup into a summary database (zero value = disabled).
	Rollup RollupOptions
}

// Defaults mirrors ENGINE_DEFAULTS of the reference implementation (Detailed Design §6.2).
var Defaults = Options{
	RetentionDays:       0,
	ArchiveBeforeDelete: false,
	SegmentMaxBytes:     209_715_200,
	SegmentMaxPerDay:    1_000,
	BlockTargetPoints:   16_384,
	BlockMinPoints:      1_024,
	FlushIntervalMs:     5_000,
	MaxBufferBytes:      268_435_456,
	MaxPendingPoints:    2_000_000,
	CacheBlocks:         256,
	CacheFdGroups:       32,
	FormatVersion:       1,
	FsyncPolicy:         FsyncPolicyWAL,
	QualityStore:        QualityStoreAll,
	QualityOnReject:     QualityReject,
	Rollup:              DefaultRollupOptions,
}

type clampRange struct {
	Min int64
	Max int64
}

// clamps mirrors `engineClamps` in spec/format/constants.json.
var clamps = map[string]clampRange{
	"segmentMaxBytes":   {Min: 16_777_216, Max: 4_294_967_296},
	"blockTargetPoints": {Min: 4_096, Max: 65_536},
	"blockMinPoints":    {Min: 64, Max: 65_536},
	"flushIntervalMs":   {Min: 200, Max: 60_000},
	"maxBufferBytes":    {Min: 16_777_216, Max: 2_147_483_648},
	"maxPendingPoints":  {Min: 100_000, Max: 10_000_000},
	"cacheBlocks":       {Min: 16, Max: 4_096},
	"cacheFdGroups":     {Min: 4, Max: 256},
	"retentionDays":     {Min: 0, Max: 3_650},
	"segmentMaxPerDay":  {Min: 1, Max: 1_000},
	"minFreeBytes":      {Min: 0, Max: 1_125_899_906_842_624},
}

// ClampWarning records one out-of-range option that was clamped instead of rejected.
type ClampWarning struct {
	Name      string
	Requested int64
	Applied   int64
}

// DefaultOptions returns the defaults for a data root, including the derived archive directory.
func DefaultOptions(dataDir string) Options {
	options := Defaults
	options.DataDir = dataDir
	if dataDir != "" {
		options.ArchiveDir = filepath.Join(dataDir, "archive")
	}
	return options
}

// Normalize fills defaults, clamps numeric options to their container bounds (returning one warning per
// clamp) and validates enums. An empty data root or an unknown enum is a caller bug and yields an error,
// mirroring the reference implementation's E_INTERNAL for non-finite clamps.
func (o Options) Normalize() (Options, []ClampWarning, error) {
	if o.DataDir == "" {
		return o, nil, rtdberrors.New(rtdberrors.CodeIO, "options: data directory must not be empty")
	}
	options := o
	if options.ArchiveDir == "" {
		options.ArchiveDir = filepath.Join(options.DataDir, "archive")
	}
	if options.SegmentMaxBytes == 0 {
		options.SegmentMaxBytes = Defaults.SegmentMaxBytes
	}
	if options.SegmentMaxPerDay == 0 {
		options.SegmentMaxPerDay = Defaults.SegmentMaxPerDay
	}
	if options.BlockTargetPoints == 0 {
		options.BlockTargetPoints = Defaults.BlockTargetPoints
	}
	if options.BlockMinPoints == 0 {
		options.BlockMinPoints = Defaults.BlockMinPoints
	}
	if options.FlushIntervalMs == 0 {
		options.FlushIntervalMs = Defaults.FlushIntervalMs
	}
	if options.MaxBufferBytes == 0 {
		options.MaxBufferBytes = Defaults.MaxBufferBytes
	}
	if options.MaxPendingPoints == 0 {
		options.MaxPendingPoints = Defaults.MaxPendingPoints
	}
	if options.CacheBlocks == 0 {
		options.CacheBlocks = Defaults.CacheBlocks
	}
	if options.CacheFdGroups == 0 {
		options.CacheFdGroups = Defaults.CacheFdGroups
	}
	if options.FsyncPolicy == "" {
		options.FsyncPolicy = Defaults.FsyncPolicy
	}
	if options.QualityStore == "" {
		options.QualityStore = Defaults.QualityStore
	}
	if options.QualityOnReject == "" {
		options.QualityOnReject = Defaults.QualityOnReject
	}
	if options.FormatVersion == 0 {
		options.FormatVersion = Defaults.FormatVersion
	}
	if options.FormatVersion != 1 && options.FormatVersion != 2 {
		return o, nil, rtdberrors.New(rtdberrors.CodeInternal,
			"options: unsupported formatVersion %d (supported: 1, 2)", options.FormatVersion)
	}
	options.Rollup = normalizeRollupOptions(options.Rollup)

	warnings := make([]ClampWarning, 0, 2)
	clamp := func(name string, value int64) int64 {
		rangeLimits := clamps[name]
		applied := value
		if applied < rangeLimits.Min {
			applied = rangeLimits.Min
		} else if applied > rangeLimits.Max {
			applied = rangeLimits.Max
		}
		if applied != value {
			warnings = append(warnings, ClampWarning{Name: name, Requested: value, Applied: applied})
		}
		return applied
	}
	options.SegmentMaxBytes = clamp("segmentMaxBytes", options.SegmentMaxBytes)
	options.SegmentMaxPerDay = int(clamp("segmentMaxPerDay", int64(options.SegmentMaxPerDay)))
	options.BlockTargetPoints = int(clamp("blockTargetPoints", int64(options.BlockTargetPoints)))
	options.BlockMinPoints = int(clamp("blockMinPoints", int64(options.BlockMinPoints)))
	options.FlushIntervalMs = int(clamp("flushIntervalMs", int64(options.FlushIntervalMs)))
	options.MaxBufferBytes = clamp("maxBufferBytes", options.MaxBufferBytes)
	options.MaxPendingPoints = int(clamp("maxPendingPoints", int64(options.MaxPendingPoints)))
	options.CacheBlocks = int(clamp("cacheBlocks", int64(options.CacheBlocks)))
	options.CacheFdGroups = int(clamp("cacheFdGroups", int64(options.CacheFdGroups)))
	options.RetentionDays = int(clamp("retentionDays", int64(options.RetentionDays)))
	options.MinFreeBytes = clamp("minFreeBytes", options.MinFreeBytes)

	switch options.FsyncPolicy {
	case FsyncPolicyWAL, FsyncPolicyNone:
	default:
		return o, nil, rtdberrors.New(rtdberrors.CodeInternal, "options: unknown fsyncPolicy %q (want %q or %q)", options.FsyncPolicy, FsyncPolicyWAL, FsyncPolicyNone)
	}
	switch options.QualityStore {
	case QualityStoreAll, QualityStoreGoodUncertain, QualityStoreGood:
	default:
		return o, nil, rtdberrors.New(rtdberrors.CodeInternal, "options: unknown qualityStore %q (want %q, %q or %q)", options.QualityStore, QualityStoreAll, QualityStoreGoodUncertain, QualityStoreGood)
	}
	switch options.QualityOnReject {
	case QualityReject, QualityDrop:
	default:
		return o, nil, rtdberrors.New(rtdberrors.CodeInternal, "options: unknown qualityOnReject %q (want %q or %q)", options.QualityOnReject, QualityReject, QualityDrop)
	}
	return options, warnings, nil
}

// String renders the effective options for a startup log line.
func (o Options) String() string {
	return fmt.Sprintf("dataDir=%s segmentMaxBytes=%d blockTargetPoints=%d blockMinPoints=%d flushIntervalMs=%d cacheBlocks=%d cacheFdGroups=%d retentionDays=%d walEnabled=%t receivedTime=%t formatVersion=%d fsync=%s minFreeBytes=%d quality.store=%s quality.onReject=%s rollup=%t",
		o.DataDir, o.SegmentMaxBytes, o.BlockTargetPoints, o.BlockMinPoints, o.FlushIntervalMs,
		o.CacheBlocks, o.CacheFdGroups, o.RetentionDays, !o.WALDisabled, o.receivedTimeEnabled(), o.FormatVersion,
		o.FsyncPolicy, o.MinFreeBytes, o.QualityStore, o.QualityOnReject, o.Rollup.Enabled)
}

// receivedTimeEnabled resolves the effective receive-window setting: an explicit ReceivedTime wins;
// otherwise v1 keeps the window and v2 omits it, unless ReceivedTimeDisabled turns it off.
func (o Options) receivedTimeEnabled() bool {
	if o.ReceivedTimeDisabled {
		return false
	}
	if o.ReceivedTime != nil {
		return *o.ReceivedTime
	}
	return o.FormatVersion != 2
}
