// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
)

func TestDefaultsMatchReference(t *testing.T) {
	options := DefaultOptions("/tmp/rtdb")
	normalized, warnings, err := options.Normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("defaults produced warnings: %+v", warnings)
	}
	expected := Options{
		DataDir:             "/tmp/rtdb",
		RetentionDays:       0,
		ArchiveBeforeDelete: false,
		ArchiveDir:          filepath.Join("/tmp/rtdb", "archive"),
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
	if !reflect.DeepEqual(normalized, expected) {
		t.Fatalf("normalized = %+v, want %+v", normalized, expected)
	}
}

func TestNormalizeFillsZeroValuesAndClamps(t *testing.T) {
	options := Options{
		DataDir:          t.TempDir(),
		SegmentMaxBytes:  1_000,     // below the 16MiB floor
		CacheBlocks:      1_000_000, // above the 4096 ceiling
		RetentionDays:    -5,        // below 0
		MaxPendingPoints: Defaults.MaxPendingPoints,
	}
	normalized, warnings, err := options.Normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if normalized.SegmentMaxBytes != 16_777_216 {
		t.Errorf("segmentMaxBytes = %d, want 16777216", normalized.SegmentMaxBytes)
	}
	if normalized.CacheBlocks != 4_096 {
		t.Errorf("cacheBlocks = %d, want 4096", normalized.CacheBlocks)
	}
	if normalized.RetentionDays != 0 {
		t.Errorf("retentionDays = %d, want 0", normalized.RetentionDays)
	}
	if normalized.BlockTargetPoints != Defaults.BlockTargetPoints || normalized.FlushIntervalMs != Defaults.FlushIntervalMs {
		t.Errorf("zero values were not filled: %+v", normalized)
	}
	if len(warnings) != 3 {
		t.Fatalf("warnings = %+v, want 3", warnings)
	}
	names := []string{warnings[0].Name, warnings[1].Name, warnings[2].Name}
	if strings.Join(names, ",") != "segmentMaxBytes,cacheBlocks,retentionDays" {
		t.Errorf("warning order = %v", names)
	}
	for _, warning := range warnings {
		if warning.Requested == warning.Applied {
			t.Errorf("warning %+v did not change the value", warning)
		}
	}
}

func TestNormalizeRejectsBadInput(t *testing.T) {
	cases := map[string]Options{
		"empty data dir":    {},
		"unknown fsync":     {DataDir: t.TempDir(), FsyncPolicy: "sometimes"},
		"unknown quality":   {DataDir: t.TempDir(), QualityStore: "everything"},
		"unknown on reject": {DataDir: t.TempDir(), QualityOnReject: "explode"},
	}
	for name, options := range cases {
		if _, _, err := options.Normalize(); !rtdberrors.IsCode(err, rtdberrors.CodeInternal) && !rtdberrors.IsCode(err, rtdberrors.CodeIO) {
			t.Errorf("%s: error = %v, want a typed error", name, err)
		}
	}
}

type constantsDocument struct {
	EngineClamps map[string]struct {
		Min int64 `json:"min"`
		Max int64 `json:"max"`
	} `json:"engineClamps"`
}

func TestClampsMatchSpec(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "spec", "format", "constants.json"))
	if err != nil {
		t.Fatalf("read spec constants: %v", err)
	}
	var document constantsDocument
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("parse spec constants: %v", err)
	}
	if len(document.EngineClamps) != len(clamps) {
		t.Fatalf("Go defines %d clamps, spec lists %d", len(clamps), len(document.EngineClamps))
	}
	for name, limits := range document.EngineClamps {
		actual, ok := clamps[name]
		if !ok {
			t.Errorf("spec clamp %q is missing in Go", name)
			continue
		}
		if actual.Min != limits.Min || actual.Max != limits.Max {
			t.Errorf("%s = {%d..%d}, spec has {%d..%d}", name, actual.Min, actual.Max, limits.Min, limits.Max)
		}
	}
}

func TestStringRendersEffectiveOptions(t *testing.T) {
	text := DefaultOptions("/data").String()
	for _, fragment := range []string{"dataDir=/data", "segmentMaxBytes=209715200", "fsync=wal", "quality.store=all"} {
		if !strings.Contains(text, fragment) {
			t.Errorf("rendering %q lacks %q", text, fragment)
		}
	}
}
