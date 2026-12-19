// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/format"
)

// goldenDayMetricsFileName is the Go-written day metric inventory fixture read by the Node gate
// (`rtdb-node/scripts/check-go-fixtures.ts`). Regenerate with RTDB_GO_UPDATE_GOLDEN=1.
const goldenDayMetricsFileName = "testdata/go-written-day-metrics.json"

// goldenDayMetricsFixedMtime is a whole-second instant so NTFS and Unix filesystems report the same
// millisecond modification time after the test and the Node gate both apply it.
const goldenDayMetricsFixedMtime = int64(1796428800000) // 2026-12-05T00:00:00Z

type goldenDayMetricsSegment struct {
	FileName  string `json:"fileName"`
	MTimeMs   int64  `json:"mtimeMs"`
	FileBytes int64  `json:"fileBytes"`
	FileHex   string `json:"fileHex"`
	IndexHex  string `json:"indexHex"`
}

type goldenDayMetrics struct {
	Database    string                    `json:"database"`
	DateNumber  uint32                    `json:"dateNumber"`
	FileName    string                    `json:"fileName"`
	Metrics     []string                  `json:"metrics"`
	Fingerprint string                    `json:"fingerprint"`
	SidecarJSON string                    `json:"sidecarJson"`
	SidecarHex  string                    `json:"sidecarHex"`
	Segments    []goldenDayMetricsSegment `json:"segments"`
}

// TestGoldenDayMetrics keeps the Go-written sidecar fixture in sync with the Go writer. The Node
// gate consumes the sidecar as-is and also rebuilds it from the fixture segments.
func TestGoldenDayMetrics(t *testing.T) {
	dataDir := t.TempDir()
	database := "golden_metrics"
	base := time.Date(2026, time.December, 5, 10, 0, 0, 0, time.Local).UnixMilli()
	dateNumber := format.DateNumberFromTimestamp(base)
	appender, err := OpenAppender(AppenderOptions{DataDir: dataDir, Database: database, CreatedAt: base})
	if err != nil {
		t.Fatalf("open appender: %v", err)
	}
	metrics := []string{"m.alpha", "m.beta", "中文.指标", "quote\"back\\slash"}
	for index, metric := range metrics {
		if _, err := appender.AppendBlock(mustBlock(t, floatBlock(metric, base+int64(index*1000), base+int64(index*1000)+1))); err != nil {
			t.Fatalf("append %s: %v", metric, err)
		}
	}
	if err := appender.Close(); err != nil {
		t.Fatalf("close appender: %v", err)
	}

	dayDirectory := filepath.Join(dataDir, database, fmt.Sprintf("%08d", dateNumber))
	entries, err := os.ReadDir(dayDirectory)
	if err != nil {
		t.Fatalf("read day directory: %v", err)
	}
	segmentName := ""
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".seg" {
			segmentName = entry.Name()
			when := time.UnixMilli(goldenDayMetricsFixedMtime)
			if err := os.Chtimes(filepath.Join(dayDirectory, segmentName), when, when); err != nil {
				t.Fatalf("set segment mtime: %v", err)
			}
		}
	}
	if segmentName == "" {
		t.Fatal("no segment file found")
	}

	snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
		DataDir: dataDir, Database: database, DateNumber: dateNumber, Persist: true,
	})
	if err != nil {
		t.Fatalf("load day metrics: %v", err)
	}
	if !snapshot.Rebuilt || !snapshot.Persisted {
		t.Fatalf("rebuilt/persisted = %v/%v, want true/true", snapshot.Rebuilt, snapshot.Persisted)
	}

	segmentBytes, err := os.ReadFile(filepath.Join(dayDirectory, segmentName))
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	indexBytes, err := os.ReadFile(filepath.Join(dayDirectory, strings.TrimSuffix(segmentName, ".seg")+".idx"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	sidecarBytes, err := os.ReadFile(filepath.Join(dayDirectory, format.FormatDayMetricsFileName(dateNumber)))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}

	golden := goldenDayMetrics{
		Database:    database,
		DateNumber:  dateNumber,
		FileName:    format.FormatDayMetricsFileName(dateNumber),
		Metrics:     snapshot.Metrics,
		Fingerprint: snapshot.Fingerprint,
		SidecarJSON: string(sidecarBytes),
		SidecarHex:  hex.EncodeToString(sidecarBytes),
		Segments: []goldenDayMetricsSegment{
			{
				FileName:  segmentName,
				MTimeMs:   goldenDayMetricsFixedMtime,
				FileBytes: int64(len(segmentBytes)),
				FileHex:   hex.EncodeToString(segmentBytes),
				IndexHex:  hex.EncodeToString(indexBytes),
			},
		},
	}
	encoded, err := json.MarshalIndent(golden, "", "  ")
	if err != nil {
		t.Fatalf("encode golden: %v", err)
	}
	encoded = append(encoded, '\n')

	if os.Getenv("RTDB_GO_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(goldenDayMetricsFileName), 0o755); err != nil {
			t.Fatalf("create testdata directory: %v", err)
		}
		if err := os.WriteFile(goldenDayMetricsFileName, encoded, 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		return
	}
	existing, err := os.ReadFile(goldenDayMetricsFileName)
	if err != nil {
		t.Fatalf("read %s: %v (run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/store -run TestGoldenDayMetrics)", goldenDayMetricsFileName, err)
	}
	if string(existing) != string(encoded) {
		t.Fatalf("%s is stale; run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/store -run TestGoldenDayMetrics", goldenDayMetricsFileName)
	}
}
