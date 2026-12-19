// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

func openDayMetricsAppender(t *testing.T, dataDir string) *Appender {
	t.Helper()
	appender, err := OpenAppender(AppenderOptions{DataDir: dataDir, Database: "plant"})
	if err != nil {
		t.Fatalf("open appender: %v", err)
	}
	return appender
}

func appendMetricBlock(t *testing.T, appender *Appender, metric string, first int64) {
	t.Helper()
	if _, err := appender.AppendBlock(mustBlock(t, floatBlock(metric, first, first+1))); err != nil {
		t.Fatalf("append block %s: %v", metric, err)
	}
}

func dayMetricsPath(dataDir string, dateNumber uint32) string {
	return filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", dateNumber), format.FormatDayMetricsFileName(dateNumber))
}

func TestLoadDayMetricsRebuildsSealedAndSortsUTF8(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	dateNumber := format.DateNumberFromTimestamp(base)
	metrics := []string{"alpha", "zeta", "中文.指标", "quote\"back\\slash", "a<b&c", "\ufffd", "😀"}
	appender := openDayMetricsAppender(t, dataDir)
	for index, metric := range metrics {
		appendMetricBlock(t, appender, metric, base+int64(index*1000))
	}
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}

	snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load day metrics: %v", err)
	}
	expectedOrder := []string{"a<b&c", "alpha", "quote\"back\\slash", "zeta", "中文.指标", "\ufffd", "😀"}
	if !snapshot.Rebuilt || !snapshot.Persisted {
		t.Fatalf("rebuilt/persisted = %v/%v, want true/true", snapshot.Rebuilt, snapshot.Persisted)
	}
	if len(snapshot.Metrics) != len(expectedOrder) {
		t.Fatalf("metrics = %v, want %v", snapshot.Metrics, expectedOrder)
	}
	for index := range expectedOrder {
		if snapshot.Metrics[index] != expectedOrder[index] {
			t.Fatalf("metrics[%d] = %q, want %q", index, snapshot.Metrics[index], expectedOrder[index])
		}
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(snapshot.Fingerprint) {
		t.Fatalf("fingerprint = %q, want 64 lowercase hex digits", snapshot.Fingerprint)
	}

	sidecarPath := dayMetricsPath(dataDir, dateNumber)
	raw, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	expectedBytes := EncodeDayMetricsFile(DayMetricsFileRecord{
		Version: DayMetricsVersion, Day: dateNumber, Fingerprint: snapshot.Fingerprint, Metrics: expectedOrder,
	})
	if string(raw) != string(expectedBytes) {
		t.Fatalf("sidecar bytes = %s, want %s", raw, expectedBytes)
	}

	// A valid sidecar is read as-is (no rebuild, no rewrite).
	reused, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("reload day metrics: %v", err)
	}
	if reused.Rebuilt || reused.Persisted {
		t.Fatalf("reused rebuilt/persisted = %v/%v, want false/false", reused.Rebuilt, reused.Persisted)
	}
	if len(reused.Metrics) != len(expectedOrder) {
		t.Fatalf("reused metrics = %v, want %v", reused.Metrics, expectedOrder)
	}
}

func TestEncodeDayMetricsFileMatchesNodeEscaping(t *testing.T) {
	encoded := EncodeDayMetricsFile(DayMetricsFileRecord{
		Version:     1,
		Day:         20261205,
		Fingerprint: "abc",
		Metrics:     []string{"m\u0001x", "tab\there", "quote\"back\\slash"},
	})
	expected := `{"version":1,"day":20261205,"fingerprint":"abc","metrics":["m\u0001x","tab\there","quote\"back\\slash"]}`
	if string(encoded) != expected {
		t.Fatalf("encoded = %s, want %s", encoded, expected)
	}
}

func TestLoadDayMetricsRebuildsInvalidSidecars(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	dateNumber := format.DateNumberFromTimestamp(base)
	appender := openDayMetricsAppender(t, dataDir)
	appendMetricBlock(t, appender, "m.a", base)
	appendMetricBlock(t, appender, "m.b", base+1000)
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}

	first, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load day metrics: %v", err)
	}
	if !first.Rebuilt || !first.Persisted {
		t.Fatalf("first rebuilt/persisted = %v/%v, want true/true", first.Rebuilt, first.Persisted)
	}
	sidecarPath := dayMetricsPath(dataDir, dateNumber)
	validRaw, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatalf("read valid sidecar: %v", err)
	}
	validText := string(validRaw)

	dayLabel := strconv.FormatUint(uint64(dateNumber), 10)
	fingerprint := first.Fingerprint
	badTexts := map[string]string{
		"invalid json":          `{not-json`,
		"unsupported version":   `{"version":2,"day":` + dayLabel + `,"fingerprint":"` + fingerprint + `","metrics":["m.a","m.b"]}`,
		"day mismatch":          `{"version":1,"day":` + strconv.FormatUint(uint64(dateNumber+1), 10) + `,"fingerprint":"` + fingerprint + `","metrics":["m.a","m.b"]}`,
		"fingerprint mismatch":  `{"version":1,"day":` + dayLabel + `,"fingerprint":"` + strings.Repeat("0", 64) + `","metrics":["m.a","m.b"]}`,
		"non-string metric":     `{"version":1,"day":` + dayLabel + `,"fingerprint":"` + fingerprint + `","metrics":["m.a",7]}`,
		"non-array metrics":     `{"version":1,"day":` + dayLabel + `,"fingerprint":"` + fingerprint + `","metrics":"m.a"}`,
		"missing metrics field": `{"version":1,"day":` + dayLabel + `,"fingerprint":"` + fingerprint + `"}`,
	}
	for label, text := range badTexts {
		if err := os.WriteFile(sidecarPath, []byte(text), 0o644); err != nil {
			t.Fatalf("write bad sidecar (%s): %v", label, err)
		}
		snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
			DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
		})
		if err != nil {
			t.Fatalf("load (%s): %v", label, err)
		}
		if !snapshot.Rebuilt || !snapshot.Persisted {
			t.Fatalf("%s: rebuilt/persisted = %v/%v, want true/true", label, snapshot.Rebuilt, snapshot.Persisted)
		}
		if len(snapshot.Metrics) != 2 || snapshot.Metrics[0] != "m.a" || snapshot.Metrics[1] != "m.b" {
			t.Fatalf("%s: metrics = %v, want [m.a m.b]", label, snapshot.Metrics)
		}
		rewritten, err := os.ReadFile(sidecarPath)
		if err != nil {
			t.Fatalf("%s: reread sidecar: %v", label, err)
		}
		if string(rewritten) != validText {
			t.Fatalf("%s: rewritten sidecar = %s, want %s", label, rewritten, validText)
		}
	}

	// Segment mtime change (e.g. copy/restore touching the file) invalidates the fingerprint.
	dayDirectory := filepath.Dir(sidecarPath)
	segmentEntries, err := os.ReadDir(dayDirectory)
	if err != nil {
		t.Fatalf("read day directory: %v", err)
	}
	segmentPath := ""
	for _, entry := range segmentEntries {
		if filepath.Ext(entry.Name()) == ".seg" {
			segmentPath = filepath.Join(dayDirectory, entry.Name())
			break
		}
	}
	if segmentPath == "" {
		t.Fatal("no segment file found")
	}
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(segmentPath, future, future); err != nil {
		t.Fatalf("touch segment: %v", err)
	}
	afterTouch, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load after touch: %v", err)
	}
	if !afterTouch.Rebuilt || !afterTouch.Persisted {
		t.Fatalf("after touch rebuilt/persisted = %v/%v, want true/true", afterTouch.Rebuilt, afterTouch.Persisted)
	}
	if afterTouch.Fingerprint == first.Fingerprint {
		t.Fatal("fingerprint did not change after touching the segment")
	}
	if len(afterTouch.Metrics) != 2 || afterTouch.Metrics[0] != "m.a" || afterTouch.Metrics[1] != "m.b" {
		t.Fatalf("after touch metrics = %v", afterTouch.Metrics)
	}

	// Removing the `.idx` mirror (not part of the fingerprint) forces the block-header scan path.
	indexEntries, err := os.ReadDir(dayDirectory)
	if err != nil {
		t.Fatalf("read day directory: %v", err)
	}
	for _, entry := range indexEntries {
		if filepath.Ext(entry.Name()) == ".idx" {
			if err := os.Remove(filepath.Join(dayDirectory, entry.Name())); err != nil {
				t.Fatalf("remove idx: %v", err)
			}
		}
	}
	if err := os.Remove(sidecarPath); err != nil {
		t.Fatalf("remove sidecar: %v", err)
	}
	afterMirrorRemoval, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load after mirror removal: %v", err)
	}
	if !afterMirrorRemoval.Rebuilt {
		t.Fatal("expected a rebuild after removing the .idx mirror")
	}
	if len(afterMirrorRemoval.Metrics) != 2 || afterMirrorRemoval.Metrics[0] != "m.a" || afterMirrorRemoval.Metrics[1] != "m.b" {
		t.Fatalf("after mirror removal metrics = %v", afterMirrorRemoval.Metrics)
	}
}

func TestLoadDayMetricsUnsealedSegmentScan(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	dateNumber := format.DateNumberFromTimestamp(base)
	appender := openDayMetricsAppender(t, dataDir)
	appendMetricBlock(t, appender, "m.open", base)
	appendMetricBlock(t, appender, "m.second", base+1000)

	// While the segment is still unsealed (no footer, no `.idx`) the block-header scan recovers both names.
	snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: false,
	})
	if err != nil {
		t.Fatalf("load unsealed day metrics: %v", err)
	}
	if !snapshot.Rebuilt || snapshot.Persisted {
		t.Fatalf("rebuilt/persisted = %v/%v, want true/false", snapshot.Rebuilt, snapshot.Persisted)
	}
	if len(snapshot.Metrics) != 2 || snapshot.Metrics[0] != "m.open" || snapshot.Metrics[1] != "m.second" {
		t.Fatalf("metrics = %v, want [m.open m.second]", snapshot.Metrics)
	}
	if _, err := os.Stat(dayMetricsPath(dataDir, dateNumber)); err == nil {
		t.Fatal("an unpersisted load must not write a sidecar")
	}
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}
}

func TestLoadDayMetricsEmptyAndMissingDay(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	dateNumber := format.DateNumberFromTimestamp(base)
	dayDirectory := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", dateNumber))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	sidecarPath := filepath.Join(dayDirectory, format.FormatDayMetricsFileName(dateNumber))
	if err := os.WriteFile(sidecarPath, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale sidecar: %v", err)
	}
	snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load empty day: %v", err)
	}
	if snapshot.Rebuilt || snapshot.Persisted || len(snapshot.Metrics) != 0 {
		t.Fatalf("empty day rebuilt/persisted/metrics = %v/%v/%v", snapshot.Rebuilt, snapshot.Persisted, snapshot.Metrics)
	}
	if _, err := os.Stat(sidecarPath); !os.IsNotExist(err) {
		t.Fatalf("stale sidecar must be removed, stat error = %v", err)
	}

	missingDay := dateNumber + 1
	missing, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: missingDay, Persist: true,
	})
	if err != nil {
		t.Fatalf("load missing day: %v", err)
	}
	if missing.Persisted || len(missing.Metrics) != 0 {
		t.Fatalf("missing day persisted/metrics = %v/%v", missing.Persisted, missing.Metrics)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", missingDay))); !os.IsNotExist(err) {
		t.Fatalf("missing day directory must not be created, stat error = %v", err)
	}
}

func TestLoadDayMetricsToleratesTruncatedAndCorruptSegments(t *testing.T) {
	sourceDir := t.TempDir()
	base := testDayTimestamp()
	dateNumber := format.DateNumberFromTimestamp(base)
	appender := openDayMetricsAppender(t, sourceDir)
	appendMetricBlock(t, appender, "m.a", base)
	appendMetricBlock(t, appender, "m.b", base+1000)
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(sourceDir, "plant", fmt.Sprintf("%08d", dateNumber), "*.seg"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("source segments = %v, err = %v", matches, err)
	}
	fullBytes, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read source segment: %v", err)
	}

	dataDir := t.TempDir()
	dayDirectory := filepath.Join(dataDir, "plant", fmt.Sprintf("%08d", dateNumber))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	// A truncated segment (tail cut off) still yields every complete block header before the cut.
	if err := os.WriteFile(filepath.Join(dayDirectory, fmt.Sprintf("%08d-001.seg", dateNumber)), fullBytes[:len(fullBytes)-8], 0o644); err != nil {
		t.Fatalf("write truncated segment: %v", err)
	}
	// A corrupt segment contributes no names and must not fail the day rebuild.
	if err := os.WriteFile(filepath.Join(dayDirectory, fmt.Sprintf("%08d-002.seg", dateNumber)), []byte("not a segment"), 0o644); err != nil {
		t.Fatalf("write corrupt segment: %v", err)
	}
	snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: false,
	})
	if err != nil {
		t.Fatalf("load day metrics: %v", err)
	}
	if !snapshot.Rebuilt || snapshot.Persisted {
		t.Fatalf("rebuilt/persisted = %v/%v, want true/false", snapshot.Rebuilt, snapshot.Persisted)
	}
	if len(snapshot.Metrics) != 2 || snapshot.Metrics[0] != "m.a" || snapshot.Metrics[1] != "m.b" {
		t.Fatalf("metrics = %v, want [m.a m.b]", snapshot.Metrics)
	}
}

func TestLoadDayMetricsRebuildsAfterNewSegment(t *testing.T) {
	dataDir := t.TempDir()
	base := testDayTimestamp()
	dateNumber := format.DateNumberFromTimestamp(base)
	firstAppender := openDayMetricsAppender(t, dataDir)
	appendMetricBlock(t, firstAppender, "m.a", base)
	if err := firstAppender.Close(); err != nil {
		t.Fatalf("close first appender: %v", err)
	}
	first, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load first day metrics: %v", err)
	}
	if len(first.Metrics) != 1 || first.Metrics[0] != "m.a" {
		t.Fatalf("first metrics = %v, want [m.a]", first.Metrics)
	}

	secondAppender := openDayMetricsAppender(t, dataDir)
	appendMetricBlock(t, secondAppender, "m.b", base+1000)
	if err := secondAppender.Close(); err != nil {
		t.Fatalf("close second appender: %v", err)
	}
	second, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: "plant", DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load second day metrics: %v", err)
	}
	if !second.Rebuilt || !second.Persisted {
		t.Fatalf("second rebuilt/persisted = %v/%v, want true/true", second.Rebuilt, second.Persisted)
	}
	if second.Fingerprint == first.Fingerprint {
		t.Fatal("fingerprint did not change after adding a second segment")
	}
	if len(second.Metrics) != 2 || second.Metrics[0] != "m.a" || second.Metrics[1] != "m.b" {
		t.Fatalf("second metrics = %v, want [m.a m.b]", second.Metrics)
	}
}
