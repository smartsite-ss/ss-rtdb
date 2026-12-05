// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/codec"
	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/format"
)

// goldenFileName is the cross-runtime gate payload: rtdb-node reads this file and must decode exactly
// the same points. Regenerate it with RTDB_GO_UPDATE_GOLDEN=1 after an intentional format change.
const goldenFileName = "testdata/go-written.json"

const (
	goldenDate      uint32 = 20261206
	goldenCreatedAt int64  = 1796515200000
	goldenDatabase         = "go_fixture_db"
)

type goldenPoint struct {
	Timestamp int64 `json:"t"`
	Value     any   `json:"v"`
	Quality   uint8 `json:"q"`
}

type goldenMetric struct {
	MetricName     string        `json:"metricName"`
	ValueType      uint8         `json:"valueType"`
	Points         []goldenPoint `json:"points"`
	ReceivedWindow *goldenWindow `json:"receivedWindow,omitempty"`
}

type goldenWindow struct {
	Min int64 `json:"min"`
	Max int64 `json:"max"`
}

type goldenSegment struct {
	GeneratedBy   string         `json:"generatedBy"`
	FormatVersion int            `json:"formatVersion"`
	Database      string         `json:"database"`
	FileName      string         `json:"fileName"`
	Date          uint32         `json:"date"`
	CreatedAt     int64          `json:"createdAt"`
	HeaderFlags   uint16         `json:"headerFlags"`
	FileBytes     int            `json:"fileBytes"`
	IndexBytes    int            `json:"indexBytes"`
	FileHex       string         `json:"fileHex"`
	IndexHex      string         `json:"indexHex"`
	Metrics       []goldenMetric `json:"expectedPoints"`
}

func goldenBlocks() []Block {
	base := int64(1796515200000)
	receivedMin := base + 1000
	receivedMax := base + 120000
	return []Block{
		{
			MetricName:  "go.station.power.kwh",
			ValueType:   codec.TypeFloat64,
			Timestamps:  []int64{base, base + 60000, base + 120000},
			Values:      codec.Values{Type: codec.TypeFloat64, F64: []float64{10.5, 11, 10.25}},
			ReceivedMin: &receivedMin,
			ReceivedMax: &receivedMax,
		},
		{
			MetricName: "go.station.counter",
			ValueType:  codec.TypeInt64,
			Timestamps: []int64{base, base + 1000, base + 2000, base + 3000},
			Values:     codec.Values{Type: codec.TypeInt64, I64: []int64{9007199254740991, -9007199254740991, 0, 42}},
		},
		{
			MetricName: "go.station.switch.on",
			ValueType:  codec.TypeBool,
			Timestamps: []int64{base, base + 1000, base + 2000, base + 3000, base + 4000},
			Values:     codec.Values{Type: codec.TypeBool, Bool: []bool{true, true, false, false, true}},
			Quality:    []uint8{0, 0, 64, 0, 0},
		},
		{
			MetricName: "go.station.mode",
			ValueType:  codec.TypeString,
			Timestamps: []int64{base, base + 1000, base + 2000, base + 3000},
			Values:     codec.Values{Type: codec.TypeString, Str: []string{"auto", "manual", "auto", "café"}},
		},
	}
}

func goldenMetrics(blocks []Block) []goldenMetric {
	metrics := make([]goldenMetric, len(blocks))
	for index, block := range blocks {
		metric := goldenMetric{MetricName: block.MetricName, ValueType: uint8(block.ValueType)}
		if block.ReceivedMin != nil && block.ReceivedMax != nil {
			metric.ReceivedWindow = &goldenWindow{Min: *block.ReceivedMin, Max: *block.ReceivedMax}
		}
		for pointIndex, timestamp := range block.Timestamps {
			point := goldenPoint{Timestamp: timestamp}
			switch block.ValueType {
			case codec.TypeFloat64:
				point.Value = block.Values.F64[pointIndex]
			case codec.TypeInt64:
				// i64 travels as a decimal string so no JSON consumer can round it.
				point.Value = fmt.Sprintf("%d", block.Values.I64[pointIndex])
			case codec.TypeBool:
				point.Value = block.Values.Bool[pointIndex]
			case codec.TypeString:
				point.Value = block.Values.Str[pointIndex]
			}
			if block.Quality != nil {
				point.Quality = block.Quality[pointIndex]
			}
			metric.Points = append(metric.Points, point)
		}
		metrics[index] = metric
	}
	return metrics
}

func buildGoldenPayload(t *testing.T) ([]byte, goldenSegment) {
	t.Helper()
	blocks := goldenBlocks()
	fileBytes, indexBytes, err := BuildSegmentBytes(blocks, goldenDate, goldenCreatedAt)
	if err != nil {
		t.Fatalf("build segment: %v", err)
	}
	header, err := format.ParseHeader(fileBytes)
	if err != nil {
		t.Fatalf("parse header: %v", err)
	}
	payload := goldenSegment{
		GeneratedBy:   "rtdb-go/rtdbcore/store",
		FormatVersion: int(format.FormatVersion),
		Database:      goldenDatabase,
		FileName:      fmt.Sprintf("%08d-001.seg", goldenDate),
		Date:          goldenDate,
		CreatedAt:     goldenCreatedAt,
		HeaderFlags:   header.Flags,
		FileBytes:     len(fileBytes),
		IndexBytes:    len(indexBytes),
		FileHex:       hex.EncodeToString(fileBytes),
		IndexHex:      hex.EncodeToString(indexBytes),
		Metrics:       goldenMetrics(blocks),
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal golden payload: %v", err)
	}
	return append(encoded, '\n'), payload
}

// TestGoldenSegment keeps testdata/go-written.json in sync with the writer. The Node gate
// (rtdb-node/scripts/check-go-fixtures.ts) consumes that file, so it must be regenerated together
// with any intentional format change.
func TestGoldenSegment(t *testing.T) {
	encoded, _ := buildGoldenPayload(t)
	if os.Getenv("RTDB_GO_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(goldenFileName), 0o755); err != nil {
			t.Fatalf("create testdata directory: %v", err)
		}
		if err := os.WriteFile(goldenFileName, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", goldenFileName, err)
		}
		t.Logf("wrote %s (%d bytes)", goldenFileName, len(encoded))
		return
	}
	existing, err := os.ReadFile(goldenFileName)
	if err != nil {
		t.Fatalf("read %s: %v (run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/store -run TestGoldenSegment)", goldenFileName, err)
	}
	if !bytes.Equal(existing, encoded) {
		t.Fatalf("%s is stale; run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/store -run TestGoldenSegment", goldenFileName)
	}
}
