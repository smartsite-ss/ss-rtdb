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

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore"
	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/wal"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/auth"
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
	indexBytes, err := hex.DecodeString(fixture.IndexHex)
	if err != nil {
		t.Fatalf("decode indexHex: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dayDirectory, fixture.FileName), segmentBytes, 0o644); err != nil {
		t.Fatalf("write segment: %v", err)
	}
	indexName := strings.TrimSuffix(fixture.FileName, ".seg") + ".idx"
	if err := os.WriteFile(filepath.Join(dayDirectory, indexName), indexBytes, 0o644); err != nil {
		t.Fatalf("write index: %v", err)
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
