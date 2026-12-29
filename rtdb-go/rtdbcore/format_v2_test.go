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
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func TestEngineFormatV2RoundTrip(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	base := time.Date(2026, 12, 20, 8, 0, 0, 0, time.Local).UnixMilli()
	points := make([]types.WritePoint, 0, 201)
	for index := 0; index < 200; index++ {
		quality := uint8(0)
		if index == 7 {
			quality = 0x40
		} else if index == 150 {
			quality = 0x51
		}
		points = append(points, types.WritePoint{
			Metric: "station01.load",
			Point:  types.Point{Timestamp: base + int64(index)*1000, Value: types.Float64(float64(index) * 0.5), Quality: quality},
		})
	}
	points = append(points, types.WritePoint{
		Metric: "station01.state",
		Point:  types.Point{Timestamp: base, Value: types.Text("on")},
	})

	options := DefaultOptions(dataDir)
	options.FormatVersion = 2
	options.BlockTargetPoints = 4096
	options.BlockMinPoints = 64
	options.FlushIntervalMs = 60_000
	writer := openEngine(t, options)
	if _, err := writer.WriteBatch(ctx, "plant", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := writer.Close(ctx); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	dayDirectory := filepath.Join(dataDir, "plant", "20261220")
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		t.Fatalf("read day directory: %v", err)
	}
	segments := make([]string, 0, 1)
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".idx") {
			t.Fatalf("v2 must seal without a .idx mirror, found %s", entry.Name())
		}
		if strings.HasSuffix(entry.Name(), ".seg") {
			segments = append(segments, entry.Name())
		}
	}
	if len(segments) != 1 {
		t.Fatalf("segment count = %d, want 1", len(segments))
	}
	segmentBytes, err := os.ReadFile(filepath.Join(dayDirectory, segments[0]))
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	segment, err := format.ParseSegment(segmentBytes, nil)
	if err != nil {
		t.Fatalf("parse v2 segment without a mirror: %v", err)
	}
	if segment.Header.Version != format.FormatVersionV2 {
		t.Fatalf("segment version = %d, want %d", segment.Header.Version, format.FormatVersionV2)
	}
	qualityBlocks := 0
	for index := range segment.Blocks {
		if segment.Blocks[index].Flags&format.BlockFlagQualityPresent != 0 {
			qualityBlocks++
		}
		if segment.Blocks[index].Flags&format.BlockFlagReceivedTime != 0 {
			t.Fatalf("block %d must omit the receive window by default for v2", index)
		}
	}
	if qualityBlocks == 0 {
		t.Fatal("expected at least one block with a quality section")
	}

	// A default (v1-configured) engine reads the v2 data back exactly.
	reader := openEngine(t, DefaultOptions(dataDir))
	load, err := reader.QueryRange(ctx, "plant", "station01.load", types.RangeOptions{Start: base, End: base + 200_000})
	if err != nil {
		t.Fatalf("query load: %v", err)
	}
	if len(load.Points) != 200 {
		t.Fatalf("load point count = %d, want 200", len(load.Points))
	}
	if load.Points[7].Quality != 0x40 || load.Points[150].Quality != 0x51 {
		t.Fatalf("quality flags not preserved: %d/%d", load.Points[7].Quality, load.Points[150].Quality)
	}
	if load.Received != nil {
		t.Fatal("v2 without the receive window must not return a received window")
	}
	state, err := reader.QueryRange(ctx, "plant", "station01.state", types.RangeOptions{Start: base, End: base})
	if err != nil {
		t.Fatalf("query state: %v", err)
	}
	if len(state.Points) != 1 {
		t.Fatalf("state points = %+v", state.Points)
	}
	if text, ok := state.Points[0].Value.AsString(); !ok || text != "on" {
		t.Fatalf("state value = %+v, want string on", state.Points[0].Value)
	}

	if err := reader.Close(ctx); err != nil {
		t.Fatalf("close reader: %v", err)
	}
	report := DiagnoseDataRoot(dataDir, "")
	if report.Totals.CorruptSegments != 0 {
		t.Fatalf("corrupt segments = %d", report.Totals.CorruptSegments)
	}
	if report.Totals.SealedSegments != 1 || report.Totals.UnsealedSegments != 0 {
		t.Fatalf("sealed/unsealed = %d/%d, want 1/0", report.Totals.SealedSegments, report.Totals.UnsealedSegments)
	}
	if report.Totals.IndexMirrorBytes != 0 {
		t.Fatalf("v2 index mirror bytes = %d, want 0", report.Totals.IndexMirrorBytes)
	}
	if report.Totals.IndexRegionBytes == 0 {
		t.Fatal("v2 index region bytes must be positive")
	}
	if report.Totals.ReceivedTimeBlocks != 0 {
		t.Fatalf("receivedTime blocks = %d, want 0", report.Totals.ReceivedTimeBlocks)
	}

	summary, err := CompactDatabase(dataDir, "plant", CompactionOptions{Expire: false})
	if err != nil {
		t.Fatalf("compaction dry run: %v", err)
	}
	if summary.ScannedDays != 1 || summary.DroppedBlocks != 0 {
		t.Fatalf("compaction summary = %+v", summary)
	}
}
