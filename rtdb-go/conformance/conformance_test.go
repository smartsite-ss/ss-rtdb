// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Go half of the cross-runtime conformance suite (repo-root conformance/format/cases.json): the
// catalog drives which fixtures are verified and how (kind dispatch). A missing catalog or fixture
// fails the suite on purpose - the fixtures are checked in under spec/.

package conformance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/wal"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/auth"
)

// repoRoot is the repository root (this package lives in <root>/rtdb-go/conformance).
var repoRoot = filepath.Join("..", "..")

// catalogFile is the case catalog shared by both runtimes.
const catalogFile = "conformance/format/cases.json"

type conformanceCase struct {
	ID       string   `json:"id"`
	Area     string   `json:"area"`
	Kind     string   `json:"kind"`
	Fixture  string   `json:"fixture"`
	Runtimes []string `json:"runtimes"`
}

type caseCatalog struct {
	Version string            `json:"version"`
	Cases   []conformanceCase `json:"cases"`
}

// TestConformanceCatalog executes every case of the catalog for the go runtime.
func TestConformanceCatalog(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, catalogFile))
	if err != nil {
		t.Fatalf("read conformance catalog: %v", err)
	}
	var catalog caseCatalog
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatalf("parse conformance catalog: %v", err)
	}
	if len(catalog.Cases) == 0 {
		t.Fatal("conformance catalog has no cases")
	}
	for _, entry := range catalog.Cases {
		entry := entry
		if !servesRuntime(entry.Runtimes, "go") {
			continue
		}
		t.Run(entry.ID, func(t *testing.T) {
			fixturePath := filepath.Join(repoRoot, entry.Fixture)
			if _, err := os.Stat(fixturePath); err != nil {
				t.Fatalf("fixture %s is missing: %v", entry.Fixture, err)
			}
			switch entry.Kind {
			case "segment-decode":
				runSegmentDecodeCase(t, fixturePath)
			case "wal-decode":
				runWalDecodeCase(t, fixturePath)
			case "users-json":
				runUsersJSONCase(t, fixturePath)
			case "tokens-json":
				runTokensJSONCase(t, fixturePath)
			case "lock-json":
				runLockJSONCase(t, fixturePath)
			case "day-metrics-decode":
				runDayMetricsDecodeCase(t, fixturePath)
			case "database-metrics-decode":
				runDatabaseMetricsDecodeCase(t, fixturePath)
			default:
				t.Fatalf("unsupported conformance kind: %s", entry.Kind)
			}
		})
	}
}

func servesRuntime(runtimes []string, runtime string) bool {
	for _, candidate := range runtimes {
		if candidate == runtime {
			return true
		}
	}
	return false
}

/* ---------- segment-decode ---------- */

type segmentFixture struct {
	FileName string `json:"fileName"`
	Database string `json:"database"`
	Date     uint32 `json:"date"`
	FileHex  string `json:"fileHex"`
	IndexHex string `json:"indexHex"`
	Expected []struct {
		MetricName string `json:"metricName"`
		ValueType  uint8  `json:"valueType"`
		Points     []struct {
			Timestamp int64           `json:"t"`
			Value     json.RawMessage `json:"v"`
			Quality   *uint8          `json:"q"`
		} `json:"points"`
	} `json:"expectedPoints"`
}

// runSegmentDecodeCase decodes a node-written segment through the engine and compares every point.
func runSegmentDecodeCase(t *testing.T, fixturePath string) {
	t.Helper()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture segmentFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}

	dataDir := t.TempDir()
	dayDirectory := filepath.Join(dataDir, fixture.Database, fmt.Sprintf("%08d", fixture.Date))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	segmentBytes, err := hex.DecodeString(fixture.FileHex)
	if err != nil {
		t.Fatalf("decode fileHex: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dayDirectory, fixture.FileName), segmentBytes, 0o644); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	// Format v1 segments carry the `.idx` mirror; format v2 seals without it (indexHex is empty).
	if len(fixture.IndexHex) > 0 {
		indexBytes, err := hex.DecodeString(fixture.IndexHex)
		if err != nil {
			t.Fatalf("decode indexHex: %v", err)
		}
		indexName := strings.TrimSuffix(fixture.FileName, ".seg") + ".idx"
		if err := os.WriteFile(filepath.Join(dayDirectory, indexName), indexBytes, 0o644); err != nil {
			t.Fatalf("write index: %v", err)
		}
	}

	type expectedPoint struct {
		timestamp int64
		value     types.Value
		quality   uint8
	}
	expected := make(map[string][]expectedPoint)
	for _, metric := range fixture.Expected {
		for _, point := range metric.Points {
			quality := uint8(0)
			if point.Quality != nil {
				quality = *point.Quality
			}
			expected[metric.MetricName] = append(expected[metric.MetricName], expectedPoint{
				timestamp: point.Timestamp,
				value:     conformanceFixtureValue(t, metric.ValueType, point.Value),
				quality:   quality,
			})
		}
	}
	for metric := range expected {
		points := expected[metric]
		sort.SliceStable(points, func(left, right int) bool {
			return points[left].timestamp < points[right].timestamp
		})
	}

	engine, err := rtdbcore.Open(context.Background(), rtdbcore.DefaultOptions(dataDir))
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	defer func() { _ = engine.Close(context.Background()) }()

	for metric, want := range expected {
		series, err := engine.QueryRange(context.Background(), fixture.Database, metric, types.RangeOptions{
			Start: 1796428799999,
			End:   1796436000000,
		})
		if err != nil {
			t.Fatalf("query %s: %v", metric, err)
		}
		if len(series.Points) != len(want) {
			t.Fatalf("metric %s returned %d points, want %d", metric, len(series.Points), len(want))
		}
		for index := range want {
			got := series.Points[index]
			if got.Timestamp != want[index].timestamp {
				t.Fatalf("metric %s point %d timestamp = %d, want %d", metric, index, got.Timestamp, want[index].timestamp)
			}
			if got.Quality != want[index].quality {
				t.Fatalf("metric %s point %d quality = 0x%02x, want 0x%02x", metric, index, got.Quality, want[index].quality)
			}
			if got.Value.String() != want[index].value.String() {
				t.Fatalf("metric %s point %d value = %s, want %s", metric, index, got.Value.String(), want[index].value.String())
			}
		}
	}
}

// conformanceFixtureValue converts one JSON fixture value into the typed union.
func conformanceFixtureValue(t *testing.T, valueType uint8, raw json.RawMessage) types.Value {
	t.Helper()
	switch valueType {
	case 1:
		var value float64
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("parse f64 fixture value: %v", err)
		}
		return types.Float64(value)
	case 2:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatalf("parse i64 fixture value: %v", err)
		}
		var value int64
		if _, err := fmt.Sscanf(text, "%d", &value); err != nil {
			t.Fatalf("parse i64 decimal text %q: %v", text, err)
		}
		return types.Int64(value)
	case 3:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("parse bool fixture value: %v", err)
		}
		return types.Bool(value)
	case 4:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("parse string fixture value: %v", err)
		}
		return types.Text(value)
	default:
		t.Fatalf("unsupported fixture valueType %d", valueType)
		return types.Text("")
	}
}

/* ---------- wal-decode ---------- */

type walFixture struct {
	FileName           string `json:"fileName"`
	Date               uint32 `json:"date"`
	FileHex            string `json:"fileHex"`
	LineCount          int    `json:"lineCount"`
	DiscardedTailBytes int64  `json:"discardedTailBytes"`
	ExpectedEntries    []struct {
		MetricName string          `json:"m"`
		Timestamp  int64           `json:"t"`
		Value      json.RawMessage `json:"v"`
		Vt         *uint8          `json:"vt"`
		Quality    *uint8          `json:"q"`
	} `json:"expectedEntries"`
}

// runWalDecodeCase parses the fixture WAL bytes with the wal reader and compares every entry.
func runWalDecodeCase(t *testing.T, fixturePath string) {
	t.Helper()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture walFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	walBytes, err := hex.DecodeString(fixture.FileHex)
	if err != nil {
		t.Fatalf("decode fileHex: %v", err)
	}
	walPath := filepath.Join(t.TempDir(), fixture.FileName)
	if err := os.WriteFile(walPath, walBytes, 0o644); err != nil {
		t.Fatalf("write wal: %v", err)
	}
	report, err := wal.ReadFile(walPath, fixture.Date)
	if err != nil {
		t.Fatalf("read wal: %v", err)
	}
	if len(report.Entries) != fixture.LineCount {
		t.Fatalf("wal entries = %d, want %d", len(report.Entries), fixture.LineCount)
	}
	if report.DiscardedTailBytes != fixture.DiscardedTailBytes {
		t.Fatalf("discardedTailBytes = %d, want %d", report.DiscardedTailBytes, fixture.DiscardedTailBytes)
	}
	for index, want := range fixture.ExpectedEntries {
		got := report.Entries[index]
		if got.MetricName != want.MetricName {
			t.Fatalf("entry %d metric = %s, want %s", index, got.MetricName, want.MetricName)
		}
		if got.Timestamp != want.Timestamp {
			t.Fatalf("entry %d timestamp = %d, want %d", index, got.Timestamp, want.Timestamp)
		}
		quality := uint8(0)
		if want.Quality != nil {
			quality = *want.Quality
		}
		if got.Quality != quality {
			t.Fatalf("entry %d quality = 0x%02x, want 0x%02x", index, got.Quality, quality)
		}
		if !walValueEqual(t, want.Value, want.Vt, got.Value) {
			t.Fatalf("entry %d value = %v (%T), want %s", index, got.Value, got.Value, want.Value)
		}
	}
}

// walValueEqual compares one expected JSON value against the decoded WAL value.
func walValueEqual(t *testing.T, raw json.RawMessage, vt *uint8, decoded any) bool {
	t.Helper()
	if vt != nil && *vt == 2 {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatalf("parse i64 fixture value: %v", err)
		}
		number, ok := decoded.(int64)
		return ok && fmt.Sprintf("%d", number) == text
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("parse fixture value: %v", err)
	}
	switch want := value.(type) {
	case float64:
		number, ok := decoded.(float64)
		return ok && number == want
	case bool:
		result, ok := decoded.(bool)
		return ok && result == want
	case string:
		result, ok := decoded.(string)
		return ok && result == want
	default:
		return false
	}
}

/* ---------- users-json / tokens-json / lock-json ---------- */

type usersFixture struct {
	FileName string `json:"fileName"`
	Document struct {
		Users []struct {
			Username     string `json:"username"`
			Role         string `json:"role"`
			PasswordHash string `json:"passwordHash"`
			Enabled      bool   `json:"enabled"`
		} `json:"users"`
	} `json:"document"`
	Password string `json:"password"`
}

// runUsersJSONCase verifies every fixture user hash with the scrypt verifier.
func runUsersJSONCase(t *testing.T, fixturePath string) {
	t.Helper()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture usersFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if fixture.FileName != "rtdb-users.json" {
		t.Fatalf("fixture file name = %s, want rtdb-users.json", fixture.FileName)
	}
	if len(fixture.Document.Users) == 0 {
		t.Fatal("fixture document carries no users")
	}
	for _, user := range fixture.Document.Users {
		if !auth.VerifyPasswordHash(fixture.Password, user.PasswordHash) {
			t.Fatalf("user %s password hash does not verify %q", user.Username, fixture.Password)
		}
		if !strings.HasPrefix(user.PasswordHash, "scrypt$") {
			t.Fatalf("user %s hash is not scrypt-encoded: %s", user.Username, user.PasswordHash)
		}
	}
}

type tokensFixture struct {
	FileName       string `json:"fileName"`
	PlaintextToken string `json:"plaintextToken"`
	Document       struct {
		Tokens []struct {
			TokenID   string `json:"tokenId"`
			User      string `json:"user"`
			Role      string `json:"role"`
			TokenHash string `json:"tokenHash"`
		} `json:"tokens"`
	} `json:"document"`
}

// runTokensJSONCase asserts tokenHash == lowercase sha256 of the plaintext token.
func runTokensJSONCase(t *testing.T, fixturePath string) {
	t.Helper()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture tokensFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if fixture.FileName != "rtdb-tokens.json" {
		t.Fatalf("fixture file name = %s, want rtdb-tokens.json", fixture.FileName)
	}
	if len(fixture.Document.Tokens) == 0 {
		t.Fatal("fixture document carries no tokens")
	}
	digest := sha256.Sum256([]byte(fixture.PlaintextToken))
	want := hex.EncodeToString(digest[:])
	for _, token := range fixture.Document.Tokens {
		if token.TokenHash != want {
			t.Fatalf("token %s hash = %s, want sha256 %s", token.TokenID, token.TokenHash, want)
		}
	}
}

type lockFixture struct {
	FileName string `json:"fileName"`
	Document struct {
		ProcessID  int64 `json:"processId"`
		AcquiredAt int64 `json:"acquiredAt"`
	} `json:"document"`
}

// runLockJSONCase asserts the lock document shape (a live owner means E_DB_LOCKED).
func runLockJSONCase(t *testing.T, fixturePath string) {
	t.Helper()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture lockFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	if fixture.FileName != "lock" {
		t.Fatalf("fixture file name = %s, want lock", fixture.FileName)
	}
	if fixture.Document.ProcessID <= 0 || fixture.Document.AcquiredAt <= 0 {
		t.Fatalf("lock document shape: %+v", fixture.Document)
	}
	// Error-code contract: the lock conflict code is stable across runtimes.
	if rtdberrors.CodeDatabaseLocked != "E_DB_LOCKED" {
		t.Fatalf("lock conflict code = %s, want E_DB_LOCKED", rtdberrors.CodeDatabaseLocked)
	}
}

/* ---------- day-metrics-decode ---------- */

type dayMetricsFixture struct {
	FileName            string   `json:"fileName"`
	Database            string   `json:"database"`
	Date                uint32   `json:"date"`
	ExpectedMetrics     []string `json:"expectedMetrics"`
	ExpectedFingerprint string   `json:"expectedFingerprint"`
	FileJson            string   `json:"fileJson"`
	FileHex             string   `json:"fileHex"`
	Segments            []struct {
		FileName string `json:"fileName"`
		MTimeMs  int64  `json:"mtimeMs"`
		FileHex  string `json:"fileHex"`
		IndexHex string `json:"indexHex"`
	} `json:"segments"`
}

// runDayMetricsDecodeCase consumes the Node-written day metric sidecar as-is, re-encodes it, then
// removes it and rebuilds from the fixture segments; both paths must reproduce the fixture bytes.
func runDayMetricsDecodeCase(t *testing.T, fixturePath string) {
	t.Helper()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture dayMetricsFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	dataDir := t.TempDir()
	dayDirectory := filepath.Join(dataDir, fixture.Database, fmt.Sprintf("%08d", fixture.Date))
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	for _, segment := range fixture.Segments {
		segmentBytes, err := hex.DecodeString(segment.FileHex)
		if err != nil {
			t.Fatalf("decode %s fileHex: %v", segment.FileName, err)
		}
		indexBytes, err := hex.DecodeString(segment.IndexHex)
		if err != nil {
			t.Fatalf("decode %s indexHex: %v", segment.FileName, err)
		}
		segmentPath := filepath.Join(dayDirectory, segment.FileName)
		if err := os.WriteFile(segmentPath, segmentBytes, 0o644); err != nil {
			t.Fatalf("write %s: %v", segment.FileName, err)
		}
		indexPath := filepath.Join(dayDirectory, strings.TrimSuffix(segment.FileName, ".seg")+".idx")
		if err := os.WriteFile(indexPath, indexBytes, 0o644); err != nil {
			t.Fatalf("write %s index: %v", segment.FileName, err)
		}
		when := time.UnixMilli(segment.MTimeMs)
		if err := os.Chtimes(segmentPath, when, when); err != nil {
			t.Fatalf("set mtime of %s: %v", segment.FileName, err)
		}
	}
	sidecarPath := filepath.Join(dayDirectory, fixture.FileName)
	sidecarBytes, err := hex.DecodeString(fixture.FileHex)
	if err != nil {
		t.Fatalf("decode sidecar fileHex: %v", err)
	}
	if err := os.WriteFile(sidecarPath, sidecarBytes, 0o644); err != nil {
		t.Fatalf("write sidecar: %v", err)
	}

	options := store.DayMetricsLoadOptions{
		DataDir:    dataDir,
		Database:   fixture.Database,
		DateNumber: fixture.Date,
		Persist:    false,
	}
	reused, err := store.LoadDayMetrics(options)
	if err != nil {
		t.Fatalf("load valid sidecar: %v", err)
	}
	if reused.Rebuilt || reused.Persisted {
		t.Fatalf("reused rebuilt/persisted = %v/%v, want false/false", reused.Rebuilt, reused.Persisted)
	}
	if reused.Fingerprint != fixture.ExpectedFingerprint {
		t.Fatalf("reused fingerprint = %s, want %s", reused.Fingerprint, fixture.ExpectedFingerprint)
	}
	assertStringSlicesEqual(t, "reused metrics", reused.Metrics, fixture.ExpectedMetrics)
	encoded := string(store.EncodeDayMetricsFile(store.DayMetricsFileRecord{
		Version:     store.DayMetricsVersion,
		Day:         fixture.Date,
		Fingerprint: reused.Fingerprint,
		Metrics:     reused.Metrics,
	}))
	if encoded != fixture.FileJson {
		t.Fatalf("canonical encoding of the fixture sidecar = %s, want %s", encoded, fixture.FileJson)
	}

	if err := os.Remove(sidecarPath); err != nil {
		t.Fatalf("remove sidecar: %v", err)
	}
	options.Persist = true
	rebuilt, err := store.LoadDayMetrics(options)
	if err != nil {
		t.Fatalf("rebuild sidecar: %v", err)
	}
	if !rebuilt.Rebuilt || !rebuilt.Persisted {
		t.Fatalf("rebuilt rebuilt/persisted = %v/%v, want true/true", rebuilt.Rebuilt, rebuilt.Persisted)
	}
	if rebuilt.Fingerprint != fixture.ExpectedFingerprint {
		t.Fatalf("rebuilt fingerprint = %s, want %s", rebuilt.Fingerprint, fixture.ExpectedFingerprint)
	}
	assertStringSlicesEqual(t, "rebuilt metrics", rebuilt.Metrics, fixture.ExpectedMetrics)
	written, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatalf("read rebuilt sidecar: %v", err)
	}
	if string(written) != fixture.FileJson {
		t.Fatalf("rebuilt sidecar bytes = %s, want %s", written, fixture.FileJson)
	}
}

/* ---------- database-metrics-decode ---------- */

type databaseMetricsFixture struct {
	FileName string `json:"fileName"`
	Database string `json:"database"`
	Days     []struct {
		DateNumber      uint32   `json:"dateNumber"`
		SidecarFileName string   `json:"sidecarFileName"`
		SidecarJSON     string   `json:"sidecarJson"`
		SidecarHex      string   `json:"sidecarHex"`
		Fingerprint     string   `json:"fingerprint"`
		Metrics         []string `json:"metrics"`
		Segments        []struct {
			FileName  string `json:"fileName"`
			FileBytes int64  `json:"fileBytes"`
			MTimeMs   int64  `json:"mtimeMs"`
			FileHex   string `json:"fileHex"`
			IndexHex  string `json:"indexHex"`
		} `json:"segments"`
	} `json:"days"`
	ExpectedDays []struct {
		Day         uint32 `json:"day"`
		Fingerprint string `json:"fingerprint"`
	} `json:"expectedDays"`
	ExpectedMetrics     []string `json:"expectedMetrics"`
	ExpectedFingerprint string   `json:"expectedFingerprint"`
	FileBytes           int      `json:"fileBytes"`
	FileJSON            string   `json:"fileJson"`
	FileHex             string   `json:"fileHex"`
}

// runDatabaseMetricsDecodeCase consumes the Node-written database-level document as-is, re-encodes
// it, then rebuilds it first from the day sidecars and then from the segments alone.
func runDatabaseMetricsDecodeCase(t *testing.T, fixturePath string) {
	t.Helper()
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture databaseMetricsFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	metricsBytes, err := hex.DecodeString(fixture.FileHex)
	if err != nil {
		t.Fatalf("decode fileHex: %v", err)
	}
	if len(metricsBytes) != fixture.FileBytes {
		t.Fatalf("fileHex has %d bytes, want %d", len(metricsBytes), fixture.FileBytes)
	}
	if string(metricsBytes) != fixture.FileJSON {
		t.Fatal("fileHex does not decode to fileJson")
	}
	if fixture.FileName != format.DatabaseMetricsFileName {
		t.Fatalf("fixture fileName = %s, want %s", fixture.FileName, format.DatabaseMetricsFileName)
	}

	dataDir := t.TempDir()
	dayDirectoryOf := func(day uint32) string {
		return filepath.Join(dataDir, fixture.Database, fmt.Sprintf("%08d", day))
	}
	for _, day := range fixture.Days {
		dayDirectory := dayDirectoryOf(day.DateNumber)
		if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
			t.Fatalf("create day directory %d: %v", day.DateNumber, err)
		}
		for _, segment := range day.Segments {
			segmentBytes, err := hex.DecodeString(segment.FileHex)
			if err != nil {
				t.Fatalf("decode %s fileHex: %v", segment.FileName, err)
			}
			if int64(len(segmentBytes)) != segment.FileBytes {
				t.Fatalf("%s has %d bytes, want %d", segment.FileName, len(segmentBytes), segment.FileBytes)
			}
			indexBytes, err := hex.DecodeString(segment.IndexHex)
			if err != nil {
				t.Fatalf("decode %s indexHex: %v", segment.FileName, err)
			}
			segmentPath := filepath.Join(dayDirectory, segment.FileName)
			if err := os.WriteFile(segmentPath, segmentBytes, 0o644); err != nil {
				t.Fatalf("write %s: %v", segment.FileName, err)
			}
			indexPath := filepath.Join(dayDirectory, strings.TrimSuffix(segment.FileName, ".seg")+".idx")
			if err := os.WriteFile(indexPath, indexBytes, 0o644); err != nil {
				t.Fatalf("write %s index: %v", segment.FileName, err)
			}
			when := time.UnixMilli(segment.MTimeMs)
			if err := os.Chtimes(segmentPath, when, when); err != nil {
				t.Fatalf("set mtime of %s: %v", segment.FileName, err)
			}
		}
		sidecarBytes, err := hex.DecodeString(day.SidecarHex)
		if err != nil {
			t.Fatalf("decode sidecar %d: %v", day.DateNumber, err)
		}
		if string(sidecarBytes) != day.SidecarJSON {
			t.Fatalf("sidecar %d hex does not decode to sidecarJson", day.DateNumber)
		}
		if err := os.WriteFile(filepath.Join(dayDirectory, day.SidecarFileName), sidecarBytes, 0o644); err != nil {
			t.Fatalf("write sidecar %d: %v", day.DateNumber, err)
		}
	}

	databaseDirectory := filepath.Join(dataDir, fixture.Database)
	metricsPath := filepath.Join(databaseDirectory, format.DatabaseMetricsFileName)
	if err := os.WriteFile(metricsPath, metricsBytes, 0o644); err != nil {
		t.Fatalf("write metrics.json: %v", err)
	}

	record, ok := store.ReadValidDatabaseMetricsFile(databaseDirectory, fixture.Database)
	if !ok {
		t.Fatal("Go rejected the Node-written metrics.json")
	}
	if len(record.Days) != len(fixture.ExpectedDays) {
		t.Fatalf("record days = %v, want %v", record.Days, fixture.ExpectedDays)
	}
	for index, want := range fixture.ExpectedDays {
		if record.Days[index].Day != want.Day || record.Days[index].Fingerprint != want.Fingerprint {
			t.Fatalf("record days[%d] = %+v, want %+v", index, record.Days[index], want)
		}
	}
	assertStringSlicesEqual(t, "record metrics", record.Metrics, fixture.ExpectedMetrics)
	if record.Fingerprint != fixture.ExpectedFingerprint {
		t.Fatalf("record fingerprint = %s, want %s", record.Fingerprint, fixture.ExpectedFingerprint)
	}
	if store.ComputeDatabaseMetricsFingerprint(record.Days, record.MetricInfo) != record.Fingerprint {
		t.Fatal("recomputed database fingerprint differs from the document")
	}
	if string(store.EncodeDatabaseMetricsFile(record)) != fixture.FileJSON {
		t.Fatal("canonical encoding of the fixture metrics.json differs")
	}

	// Deleting only metrics.json must rebuild identical bytes from the Go-written day sidecars.
	if err := os.Remove(metricsPath); err != nil {
		t.Fatalf("remove metrics.json: %v", err)
	}
	fromSidecars, err := store.RefreshDatabaseMetrics(store.DatabaseMetricsRefreshOptions{
		DataDir: dataDir, Database: fixture.Database, Persist: true,
	})
	if err != nil {
		t.Fatalf("refresh from sidecars: %v", err)
	}
	if len(fromSidecars.RebuiltDays) != 0 {
		t.Fatalf("valid sidecars were rebuilt: %v", fromSidecars.RebuiltDays)
	}
	rebuilt, err := os.ReadFile(metricsPath)
	if err != nil {
		t.Fatalf("read rebuilt metrics.json: %v", err)
	}
	if string(rebuilt) != fixture.FileJSON {
		t.Fatal("rebuilding from day sidecars produced different bytes")
	}

	// Deleting the sidecars too must reconstruct both files from the segments alone.
	for _, day := range fixture.Days {
		if err := os.Remove(filepath.Join(dayDirectoryOf(day.DateNumber), day.SidecarFileName)); err != nil {
			t.Fatalf("remove sidecar %d: %v", day.DateNumber, err)
		}
	}
	if err := os.Remove(metricsPath); err != nil {
		t.Fatalf("remove metrics.json again: %v", err)
	}
	fromSegments, err := store.RefreshDatabaseMetrics(store.DatabaseMetricsRefreshOptions{
		DataDir: dataDir, Database: fixture.Database, Persist: true,
	})
	if err != nil {
		t.Fatalf("refresh from segments: %v", err)
	}
	expectedDays := make([]uint32, 0, len(fixture.Days))
	for _, day := range fixture.Days {
		expectedDays = append(expectedDays, day.DateNumber)
	}
	sort.Slice(expectedDays, func(left, right int) bool { return expectedDays[left] < expectedDays[right] })
	if len(fromSegments.RebuiltDays) != len(expectedDays) {
		t.Fatalf("rebuilt days = %v, want %v", fromSegments.RebuiltDays, expectedDays)
	}
	for index := range expectedDays {
		if fromSegments.RebuiltDays[index] != expectedDays[index] {
			t.Fatalf("rebuilt days = %v, want %v", fromSegments.RebuiltDays, expectedDays)
		}
	}
	rebuilt, err = os.ReadFile(metricsPath)
	if err != nil {
		t.Fatalf("read rebuilt metrics.json: %v", err)
	}
	if string(rebuilt) != fixture.FileJSON {
		t.Fatal("rebuilding from segments produced different bytes")
	}
	for _, day := range fixture.Days {
		actual, err := os.ReadFile(filepath.Join(dayDirectoryOf(day.DateNumber), day.SidecarFileName))
		if err != nil {
			t.Fatalf("read rebuilt sidecar %d: %v", day.DateNumber, err)
		}
		if string(actual) != day.SidecarJSON {
			t.Fatalf("rebuilt sidecar of day %d differs", day.DateNumber)
		}
	}
}

func assertStringSlicesEqual(t *testing.T, label string, actual []string, expected []string) {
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
