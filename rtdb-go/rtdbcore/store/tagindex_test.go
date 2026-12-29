// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func sampleTagIndexRecord(database string, fingerprint string) DatabaseMetricsFileRecord {
	metrics := []string{"m.a", "m.b", "m.c"}
	return DatabaseMetricsFileRecord{
		Version:     DatabaseMetricsVersion,
		Database:    database,
		Days:        []DatabaseMetricsDayEntry{},
		Metrics:     metrics,
		MetricInfo: []DatabaseMetricInfo{
			{Name: "m.a", ValueType: 1, Tags: map[string]string{"site": "A", "kind": "kwh"}},
			{Name: "m.b", ValueType: 1, Tags: map[string]string{"site": "A"}},
			{Name: "m.c", ValueType: 1, Tags: map[string]string{"site": "B", "kind": "kwh"}},
		},
		Fingerprint: fingerprint,
	}
}

func TestTagIndexBuildAndEncodeCanonical(t *testing.T) {
	record := BuildTagIndex(sampleTagIndexRecord("plant", "1111111111111111111111111111111111111111111111111111111111111111"))
	if len(record.Entries) != 3 {
		t.Fatalf("entries = %+v", record.Entries)
	}
	shapes := [][3]any{}
	for _, entry := range record.Entries {
		shapes = append(shapes, [3]any{entry.Key, entry.Value, entry.Metrics})
	}
	wantShapes := [][3]any{
		{"kind", "kwh", []string{"m.a", "m.c"}},
		{"site", "A", []string{"m.a", "m.b"}},
		{"site", "B", []string{"m.c"}},
	}
	if !reflect.DeepEqual(shapes, wantShapes) {
		t.Fatalf("entries = %+v", shapes)
	}
	encoded := string(EncodeTagIndexFile(record))
	want := `{"version":1,"database":"plant","fingerprint":"1111111111111111111111111111111111111111111111111111111111111111","entries":[{"key":"kind","value":"kwh","metrics":["m.a","m.c"]},{"key":"site","value":"A","metrics":["m.a","m.b"]},{"key":"site","value":"B","metrics":["m.c"]}]}`
	if encoded != want {
		t.Fatalf("encoded = %q, want %q", encoded, want)
	}
}

func TestTagIndexValidateRejectsMisordered(t *testing.T) {
	directory := t.TempDir()
	fingerprint := "1111111111111111111111111111111111111111111111111111111111111111"
	record := BuildTagIndex(sampleTagIndexRecord("plant", fingerprint))
	if record.Version != TagIndexVersion || record.Database != "plant" {
		t.Fatalf("record header = %+v", record)
	}
	if err := os.WriteFile(TagIndexFilePath(directory), EncodeTagIndexFile(record), 0o644); err != nil {
		t.Fatalf("write tag index: %v", err)
	}
	if _, ok := ReadValidTagIndexFile(directory, "plant"); !ok {
		t.Fatal("valid tag index rejected")
	}
	if _, ok := ReadValidTagIndexFile(directory, "other"); ok {
		t.Fatal("database mismatch must be rejected")
	}
	reordered := TagIndexRecord{
		Version:     record.Version,
		Database:    record.Database,
		Fingerprint: record.Fingerprint,
		Entries:     []TagIndexEntry{record.Entries[2], record.Entries[1], record.Entries[0]},
	}
	if err := os.WriteFile(TagIndexFilePath(directory), EncodeTagIndexFile(reordered), 0o644); err != nil {
		t.Fatalf("write reordered tag index: %v", err)
	}
	if _, ok := ReadValidTagIndexFile(directory, "plant"); ok {
		t.Fatal("misordered entries must be rejected")
	}
	unsortedMetrics := record
	unsortedMetrics.Entries = append([]TagIndexEntry(nil), record.Entries...)
	unsortedMetrics.Entries[0].Metrics = []string{"m.c", "m.a"}
	if err := os.WriteFile(TagIndexFilePath(directory), EncodeTagIndexFile(unsortedMetrics), 0o644); err != nil {
		t.Fatalf("write unsorted metrics: %v", err)
	}
	if _, ok := ReadValidTagIndexFile(directory, "plant"); ok {
		t.Fatal("misordered metrics must be rejected")
	}
}

func TestQueryTagIndexAndStaleRebuild(t *testing.T) {
	directory := t.TempDir()
	fingerprintOne := "1111111111111111111111111111111111111111111111111111111111111111"
	record := sampleTagIndexRecord("plant", fingerprintOne)
	if got := QueryTagIndex(directory, record, [][2]string{{"site", "A"}}); !reflect.DeepEqual(got, []string{"m.a", "m.b"}) {
		t.Fatalf("site A = %v", got)
	}
	if got := QueryTagIndex(directory, record, [][2]string{{"site", "A"}, {"kind", "kwh"}}); !reflect.DeepEqual(got, []string{"m.a"}) {
		t.Fatalf("intersection = %v", got)
	}
	if got := QueryTagIndex(directory, record, [][2]string{{"site", "Z"}}); len(got) != 0 {
		t.Fatalf("unknown tag = %v", got)
	}
	indexed, ok := ReadValidTagIndexFile(directory, "plant")
	if !ok || indexed.Fingerprint != fingerprintOne {
		t.Fatalf("index not written: %+v ok=%v", indexed, ok)
	}

	fingerprintTwo := "2222222222222222222222222222222222222222222222222222222222222222"
	stale := sampleTagIndexRecord("plant", fingerprintTwo)
	stale.MetricInfo[1].Tags = map[string]string{"site": "B"}
	if got := QueryTagIndex(directory, stale, [][2]string{{"site", "B"}}); !reflect.DeepEqual(got, []string{"m.b", "m.c"}) {
		t.Fatalf("stale rebuild = %v", got)
	}
	content, err := os.ReadFile(TagIndexFilePath(directory))
	if err != nil {
		t.Fatalf("read tag index: %v", err)
	}
	if string(content) != string(EncodeTagIndexFile(BuildTagIndex(stale))) {
		t.Fatalf("rebuilt index content mismatch")
	}

	if err := os.Remove(TagIndexFilePath(directory)); err != nil {
		t.Fatalf("remove tag index: %v", err)
	}
	if got := QueryTagIndex(directory, stale, [][2]string{{"kind", "kwh"}}); !reflect.DeepEqual(got, []string{"m.a", "m.c"}) {
		t.Fatalf("missing index rebuild = %v", got)
	}
	if _, err := os.Stat(TagIndexFilePath(directory)); err != nil {
		t.Fatalf("missing index not rewritten: %v", err)
	}

	if err := os.WriteFile(TagIndexFilePath(directory), []byte(`{"broken":`), 0o644); err != nil {
		t.Fatalf("write broken index: %v", err)
	}
	if got := QueryTagIndex(directory, stale, [][2]string{{"site", "A"}}); !reflect.DeepEqual(got, []string{"m.a"}) {
		t.Fatalf("malformed index rebuild = %v", got)
	}
}

func TestWriteDatabaseMetricsFileRefreshesTagIndex(t *testing.T) {
	directory := t.TempDir()
	databaseDirectory := filepath.Join(directory, "plant")
	if err := os.MkdirAll(databaseDirectory, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	info := []DatabaseMetricInfo{
		{Name: "m.a", ValueType: 1, Tags: map[string]string{"site": "A"}},
		{Name: "m.b", ValueType: 1, Tags: map[string]string{"site": "B"}},
	}
	record := BuildDatabaseMetricsRecord("plant", []DatabaseMetricsDaySnapshot{{
		Day:         20261224,
		Fingerprint: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Metrics:     []string{"m.a", "m.b"},
	}}, info, nil)
	filePath := filepath.Join(databaseDirectory, "metrics.json")
	if !WriteDatabaseMetricsFile(filePath, record) {
		t.Fatal("write metrics.json failed")
	}
	index, ok := ReadValidTagIndexFile(databaseDirectory, "plant")
	if !ok || index.Fingerprint != record.Fingerprint || len(index.Entries) != 2 {
		t.Fatalf("tag index not refreshed: %+v ok=%v", index, ok)
	}
	// An unchanged rewrite still keeps the derived index present (and identical).
	if err := os.Remove(TagIndexFilePath(databaseDirectory)); err != nil {
		t.Fatalf("remove tag index: %v", err)
	}
	if !WriteDatabaseMetricsFile(filePath, record) {
		t.Fatal("second write metrics.json failed")
	}
	if _, ok := ReadValidTagIndexFile(databaseDirectory, "plant"); !ok {
		t.Fatal("tag index not rewritten on unchanged metrics.json path")
	}
	entries, err := os.ReadDir(databaseDirectory)
	if err != nil {
		t.Fatalf("read database dir: %v", err)
	}
	found := false
	for _, entry := range entries {
		if entry.Name() == TagIndexFileName {
			found = true
		}
	}
	if !found {
		t.Fatal("tag-index.json missing")
	}
}
