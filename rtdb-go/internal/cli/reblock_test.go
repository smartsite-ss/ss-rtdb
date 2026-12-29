// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func TestReblockCommandJSONLifecycle(t *testing.T) {
	dataDir := tempDataDir(t)
	base := time.Date(2026, time.January, 12, 1, 0, 0, 0, time.Local).UnixMilli()
	for session := 0; session < 5; session++ {
		engine, err := rtdbcore.Open(context.Background(), rtdbcore.DefaultOptions(dataDir))
		if err != nil {
			t.Fatalf("open engine: %v", err)
		}
		points := make([]types.WritePoint, 1000)
		for index := range points {
			points[index] = types.WritePoint{
				Metric: "m.block",
				Point: types.Point{
					Timestamp: base + int64(session)*1_000_000 + int64(index),
					Value:     types.Float64(float64(index)),
				},
			}
		}
		if _, err := engine.WriteBatch(context.Background(), "plant", points); err != nil {
			t.Fatalf("write batch: %v", err)
		}
		if err := engine.Close(context.Background()); err != nil {
			t.Fatalf("close engine: %v", err)
		}
	}
	run := func(args ...string) (int, string, string) {
		return runCapture(t, nil, append(args, "--data-dir", dataDir)...)
	}

	code, stdout, stderr := run("reblock", "plant", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("reblock dry run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var planned rtdbcore.ReblockSummary
	if err := json.Unmarshal([]byte(stdout), &planned); err != nil {
		t.Fatalf("parse dry-run payload: %v (%q)", err, stdout)
	}
	if !planned.DryRun || planned.ScannedDays != 1 || planned.ScannedBlocks != 5 || planned.ScannedPoints != 5000 ||
		planned.WrittenBlocks != 1 || planned.WrittenSegments != 1 || len(planned.RewrittenDays) != 1 {
		t.Fatalf("dry-run payload = %+v", planned)
	}

	code, stdout, stderr = run("reblock", "plant", "--apply", "--target-points", "4096", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("reblock apply: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var applied rtdbcore.ReblockSummary
	if err := json.Unmarshal([]byte(stdout), &applied); err != nil {
		t.Fatalf("parse applied payload: %v (%q)", err, stdout)
	}
	if applied.DryRun || applied.TargetPoints != 4096 || applied.WrittenBlocks != 2 ||
		applied.WrittenSegments != 1 || len(applied.RewrittenDays) != 1 {
		t.Fatalf("applied payload = %+v", applied)
	}

	code, _, stderr = run("reblock", "plant", "--target-points", "abc")
	if code != 2 || !strings.Contains(stderr, "--target-points") {
		t.Fatalf("bad target-points: code=%d stderr=%q", code, stderr)
	}
	code, _, stderr = run("reblock", "plant", "--format-version", "3")
	if code != 2 || !strings.Contains(stderr, "--format-version") {
		t.Fatalf("bad format-version: code=%d stderr=%q", code, stderr)
	}
}
