// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// `rtdbctl alias` and `rtdbctl compact` exit codes, text payloads and --json output (spec/cli/commands.md).
// Mirrors the Node CLI suites in __tests__/metric-alias.test.ts and __tests__/compaction.test.ts.

package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/retention"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
)

func seedCLIPoints(t *testing.T, dataDir string, points []types.WritePoint) {
	t.Helper()
	engine, err := rtdbcore.Open(context.Background(), rtdbcore.DefaultOptions(dataDir))
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	ctx := context.Background()
	if _, err := engine.WriteBatch(ctx, "plant", points); err != nil {
		t.Fatalf("write batch: %v", err)
	}
	if err := engine.Close(ctx); err != nil {
		t.Fatalf("close engine: %v", err)
	}
}

func TestAliasCommandJSONLifecycle(t *testing.T) {
	dataDir := tempDataDir(t)
	base := time.Date(2026, time.November, 24, 10, 0, 0, 0, time.Local).UnixMilli()
	seedCLIPoints(t, dataDir, []types.WritePoint{
		{Metric: "new.metric", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
	})
	aliasRun := func(args ...string) (int, string, string) {
		return runCapture(t, nil, append(args, "--data-dir", dataDir)...)
	}

	code, stdout, stderr := aliasRun("alias", "plant", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("alias list: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var listed MetricAliasSummary
	if err := json.Unmarshal([]byte(stdout), &listed); err != nil {
		t.Fatalf("parse list payload: %v (%q)", err, stdout)
	}
	if listed.Database != "plant" || len(listed.Aliases) != 0 {
		t.Fatalf("empty list = %+v", listed)
	}

	code, stdout, stderr = aliasRun("alias", "plant", "old.metric", "mid.metric", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("alias set first: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var setFirst MetricAliasSummary
	if err := json.Unmarshal([]byte(stdout), &setFirst); err != nil {
		t.Fatalf("parse set payload: %v (%q)", err, stdout)
	}
	if setFirst.Database != "plant" || setFirst.Old != "old.metric" || setFirst.New != "mid.metric" ||
		!reflect.DeepEqual(setFirst.Aliases, map[string]string{"old.metric": "mid.metric"}) {
		t.Fatalf("set first = %+v", setFirst)
	}

	code, _, stderr = aliasRun("alias", "plant", "mid.metric", "new.metric", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("alias set second: code=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(store.MetricAliasesFilePath(filepath.Join(dataDir, "plant"))); err != nil {
		t.Fatalf("aliases.json missing: %v", err)
	}

	code, _, stderr = aliasRun("alias", "plant", "new.metric", "old.metric")
	if code != 1 || !strings.Contains(stderr, "cycle") {
		t.Fatalf("cycle rejection: code=%d stderr=%q", code, stderr)
	}

	code, stdout, stderr = aliasRun("alias", "plant", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("alias list populated: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	listed = MetricAliasSummary{}
	if err := json.Unmarshal([]byte(stdout), &listed); err != nil {
		t.Fatalf("parse populated list: %v", err)
	}
	wantAliases := map[string]string{"mid.metric": "new.metric", "old.metric": "mid.metric"}
	if !reflect.DeepEqual(listed.Aliases, wantAliases) {
		t.Fatalf("aliases = %v, want %v", listed.Aliases, wantAliases)
	}

	code, stdout, stderr = aliasRun("alias", "plant", "--remove", "old.metric", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("alias remove: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var removed MetricAliasSummary
	if err := json.Unmarshal([]byte(stdout), &removed); err != nil {
		t.Fatalf("parse remove payload: %v", err)
	}
	if removed.Removed == nil || !*removed.Removed ||
		!reflect.DeepEqual(removed.Aliases, map[string]string{"mid.metric": "new.metric"}) {
		t.Fatalf("removed = %+v", removed)
	}

	code, _, stderr = aliasRun("alias", "ghost")
	if code != 1 || !strings.Contains(stderr, "E_DB_NOT_FOUND") {
		t.Fatalf("missing database: code=%d stderr=%q", code, stderr)
	}
}

func TestCompactCommandJSONLifecycle(t *testing.T) {
	dataDir := tempDataDir(t)
	now := time.Now()
	base := time.Date(now.Year(), now.Month(), now.Day()-20, 10, 0, 0, 0, time.Local).UnixMilli()
	dayOld := format.DateNumberFromTimestamp(base)
	seedCLIPoints(t, dataDir, []types.WritePoint{
		{Metric: "temp.raw", Point: types.Point{Timestamp: base, Value: types.Float64(1)}},
		{Metric: "temp.raw", Point: types.Point{Timestamp: base + 1000, Value: types.Float64(2)}},
	})
	if err := retention.WriteRetentionPolicyFile(filepath.Join(dataDir, "plant"), 60,
		[]retention.PrefixRule{{Prefix: "temp.", RetentionDays: 5}}); err != nil {
		t.Fatalf("write retention policy: %v", err)
	}
	dayDirectory := filepath.Join(dataDir, "plant", retention.FormatDateFolderName(dayOld))
	compactRun := func(args ...string) (int, string, string) {
		return runCapture(t, nil, append(args, "--data-dir", dataDir)...)
	}

	code, stdout, stderr := compactRun("compact", "plant", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("compact dry run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var planned rtdbcore.CompactionSummary
	if err := json.Unmarshal([]byte(stdout), &planned); err != nil {
		t.Fatalf("parse dry-run payload: %v (%q)", err, stdout)
	}
	if !planned.DryRun || planned.Expire || planned.DroppedBlocks != 1 || planned.DroppedPoints != 2 ||
		planned.DeletedSegments != 1 || len(planned.DeletedDays) != 0 {
		t.Fatalf("dry-run payload = %+v", planned)
	}
	if _, err := os.Stat(dayDirectory); err != nil {
		t.Fatalf("dry run removed day directory: %v", err)
	}

	code, stdout, stderr = compactRun("compact", "plant", "--expire", "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("compact expire: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var applied rtdbcore.CompactionSummary
	if err := json.Unmarshal([]byte(stdout), &applied); err != nil {
		t.Fatalf("parse applied payload: %v (%q)", err, stdout)
	}
	if applied.DryRun || !applied.Expire || !reflect.DeepEqual(applied.DeletedDays, []uint32{dayOld}) ||
		applied.FreedBytes <= 0 {
		t.Fatalf("applied payload = %+v", applied)
	}
	if _, err := os.Stat(dayDirectory); !os.IsNotExist(err) {
		t.Fatalf("expired day directory still exists (err=%v)", err)
	}
}
