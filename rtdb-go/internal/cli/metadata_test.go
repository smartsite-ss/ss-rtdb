// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// `rtdbctl metadata rebuild` exit codes, text output and --json payload (spec/cli/commands.md),
// including the offline data-root lock. Mirrors the Node CLI suite in __tests__/database-metrics.test.ts.

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func seedMetadataDatabase(t *testing.T, dataDir string) (uint32, uint32) {
	t.Helper()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayB := time.Date(2020, time.January, 11, 10, 0, 0, 0, time.Local).UnixMilli()
	engine, err := rtdbcore.Open(context.Background(), rtdbcore.DefaultOptions(dataDir))
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	ctx := context.Background()
	points := []types.WritePoint{
		{Metric: "cli.a", Point: types.Point{Timestamp: dayA, Value: types.Float64(1)}},
		{Metric: "cli.b", Point: types.Point{Timestamp: dayB, Value: types.Float64(1)}},
	}
	if _, err := engine.WriteBatch(ctx, "plant", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close engine: %v", err)
	}
	return format.DateNumberFromTimestamp(dayA), format.DateNumberFromTimestamp(dayB)
}

func TestMetadataRebuildJSONAndText(t *testing.T) {
	dataDir := tempDataDir(t)
	dayA, dayB := seedMetadataDatabase(t, dataDir)
	metadataRun := func(args ...string) (int, string, string) {
		return runCapture(t, nil, append(args, "--data-dir", dataDir)...)
	}

	code, stdout, stderr := metadataRun(
		"metadata", "rebuild", "plant",
		"--from", strconv.FormatUint(uint64(dayA), 10),
		"--to", strconv.FormatUint(uint64(dayB), 10),
		"--json")
	if code != 0 || stderr != "" {
		t.Fatalf("metadata rebuild: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var payload MetricMetadataRebuildSummary
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("parse --json payload: %v (%q)", err, stdout)
	}
	if payload.Database != "plant" || payload.StartDay == nil || *payload.StartDay != dayA ||
		payload.EndDay == nil || *payload.EndDay != dayB || payload.MetricCount != 2 {
		t.Fatalf("payload = %+v", payload)
	}
	if len(payload.RebuiltDays) != 2 || payload.RebuiltDays[0] != dayA || payload.RebuiltDays[1] != dayB {
		t.Fatalf("rebuiltDays = %v, want [%d %d]", payload.RebuiltDays, dayA, dayB)
	}

	// A range outside the stored days rebuilds nothing but still reports the current count.
	code, stdout, stderr = metadataRun(
		"metadata", "rebuild", "plant", "--from", "20200101", "--to", "20200102", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("empty range rebuild: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	payload = MetricMetadataRebuildSummary{}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("parse empty range payload: %v", err)
	}
	if len(payload.RebuiltDays) != 0 || payload.MetricCount != 2 {
		t.Fatalf("empty range payload = %+v", payload)
	}

	code, stdout, stderr = metadataRun("metadata", "rebuild", "plant")
	if code != 0 || stderr != "" {
		t.Fatalf("text rebuild: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, expected := range []string{
		"database: plant",
		"startDay: (unbounded)",
		"endDay: (unbounded)",
		fmt.Sprintf("rebuiltDays: %d, %d", dayA, dayB),
		"metricCount: 2",
	} {
		if !strings.Contains(stdout, expected) {
			t.Fatalf("text output %q does not contain %q", stdout, expected)
		}
	}
}

func TestMetadataRebuildUsageAndRuntimeErrors(t *testing.T) {
	dataDir := tempDataDir(t)
	seedMetadataDatabase(t, dataDir)
	metadataRun := func(args ...string) (int, string, string) {
		return runCapture(t, nil, append(args, "--data-dir", dataDir)...)
	}

	code, _, stderr := metadataRun("metadata", "rebuild", "plant", "--from", "2020-01-10")
	if code != 2 || !strings.Contains(stderr, "--from must use the yyyyMMdd form: 2020-01-10") {
		t.Fatalf("bad --from: code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = metadataRun("metadata", "rebuild", "plant", "--to", "bad")
	if code != 2 || !strings.Contains(stderr, "--to must use the yyyyMMdd form: bad") {
		t.Fatalf("bad --to: code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = metadataRun("metadata", "reset", "plant")
	if code != 2 || !strings.Contains(stderr, "unsupported metadata subcommand: reset (expected rebuild)") {
		t.Fatalf("bad subcommand: code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = metadataRun("metadata", "rebuild")
	if code != 2 || !strings.Contains(stderr, "missing required argument") {
		t.Fatalf("missing database: code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = metadataRun("metadata", "rebuild", "ghost", "--json")
	if code != 1 || !strings.Contains(stderr, "E_DB_NOT_FOUND") {
		t.Fatalf("unknown database: code=%d stderr=%q", code, stderr)
	}

	// The offline command must respect the same data-root lock as other maintenance commands.
	engine, err := rtdbcore.Open(context.Background(), rtdbcore.DefaultOptions(dataDir))
	if err != nil {
		t.Fatalf("open locking engine: %v", err)
	}
	defer func() { _ = engine.Close(context.Background()) }()
	code, _, stderr = metadataRun("metadata", "rebuild", "plant", "--json")
	if code != 1 || !strings.Contains(stderr, "E_DB_LOCKED") {
		t.Fatalf("lock conflict: code=%d stderr=%q", code, stderr)
	}
}
