// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// These tests cover the database-level `{database}/metrics.json` derived cache: canonical encoding,
// strict validation, cascading refreshes after day sidecar changes/deletions, forced range rebuilds
// and idempotent writes. They mirror the Node suite in `__tests__/database-metrics.test.ts`.

const (
	dbMetricsFingerprintEarly = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	dbMetricsFingerprintLate  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func databaseMetricsDocument(version int, database, days, metrics, fingerprint string) string {
	// Derive the metricInfo array from the metrics names so v2 documents stay canonical.
	var names []string
	_ = json.Unmarshal([]byte(metrics), &names)
	info := make([]DatabaseMetricInfo, 0, len(names))
	for _, name := range names {
		info = append(info, DatabaseMetricInfo{Name: name, Tags: map[string]string{}})
	}
	return fmt.Sprintf(`{"version":%d,"database":%q,"days":%s,"metrics":%s,"metricInfo":%s,"fingerprint":%q}`,
		version, database, days, metrics, EncodeDatabaseMetricInfo(info), fingerprint)
}

func databaseMetricsDayJSON(day int, fingerprint string) string {
	return fmt.Sprintf(`{"day":%d,"fingerprint":%q}`, day, fingerprint)
}

func assertUint32SlicesEqual(t *testing.T, label string, actual, expected []uint32) {
	t.Helper()
	if len(actual) != len(expected) {
		t.Fatalf("%s = %v, want %v", label, actual, expected)
	}
	for index := range expected {
		if actual[index] != expected[index] {
			t.Fatalf("%s[%d] = %d, want %d", label, index, actual[index], expected[index])
		}
	}
}

func assertStoreStringSlicesEqual(t *testing.T, label string, actual, expected []string) {
	t.Helper()
	if len(actual) != len(expected) {
		t.Fatalf("%s = %v, want %v", label, actual, expected)
	}
	for index := range expected {
		if actual[index] != expected[index] {
			t.Fatalf("%s[%d] = %q, want %q", label, index, actual[index], expected[index])
		}
	}
}

func writeDatabaseMetricsFileForTest(t *testing.T, dataDir, database, content string) string {
	t.Helper()
	filePath := filepath.Join(dataDir, database, format.DatabaseMetricsFileName)
	if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
		t.Fatalf("write database metrics file: %v", err)
	}
	return filePath
}

func readDatabaseMetricsFileForTest(t *testing.T, dataDir, database string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, database, format.DatabaseMetricsFileName))
	if err != nil {
		t.Fatalf("read database metrics file: %v", err)
	}
	return string(raw)
}

func refreshDatabaseMetricsForTest(t *testing.T, dataDir, database string, options DatabaseMetricsRefreshOptions) DatabaseMetricsRefreshResult {
	t.Helper()
	options.DataDir = dataDir
	options.Database = database
	result, err := RefreshDatabaseMetrics(options)
	if err != nil {
		t.Fatalf("refresh database metrics: %v", err)
	}
	return result
}

func TestBuildDatabaseMetricsRecordAndEncode(t *testing.T) {
	record := BuildDatabaseMetricsRecord("plant", []DatabaseMetricsDaySnapshot{
		{Day: 20261205, Fingerprint: dbMetricsFingerprintLate, Metrics: []string{"😀", "\ufffd", "alpha", "中文.指标"}},
		{Day: 20261204, Fingerprint: dbMetricsFingerprintEarly, Metrics: []string{"alpha", "quote\"back\\slash", "a<b&c"}},
	}, nil, nil)
	if record.Version != DatabaseMetricsVersion || DatabaseMetricsVersion != 2 {
		t.Fatalf("version = %d, want 2", record.Version)
	}
	if record.Database != "plant" {
		t.Fatalf("database = %q, want plant", record.Database)
	}
	wantDays := []DatabaseMetricsDayEntry{
		{Day: 20261204, Fingerprint: dbMetricsFingerprintEarly},
		{Day: 20261205, Fingerprint: dbMetricsFingerprintLate},
	}
	if len(record.Days) != len(wantDays) || record.Days[0] != wantDays[0] || record.Days[1] != wantDays[1] {
		t.Fatalf("days = %v, want %v", record.Days, wantDays)
	}
	wantMetrics := []string{"a<b&c", "alpha", "quote\"back\\slash", "中文.指标", "\ufffd", "😀"}
	assertStoreStringSlicesEqual(t, "metrics", record.Metrics, wantMetrics)
	wantFingerprint := ComputeDatabaseMetricsFingerprint(wantDays, record.MetricInfo)
	if record.Fingerprint != wantFingerprint {
		t.Fatalf("fingerprint = %s, want %s", record.Fingerprint, wantFingerprint)
	}

	encoded := string(EncodeDatabaseMetricsFile(record))
	wantJSON := databaseMetricsDocument(DatabaseMetricsVersion, "plant",
		`[`+databaseMetricsDayJSON(20261204, dbMetricsFingerprintEarly)+`,`+databaseMetricsDayJSON(20261205, dbMetricsFingerprintLate)+`]`,
		`["a<b&c","alpha","quote\"back\\slash","中文.指标","`+"\ufffd"+`","😀"]`,
		wantFingerprint)
	if encoded != wantJSON {
		t.Fatalf("encoded = %s, want %s", encoded, wantJSON)
	}
	if strings.ContainsAny(encoded, "\n\r") {
		t.Fatalf("encoded document must be a single line: %s", encoded)
	}

	valid, ok := readValidDatabaseMetricsFileForRecord(t, encoded, "plant")
	if !ok {
		t.Fatal("canonical encoding was rejected")
	}
	if valid.Fingerprint != record.Fingerprint || valid.Database != record.Database {
		t.Fatalf("round-trip record = %+v", valid)
	}
	withUnknownField := strings.TrimSuffix(encoded, "}") + `,"future":true}`
	if _, ok := readValidDatabaseMetricsFileForRecord(t, withUnknownField, "plant"); !ok {
		t.Fatal("an unknown top-level field must be ignored")
	}
}

// readValidDatabaseMetricsFileForRecord writes a document into a fresh database directory and reads it back.
func readValidDatabaseMetricsFileForRecord(t *testing.T, content, database string) (DatabaseMetricsFileRecord, bool) {
	t.Helper()
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, database), 0o755); err != nil {
		t.Fatalf("create database directory: %v", err)
	}
	writeDatabaseMetricsFileForTest(t, dataDir, database, content)
	return ReadValidDatabaseMetricsFile(filepath.Join(dataDir, database), database)
}

func TestReadValidDatabaseMetricsFileRejectsInvalidDocuments(t *testing.T) {
	days := `[` + databaseMetricsDayJSON(20261204, dbMetricsFingerprintEarly) + `,` + databaseMetricsDayJSON(20261205, dbMetricsFingerprintLate) + `]`
	fingerprint := ComputeDatabaseMetricsFingerprint([]DatabaseMetricsDayEntry{
		{Day: 20261204, Fingerprint: dbMetricsFingerprintEarly},
		{Day: 20261205, Fingerprint: dbMetricsFingerprintLate},
	}, []DatabaseMetricInfo{
		{Name: "m.a", Tags: map[string]string{}},
		{Name: "m.b", Tags: map[string]string{}},
	})
	valid := databaseMetricsDocument(DatabaseMetricsVersion, "plant", days, `["m.a","m.b"]`, fingerprint)
	if _, ok := readValidDatabaseMetricsFileForRecord(t, valid, "plant"); !ok {
		t.Fatal("base document must be valid")
	}

	badDocuments := map[string]string{
		"invalid json":              `{not-json`,
		"array root":                `[]`,
		"string root":               `"metrics"`,
		"unsupported version":       databaseMetricsDocument(DatabaseMetricsVersion+1, "plant", days, `["m.a"]`, fingerprint),
		"version as string":         databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `["m.a"]`, fingerprint),
		"database mismatch":         databaseMetricsDocument(DatabaseMetricsVersion,"other", days, `["m.a"]`, fingerprint),
		"missing days":              `{"version":1,"database":"plant","metrics":["m.a"],"fingerprint":"` + fingerprint + `"}`,
		"days not array":            databaseMetricsDocument(DatabaseMetricsVersion,"plant", `{}`, `["m.a"]`, fingerprint),
		"days unsorted":             databaseMetricsDocument(DatabaseMetricsVersion,"plant", `[`+databaseMetricsDayJSON(20261205, dbMetricsFingerprintLate)+`,`+databaseMetricsDayJSON(20261204, dbMetricsFingerprintEarly)+`]`, `["m.a"]`, fingerprint),
		"duplicate day":             databaseMetricsDocument(DatabaseMetricsVersion,"plant", `[`+databaseMetricsDayJSON(20261204, dbMetricsFingerprintEarly)+`,`+databaseMetricsDayJSON(20261204, dbMetricsFingerprintEarly)+`]`, `["m.a"]`, fingerprint),
		"day as string":             databaseMetricsDocument(DatabaseMetricsVersion,"plant", `[{"day":"20261204","fingerprint":"`+dbMetricsFingerprintEarly+`"}]`, `["m.a"]`, fingerprint),
		"day as fraction":           databaseMetricsDocument(DatabaseMetricsVersion,"plant", `[{"day":20261204.5,"fingerprint":"`+dbMetricsFingerprintEarly+`"}]`, `["m.a"]`, fingerprint),
		"invalid calendar day":      databaseMetricsDocument(DatabaseMetricsVersion,"plant", `[`+databaseMetricsDayJSON(20260230, dbMetricsFingerprintEarly)+`]`, `["m.a"]`, fingerprint),
		"entry fingerprint upper":   databaseMetricsDocument(DatabaseMetricsVersion,"plant", `[`+databaseMetricsDayJSON(20261204, strings.ToUpper(dbMetricsFingerprintEarly))+`]`, `["m.a"]`, fingerprint),
		"entry fingerprint short":   databaseMetricsDocument(DatabaseMetricsVersion,"plant", `[`+databaseMetricsDayJSON(20261204, dbMetricsFingerprintEarly[:63])+`]`, `["m.a"]`, fingerprint),
		"metrics not array":         databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `"m.a"`, fingerprint),
		"non-string metric":         databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `["m.a",7]`, fingerprint),
		"metrics descending":        databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `["m.b","m.a"]`, fingerprint),
		"metrics duplicate":         databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `["m.a","m.a"]`, fingerprint),
		"metrics in UTF-16 order":   databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `["😀","\ufffd"]`, fingerprint),
		"fingerprint uppercase":     databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `["m.a"]`, strings.ToUpper(fingerprint)),
		"fingerprint mismatch":      databaseMetricsDocument(DatabaseMetricsVersion,"plant", days, `["m.a"]`, strings.Repeat("f", 64)),
		"missing fingerprint field": `{"version":1,"database":"plant","days":` + days + `,"metrics":["m.a"]}`,
	}
	// The "version as string" case needs an actual JSON string; rebuild it explicitly.
	badDocuments["version as string"] = `{"version":"1","database":"plant","days":` + days + `,"metrics":["m.a"],"fingerprint":"` + fingerprint + `"}`

	for label, content := range badDocuments {
		if _, ok := readValidDatabaseMetricsFileForRecord(t, content, "plant"); ok {
			t.Fatalf("%s was accepted: %s", label, content)
		}
	}

	dataDir := t.TempDir()
	databaseDirectory := filepath.Join(dataDir, "plant")
	if err := os.MkdirAll(databaseDirectory, 0o755); err != nil {
		t.Fatalf("create database directory: %v", err)
	}
	filePath := writeDatabaseMetricsFileForTest(t, dataDir, "plant", valid)
	if err := os.Truncate(filePath, DatabaseMetricsMaxBytes+1); err != nil {
		t.Fatalf("truncate database metrics file: %v", err)
	}
	if _, ok := ReadValidDatabaseMetricsFile(databaseDirectory, "plant"); ok {
		t.Fatal("an oversized database metrics file must be rejected")
	}
}

func TestRefreshDatabaseMetricsCascadesAndIsIdempotent(t *testing.T) {
	dataDir := t.TempDir()
	dayA := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayB := time.Date(2020, time.January, 11, 10, 0, 0, 0, time.Local).UnixMilli()
	dayANumber := format.DateNumberFromTimestamp(dayA)
	dayBNumber := format.DateNumberFromTimestamp(dayB)

	appender, err := OpenAppender(AppenderOptions{DataDir: dataDir, Database: "plant", CreatedAt: dayA})
	if err != nil {
		t.Fatalf("open appender: %v", err)
	}
	appendMetricBlock(t, appender, "m.a", dayA)
	appendMetricBlock(t, appender, "m.b", dayA+1000)
	appendMetricBlock(t, appender, "m.b", dayB)
	appendMetricBlock(t, appender, "m.c", dayB+1000)
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}

	first := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{Persist: true})
	assertUint32SlicesEqual(t, "rebuilt days", first.RebuiltDays, []uint32{dayANumber, dayBNumber})
	if !first.Persisted {
		t.Fatal("first refresh did not persist")
	}
	wantDays := []DatabaseMetricsDayEntry{{Day: dayANumber}, {Day: dayBNumber}}
	if len(first.Record.Days) != 2 || first.Record.Days[0].Day != dayANumber || first.Record.Days[1].Day != dayBNumber {
		t.Fatalf("record days = %v", first.Record.Days)
	}
	assertStoreStringSlicesEqual(t, "record metrics", first.Record.Metrics, []string{"m.a", "m.b", "m.c"})
	wantDays[0].Fingerprint = first.Record.Days[0].Fingerprint
	wantDays[1].Fingerprint = first.Record.Days[1].Fingerprint
	if first.Record.Fingerprint != ComputeDatabaseMetricsFingerprint(wantDays, first.Record.MetricInfo) {
		t.Fatal("database fingerprint does not match its day entries")
	}
	filePath := filepath.Join(dataDir, "plant", format.DatabaseMetricsFileName)
	if raw, err := os.ReadFile(filePath); err != nil || string(raw) != string(EncodeDatabaseMetricsFile(first.Record)) {
		t.Fatalf("metrics.json bytes differ: %v", err)
	}
	for _, day := range []uint32{dayANumber, dayBNumber} {
		if _, err := os.Stat(dayMetricsPath(dataDir, day)); err != nil {
			t.Fatalf("missing day sidecar for %d: %v", day, err)
		}
	}

	// A second refresh reuses both sidecars and leaves the database file untouched.
	before, err := os.Stat(filePath)
	if err != nil {
		t.Fatalf("stat metrics.json: %v", err)
	}
	second := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{Persist: true})
	assertUint32SlicesEqual(t, "idempotent rebuilt days", second.RebuiltDays, []uint32{})
	if string(EncodeDatabaseMetricsFile(second.Record)) != string(EncodeDatabaseMetricsFile(first.Record)) {
		t.Fatal("idempotent refresh changed the record")
	}
	after, err := os.Stat(filePath)
	if err != nil || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("idempotent refresh rewrote metrics.json: %v", err)
	}

	// Excluded days are omitted from the record.
	excluded := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{
		Persist:      true,
		ExcludedDays: map[uint32]struct{}{dayBNumber: {}},
	})
	assertUint32SlicesEqual(t, "excluded days", []uint32{}, excluded.RebuiltDays)
	if len(excluded.Record.Days) != 1 || excluded.Record.Days[0].Day != dayANumber {
		t.Fatalf("excluded record days = %v", excluded.Record.Days)
	}
	assertStoreStringSlicesEqual(t, "excluded metrics", excluded.Record.Metrics, []string{"m.a", "m.b"})

	// Touching a segment invalidates only that day's fingerprint.
	dayADirectory := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", dayANumber))
	entries, err := os.ReadDir(dayADirectory)
	if err != nil {
		t.Fatalf("read day A directory: %v", err)
	}
	segmentPath := ""
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".seg" {
			segmentPath = filepath.Join(dayADirectory, entry.Name())
			break
		}
	}
	if segmentPath == "" {
		t.Fatal("no segment in day A")
	}
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(segmentPath, future, future); err != nil {
		t.Fatalf("touch segment: %v", err)
	}
	touched := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{Persist: true})
	assertUint32SlicesEqual(t, "touched rebuilt days", touched.RebuiltDays, []uint32{dayANumber})
	if touched.Record.Days[0].Fingerprint == first.Record.Days[0].Fingerprint {
		t.Fatal("touching a segment did not change the day fingerprint")
	}
	if touched.Record.Days[1].Fingerprint != first.Record.Days[1].Fingerprint {
		t.Fatal("touching day A changed day B's fingerprint")
	}

	// Adding a metric in a historical day changes the union.
	appender, err = OpenAppender(AppenderOptions{DataDir: dataDir, Database: "plant", CreatedAt: dayA})
	if err != nil {
		t.Fatalf("reopen appender: %v", err)
	}
	appendMetricBlock(t, appender, "m.d", dayA+5000)
	if err := appender.Close(); err != nil {
		t.Fatalf("close second appender: %v", err)
	}
	added := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{Persist: true})
	assertUint32SlicesEqual(t, "added rebuilt days", added.RebuiltDays, []uint32{dayANumber})
	assertStoreStringSlicesEqual(t, "added metrics", added.Record.Metrics, []string{"m.a", "m.b", "m.c", "m.d"})

	// Removing a day directory drops its entry and its day-only names.
	if err := os.RemoveAll(filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", dayBNumber))); err != nil {
		t.Fatalf("remove day B: %v", err)
	}
	removed := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{Persist: true})
	assertUint32SlicesEqual(t, "removed rebuilt days", removed.RebuiltDays, []uint32{})
	if len(removed.Record.Days) != 1 || removed.Record.Days[0].Day != dayANumber {
		t.Fatalf("removed record days = %v", removed.Record.Days)
	}
	assertStoreStringSlicesEqual(t, "removed metrics", removed.Record.Metrics, []string{"m.a", "m.b", "m.d"})

	// A tampered but fingerprint-valid sidecar is reused; a forced day ignores it.
	tampered, err := LoadDayMetrics(DayMetricsLoadOptions{DataDir: dataDir, Database: "plant", DateNumber: dayANumber, Persist: false})
	if err != nil {
		t.Fatalf("load day A: %v", err)
	}
	// The day sidecar uses a different field order; write its exact canonical layout with a bad metric list.
	tamperedBytes := []byte(fmt.Sprintf(`{"version":%d,"day":%d,"fingerprint":%q,"metrics":["ghost.metric"]}`,
		DayMetricsVersion, dayANumber, tampered.Fingerprint))
	sidecarPath := dayMetricsPath(dataDir, dayANumber)
	if err := os.WriteFile(sidecarPath, tamperedBytes, 0o644); err != nil {
		t.Fatalf("tamper sidecar: %v", err)
	}
	reusedTampered := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{Persist: true})
	assertUint32SlicesEqual(t, "tampered rebuilt days", reusedTampered.RebuiltDays, []uint32{})
	assertStoreStringSlicesEqual(t, "tampered metrics", reusedTampered.Record.Metrics, []string{"ghost.metric"})

	forced := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{
		Persist:    true,
		ForcedDays: map[uint32]struct{}{dayANumber: {}},
	})
	assertUint32SlicesEqual(t, "forced rebuilt days", forced.RebuiltDays, []uint32{dayANumber})
	assertStoreStringSlicesEqual(t, "forced metrics", forced.Record.Metrics, []string{"m.a", "m.b", "m.d"})
	repaired, err := LoadDayMetrics(DayMetricsLoadOptions{DataDir: dataDir, Database: "plant", DateNumber: dayANumber, Persist: false})
	if err != nil {
		t.Fatalf("reload repaired sidecar: %v", err)
	}
	assertStoreStringSlicesEqual(t, "repaired sidecar", repaired.Metrics, []string{"m.a", "m.b", "m.d"})
}

func TestRefreshDatabaseMetricsPersistAndScope(t *testing.T) {
	dataDir := t.TempDir()
	day := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayNumber := format.DateNumberFromTimestamp(day)
	appender := openDayMetricsAppender(t, dataDir)
	appendMetricBlock(t, appender, "m.a", day)
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}

	result := refreshDatabaseMetricsForTest(t, dataDir, "plant", DatabaseMetricsRefreshOptions{Persist: false})
	assertUint32SlicesEqual(t, "rebuilt days", result.RebuiltDays, []uint32{dayNumber})
	assertStoreStringSlicesEqual(t, "metrics", result.Record.Metrics, []string{"m.a"})
	if _, err := os.Stat(filepath.Join(dataDir, "plant", format.DatabaseMetricsFileName)); !os.IsNotExist(err) {
		t.Fatalf("persist=false must not write metrics.json: %v", err)
	}
	if _, err := os.Stat(dayMetricsPath(dataDir, dayNumber)); !os.IsNotExist(err) {
		t.Fatalf("persist=false must not write a day sidecar: %v", err)
	}

	emptyDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(emptyDir, "plant"), 0o755); err != nil {
		t.Fatalf("create empty database directory: %v", err)
	}
	empty := refreshDatabaseMetricsForTest(t, emptyDir, "plant", DatabaseMetricsRefreshOptions{Persist: true})
	if len(empty.Record.Days) != 0 || len(empty.Record.Metrics) != 0 {
		t.Fatalf("empty record = %+v", empty.Record)
	}
	if _, err := os.Stat(filepath.Join(emptyDir, "plant", format.DatabaseMetricsFileName)); !os.IsNotExist(err) {
		t.Fatalf("an empty database must not get a metrics.json: %v", err)
	}
}

func TestDayDirectoryHasSegmentFilesAndReadFromSegments(t *testing.T) {
	day := time.Date(2020, time.January, 10, 10, 0, 0, 0, time.Local).UnixMilli()
	dayNumber := format.DateNumberFromTimestamp(day)

	// Build one real sealed segment in a source data root.
	sourceDir := t.TempDir()
	appender := openDayMetricsAppender(t, sourceDir)
	appendMetricBlock(t, appender, "m.from.segments", day)
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}
	sourceDay := filepath.Join(sourceDir, "plant", fmt.Sprintf("%08d", dayNumber))
	entries, err := os.ReadDir(sourceDay)
	if err != nil {
		t.Fatalf("read source day directory: %v", err)
	}
	segmentBytes := map[string][]byte{}
	for _, entry := range entries {
		segmentBytes[entry.Name()], err = os.ReadFile(filepath.Join(sourceDay, entry.Name()))
		if err != nil {
			t.Fatalf("read source file %s: %v", entry.Name(), err)
		}
	}

	dataDir := t.TempDir()
	dayDirectory := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", dayNumber))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	has, err := DayDirectoryHasSegmentFiles(dayDirectory, dayNumber)
	if err != nil || has {
		t.Fatalf("empty day: has=%v err=%v", has, err)
	}
	if err := os.WriteFile(filepath.Join(dayDirectory, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write unrelated file: %v", err)
	}
	has, err = DayDirectoryHasSegmentFiles(dayDirectory, dayNumber)
	if err != nil || has {
		t.Fatalf("day with unrelated file: has=%v err=%v", has, err)
	}
	for name, bytes := range segmentBytes {
		if err := os.WriteFile(filepath.Join(dayDirectory, name), bytes, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	has, err = DayDirectoryHasSegmentFiles(dayDirectory, dayNumber)
	if err != nil || !has {
		t.Fatalf("day with a segment: has=%v err=%v", has, err)
	}

	// A read from segments ignores sidecars and never persists one.
	snapshot, err := ReadDayMetricsFromSegments(DayMetricsSegmentReadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dayNumber,
	})
	if err != nil {
		t.Fatalf("read from segments: %v", err)
	}
	if !snapshot.Rebuilt || snapshot.Persisted {
		t.Fatalf("rebuilt/persisted = %v/%v, want true/false", snapshot.Rebuilt, snapshot.Persisted)
	}
	assertStoreStringSlicesEqual(t, "segment metrics", snapshot.Metrics, []string{"m.from.segments"})
	if _, err := os.Stat(dayMetricsPath(dataDir, dayNumber)); !os.IsNotExist(err) {
		t.Fatalf("reading from segments must not write a sidecar: %v", err)
	}
}

func TestComputeDatabaseMetricsFingerprintIsOrderIndependent(t *testing.T) {
	entries := []DatabaseMetricsDayEntry{
		{Day: 20261205, Fingerprint: dbMetricsFingerprintLate},
		{Day: 20261204, Fingerprint: dbMetricsFingerprintEarly},
	}
	forward := ComputeDatabaseMetricsFingerprint(entries, nil)
	reversed := ComputeDatabaseMetricsFingerprint([]DatabaseMetricsDayEntry{entries[1], entries[0]}, nil)
	if forward != reversed || len(forward) != 64 {
		t.Fatalf("fingerprints = %s / %s", forward, reversed)
	}
}
