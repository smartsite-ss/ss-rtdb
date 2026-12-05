// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/types"
)

// basicSegmentFixture is the subset of `spec/fixtures/segment/basic.json` this test consumes: a
// segment written by the reference implementation plus the points a correct reader must return.
type basicSegmentFixture struct {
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

// TestQueryMatchesNodeWrittenSegmentFixture is the cross-runtime query gate: the data root holds a
// segment produced by `rtdb-node`, and the Go engine must return exactly the documented points
// (timestamps, values, quality flags) for every metric.
func TestQueryMatchesNodeWrittenSegmentFixture(t *testing.T) {
	fixturePath := filepath.Join("..", "..", "spec", "fixtures", "segment", "basic.json")
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Skipf("segment fixture is not available: %v", err)
	}
	var fixture basicSegmentFixture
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
	indexName := fixture.FileName[:len(fixture.FileName)-len(".seg")] + ".idx"
	if err := os.WriteFile(filepath.Join(dayDirectory, indexName), indexBytes, 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}

	// Group the expected points by metric: one metric can span several blocks (and therefore several
	// fixture entries), and the query result is the ascending merge of them.
	expected := make(map[string][]types.Point, len(fixture.Expected))
	valueTypes := make(map[string]uint8, len(fixture.Expected))
	for _, metric := range fixture.Expected {
		valueTypes[metric.MetricName] = metric.ValueType
		for _, point := range metric.Points {
			quality := uint8(0)
			if point.Quality != nil {
				quality = *point.Quality
			}
			expected[metric.MetricName] = append(expected[metric.MetricName], types.Point{
				Timestamp: point.Timestamp,
				Value:     fixtureValue(t, metric.ValueType, point.Value),
				Quality:   quality,
			})
		}
	}
	for metric := range expected {
		sort.SliceStable(expected[metric], func(left, right int) bool {
			return expected[metric][left].Timestamp < expected[metric][right].Timestamp
		})
	}

	engine := openEngine(t, DefaultOptions(dataDir))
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
			if got.Timestamp != want[index].Timestamp {
				t.Fatalf("metric %s point %d timestamp = %d, want %d", metric, index, got.Timestamp, want[index].Timestamp)
			}
			if got.Quality != want[index].Quality {
				t.Fatalf("metric %s point %d quality = 0x%02x, want 0x%02x", metric, index, got.Quality, want[index].Quality)
			}
			if got.Value.String() != want[index].Value.String() {
				t.Fatalf("metric %s point %d value = %s, want %s", metric, index, got.Value.String(), want[index].Value.String())
			}
		}

		last, err := engine.QueryLast(context.Background(), fixture.Database, metric, types.LastOptions{})
		if err != nil {
			t.Fatalf("last %s: %v", metric, err)
		}
		if last == nil || last.Timestamp != want[len(want)-1].Timestamp {
			t.Fatalf("metric %s last point = %+v, want timestamp %d", metric, last, want[len(want)-1].Timestamp)
		}

		count, err := engine.QueryCount(context.Background(), fixture.Database, metric, types.CountOptions{
			Start: 1796428799999, End: 1796436000000, Exact: true,
		})
		if err != nil {
			t.Fatalf("count %s: %v", metric, err)
		}
		if count != int64(len(want)) {
			t.Fatalf("metric %s exact count = %d, want %d", metric, count, len(want))
		}
	}
}

// fixtureValue converts one JSON fixture value into the typed union.
func fixtureValue(t *testing.T, valueType uint8, raw json.RawMessage) types.Value {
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
		value, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			t.Fatalf("parse i64 fixture text %q: %v", text, err)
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
		t.Fatalf("unknown fixture value type %d", valueType)
		return types.Value{}
	}
}
