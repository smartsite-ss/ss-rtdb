// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func TestEngineMinFreeBytesGuardRejectsWithoutStateChange(t *testing.T) {
	dataDir := t.TempDir()
	available, err := availableDiskBytes(dataDir)
	if err != nil {
		t.Skipf("available disk bytes unavailable: %v", err)
	}
	if available >= 1<<50 {
		t.Skip("test filesystem reports more than 1 PiB free")
	}
	threshold := int64(1 << 50) // clamped max, above the current free space
	options := DefaultOptions(dataDir)
	options.MinFreeBytes = threshold
	engine := openEngine(t, options)
	point := types.WritePoint{Metric: "guard.metric", Point: types.Point{Timestamp: dayTimestamp(10), Value: types.Float64(1.5)}}

	if _, err := engine.WriteBatch(context.Background(), "guard", []types.WritePoint{point}); !rtdberrors.IsCode(err, rtdberrors.CodeIO) {
		t.Fatalf("WriteBatch error = %v, want E_IO", err)
	} else if !strings.Contains(err.Error(), "insufficient free disk space") {
		t.Fatalf("unexpected error message: %v", err)
	}
	// Rejection happens before any state change, including creating the database context on disk.
	if _, err := os.Stat(filepath.Join(dataDir, "guard")); !os.IsNotExist(err) {
		t.Fatalf("rejected write must not create the database directory: %v", err)
	}
	stats, err := engine.Stats(context.Background())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Write.AcceptedPoints != 0 || stats.Write.BufferedPoints != 0 {
		t.Fatalf("rejected write changed stats: %+v", stats.Write)
	}
	if err := engine.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Reopening with the guard disabled accepts a value of another type on the same metric, proving the
	// rejected batch neither locked the type nor appended a WAL line.
	reopened := openEngine(t, DefaultOptions(dataDir))
	defer func() { _ = reopened.Close(context.Background()) }()
	textPoint := types.WritePoint{Metric: "guard.metric", Point: types.Point{Timestamp: dayTimestamp(10), Value: types.Text("ok")}}
	if _, err := reopened.WriteBatch(context.Background(), "guard", []types.WritePoint{textPoint}); err != nil {
		t.Fatalf("write after disabling the guard: %v", err)
	}
}

func TestMinFreeBytesClampedToZero(t *testing.T) {
	options, warnings, err := (Options{DataDir: t.TempDir(), MinFreeBytes: -5}).Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if options.MinFreeBytes != 0 {
		t.Fatalf("MinFreeBytes = %d, want 0", options.MinFreeBytes)
	}
	found := false
	for _, warning := range warnings {
		if warning.Name == "minFreeBytes" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing minFreeBytes clamp warning: %+v", warnings)
	}
}
