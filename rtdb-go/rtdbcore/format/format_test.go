// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package format

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/codec"
)

const fixtureDirectory = "../../../spec/fixtures"

func loadFixture(t *testing.T, relativePath string, target any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtureDirectory, relativePath))
	if err != nil {
		t.Fatalf("read fixture %s: %v", relativePath, err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("parse fixture %s: %v", relativePath, err)
	}
}

func decodeHex(t *testing.T, value string) []byte {
	t.Helper()
	payload, err := hex.DecodeString(value)
	if err != nil {
		t.Fatalf("decode hex payload: %v", err)
	}
	return payload
}

type segmentFixture struct {
	FormatVersion int    `json:"formatVersion"`
	FileHex       string `json:"fileHex"`
	IndexHex      string `json:"indexHex"`
	Date          uint32 `json:"date"`
	Header        struct {
		Magic     string `json:"magic"`
		Version   uint16 `json:"version"`
		Flags     uint16 `json:"flags"`
		Date      uint32 `json:"date"`
		CreatedAt int64  `json:"createdAt"`
	} `json:"header"`
	Blocks []struct {
		Offset         int64  `json:"offset"`
		Length         int64  `json:"length"`
		MetricName     string `json:"metricName"`
		ValueType      uint8  `json:"valueType"`
		ValueCodecID   uint8  `json:"valueCodecId"`
		PointCount     int    `json:"pointCount"`
		TimestampMin   int64  `json:"timestampMin"`
		TimestampMax   int64  `json:"timestampMax"`
		Quality        []byte `json:"quality"`
		ReceivedWindow *struct {
			Min int64 `json:"min"`
			Max int64 `json:"max"`
		} `json:"receivedWindow"`
	} `json:"blocks"`
	ExpectedPoints []struct {
		MetricName string `json:"metricName"`
		ValueType  uint8  `json:"valueType"`
		Points     []struct {
			Timestamp int64           `json:"t"`
			Value     json.RawMessage `json:"v"`
			Quality   *uint8          `json:"q"`
		} `json:"points"`
	} `json:"expectedPoints"`
}

type samplePoint struct {
	Timestamp int64
	Value     any
	Quality   uint8
}

func TestSegmentFixture(t *testing.T) {
	var fixture segmentFixture
	loadFixture(t, "segment/basic.json", &fixture)

	fileBytes := decodeHex(t, fixture.FileHex)
	indexBytes := decodeHex(t, fixture.IndexHex)

	if fixture.Header.Magic != SegmentMagic {
		t.Fatalf("fixture magic = %q, want %q", fixture.Header.Magic, SegmentMagic)
	}
	header, err := ParseHeader(fileBytes)
	if err != nil {
		t.Fatalf("parse header: %v", err)
	}
	if header.Version != fixture.Header.Version || header.Flags != fixture.Header.Flags ||
		header.Date != fixture.Date || header.CreatedAt != fixture.Header.CreatedAt {
		t.Fatalf("header = %+v, want version=%d flags=%d date=%d createdAt=%d", header, fixture.Header.Version, fixture.Header.Flags, fixture.Date, fixture.Header.CreatedAt)
	}

	segment, err := ParseSegment(fileBytes, indexBytes)
	if err != nil {
		t.Fatalf("parse segment: %v", err)
	}
	if len(segment.Blocks) != len(fixture.Blocks) {
		t.Fatalf("segment has %d blocks, want %d", len(segment.Blocks), len(fixture.Blocks))
	}
	for index, want := range fixture.Blocks {
		block := segment.Blocks[index]
		if block.Offset != want.Offset || block.TotalLength != want.Length ||
			block.MetricName != want.MetricName || uint8(block.ValueType) != want.ValueType ||
			block.ValueCodecID != want.ValueCodecID || int(block.PointCount) != want.PointCount ||
			block.TimestampMin != want.TimestampMin || block.TimestampMax != want.TimestampMax {
			t.Fatalf("block[%d] = %+v, want %+v", index, block, want)
		}
		if want.Quality == nil {
			if block.Flags&BlockFlagQualityPresent != 0 {
				t.Fatalf("block[%d] unexpectedly carries a quality array", index)
			}
		} else if block.Flags&BlockFlagQualityPresent == 0 {
			t.Fatalf("block[%d] is missing the quality flag", index)
		}
		if want.ReceivedWindow == nil {
			if block.ReceivedMin != nil {
				t.Fatalf("block[%d] unexpectedly carries a receive window", index)
			}
			continue
		}
		if block.ReceivedMin == nil || block.ReceivedMax == nil ||
			*block.ReceivedMin != want.ReceivedWindow.Min || *block.ReceivedMax != want.ReceivedWindow.Max {
			t.Fatalf("block[%d] receive window = %v..%v, want %v..%v", index, block.ReceivedMin, block.ReceivedMax, want.ReceivedWindow.Min, want.ReceivedWindow.Max)
		}
	}

	if got := hex.EncodeToString(fileBytes[segment.Footer.IndexOffset:]); got != fixture.IndexHex {
		t.Fatalf("intra-segment index region differs from the .idx mirror")
	}
	if len(segment.Entries) != len(fixture.Blocks) {
		t.Fatalf("index has %d entries, want %d", len(segment.Entries), len(fixture.Blocks))
	}
	for index, want := range fixture.Blocks {
		entry := segment.Entries[index]
		if entry.MetricName != want.MetricName || int64(entry.Offset) != want.Offset ||
			int64(entry.Length) != want.Length || int(entry.PointCount) != want.PointCount ||
			entry.TimestampMin != want.TimestampMin || entry.TimestampMax != want.TimestampMax {
			t.Fatalf("index entry[%d] = %+v, want %+v", index, entry, want)
		}
	}

	actual := map[string][]samplePoint{}
	for _, block := range segment.Blocks {
		timestamps, values, quality, err := DecodeBlock(fileBytes, &block)
		if err != nil {
			t.Fatalf("decode block %q: %v", block.MetricName, err)
		}
		for index := range timestamps {
			point := samplePoint{Timestamp: timestamps[index], Value: valueAt(values, index)}
			if quality != nil {
				point.Quality = quality[index]
			}
			actual[block.MetricName] = append(actual[block.MetricName], point)
		}
	}

	expected := map[string][]samplePoint{}
	for _, metric := range fixture.ExpectedPoints {
		for _, point := range metric.Points {
			quality := uint8(0)
			if point.Quality != nil {
				quality = *point.Quality
			}
			value, err := expectedValue(codec.ValueType(metric.ValueType), point.Value)
			if err != nil {
				t.Fatalf("expected value for %s: %v", metric.MetricName, err)
			}
			expected[metric.MetricName] = append(expected[metric.MetricName], samplePoint{
				Timestamp: point.Timestamp,
				Value:     value,
				Quality:   quality,
			})
		}
	}

	for metricName, wantPoints := range expected {
		sort.Slice(wantPoints, func(left, right int) bool { return wantPoints[left].Timestamp < wantPoints[right].Timestamp })
		gotPoints := actual[metricName]
		sort.Slice(gotPoints, func(left, right int) bool { return gotPoints[left].Timestamp < gotPoints[right].Timestamp })
		if !reflect.DeepEqual(gotPoints, wantPoints) {
			t.Fatalf("points of %s = %v, want %v", metricName, gotPoints, wantPoints)
		}
	}
	if len(actual) != len(expected) {
		t.Fatalf("decoded %d metrics, want %d", len(actual), len(expected))
	}
}

func valueAt(values codec.Values, index int) any {
	switch values.Type {
	case codec.TypeFloat64:
		return values.F64[index]
	case codec.TypeInt64:
		return values.I64[index]
	case codec.TypeBool:
		return values.Bool[index]
	case codec.TypeString:
		return values.Str[index]
	default:
		return nil
	}
}

func expectedValue(valueType codec.ValueType, raw json.RawMessage) (any, error) {
	switch valueType {
	case codec.TypeFloat64:
		var number float64
		if err := json.Unmarshal(raw, &number); err != nil {
			return nil, err
		}
		return number, nil
	case codec.TypeInt64:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		return strconv.ParseInt(text, 10, 64)
	case codec.TypeBool:
		var flag bool
		if err := json.Unmarshal(raw, &flag); err != nil {
			return nil, err
		}
		return flag, nil
	case codec.TypeString:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		return text, nil
	default:
		return nil, fmt.Errorf("unknown value type %d", valueType)
	}
}

type walFixture struct {
	FileHex            string `json:"fileHex"`
	DiscardedTailBytes int    `json:"discardedTailBytes"`
	ExpectedEntries    []struct {
		MetricName string          `json:"m"`
		Timestamp  int64           `json:"t"`
		Value      json.RawMessage `json:"v"`
		ValueType  *int            `json:"vt"`
		Quality    *uint8          `json:"q"`
	} `json:"expectedEntries"`
}

func TestWalFixture(t *testing.T) {
	var fixture walFixture
	loadFixture(t, "wal/basic.json", &fixture)

	report, err := ParseWAL(decodeHex(t, fixture.FileHex))
	if err != nil {
		t.Fatalf("parse WAL: %v", err)
	}
	if report.DiscardedTailBytes != fixture.DiscardedTailBytes {
		t.Fatalf("discarded tail = %d, want %d", report.DiscardedTailBytes, fixture.DiscardedTailBytes)
	}
	if len(report.Entries) != len(fixture.ExpectedEntries) {
		t.Fatalf("parsed %d WAL entries, want %d", len(report.Entries), len(fixture.ExpectedEntries))
	}

	for index, want := range fixture.ExpectedEntries {
		entry := report.Entries[index]
		if entry.MetricName != want.MetricName || entry.Timestamp != want.Timestamp {
			t.Fatalf("entry[%d] = %+v, want %+v", index, entry, want)
		}
		quality := uint8(0)
		if want.Quality != nil {
			quality = *want.Quality
		}
		if entry.Quality != quality {
			t.Fatalf("entry[%d] quality = %d, want %d", index, entry.Quality, quality)
		}
		value, err := walExpectedValue(want.Value, want.ValueType)
		if err != nil {
			t.Fatalf("entry[%d] expected value: %v", index, err)
		}
		if !reflect.DeepEqual(entry.Value, value) {
			t.Fatalf("entry[%d] value = %v (%T), want %v (%T)", index, entry.Value, entry.Value, value, value)
		}
	}
}

func walExpectedValue(raw json.RawMessage, valueType *int) (any, error) {
	if valueType != nil {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		return strconv.ParseInt(text, 10, 64)
	}
	switch first := firstNonSpace(raw); first {
	case '"':
		var text string
		return text, json.Unmarshal(raw, &text)
	case 't', 'f':
		var flag bool
		return flag, json.Unmarshal(raw, &flag)
	default:
		var number float64
		return number, json.Unmarshal(raw, &number)
	}
}

func TestAuthFileFixtures(t *testing.T) {
	var users struct {
		Password string `json:"password"`
		Document struct {
			Users []struct {
				Username     string `json:"username"`
				Role         string `json:"role"`
				PasswordHash string `json:"passwordHash"`
			} `json:"users"`
		} `json:"document"`
	}
	loadFixture(t, "files/users.json", &users)
	if len(users.Document.Users) == 0 {
		t.Fatal("users fixture is empty")
	}
	for _, user := range users.Document.Users {
		if len(user.PasswordHash) < len("scrypt$16384$8$1$") || user.PasswordHash[:len("scrypt$16384$8$1$")] != "scrypt$16384$8$1$" {
			t.Fatalf("user %s has an unexpected hash form: %s", user.Username, user.PasswordHash)
		}
	}

	var tokens struct {
		PlaintextToken string `json:"plaintextToken"`
		Document       struct {
			Tokens []struct {
				TokenHash string `json:"tokenHash"`
			} `json:"tokens"`
		} `json:"document"`
	}
	loadFixture(t, "files/tokens.json", &tokens)
	digest := sha256.Sum256([]byte(tokens.PlaintextToken))
	if got := hex.EncodeToString(digest[:]); got != tokens.Document.Tokens[0].TokenHash {
		t.Fatalf("token hash = %s, want %s", got, tokens.Document.Tokens[0].TokenHash)
	}

	var lock struct {
		Document struct {
			ProcessID  int   `json:"processId"`
			AcquiredAt int64 `json:"acquiredAt"`
		} `json:"document"`
	}
	loadFixture(t, "files/lock.json", &lock)
	if lock.Document.ProcessID <= 0 || lock.Document.AcquiredAt <= 0 {
		t.Fatalf("lock fixture is invalid: %+v", lock.Document)
	}
}

func TestSegmentFixtureRejectsCorruptBlock(t *testing.T) {
	var fixture segmentFixture
	loadFixture(t, "segment/basic.json", &fixture)

	fileBytes := decodeHex(t, fixture.FileHex)
	indexBytes := decodeHex(t, fixture.IndexHex)
	// Flip one bit inside the first block's value payload: the block CRC must catch it.
	segment, err := ParseSegment(fileBytes, indexBytes)
	if err != nil {
		t.Fatalf("parse segment: %v", err)
	}
	first := segment.Blocks[0]
	fileBytes[first.DataOffset()+int(first.TimestampRawLength)] ^= 0x01
	if _, err := ParseSegment(fileBytes, indexBytes); err == nil {
		t.Fatal("ParseSegment accepted a block whose CRC no longer matches")
	}
}

func TestParseWALTruncatesHalfLine(t *testing.T) {
	var fixture walFixture
	loadFixture(t, "wal/basic.json", &fixture)

	payload := decodeHex(t, fixture.FileHex)
	report, err := ParseWAL(payload[:len(payload)-1])
	if err != nil {
		t.Fatalf("parse WAL with a half line: %v", err)
	}
	if report.DiscardedTailBytes == 0 {
		t.Fatal("half line was not reported as a discarded tail")
	}
	if len(report.Entries) != len(fixture.ExpectedEntries)-1 {
		t.Fatalf("parsed %d entries, want %d", len(report.Entries), len(fixture.ExpectedEntries)-1)
	}
}
