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

// goldenDatabaseMetricsFileName is the Go-written database-level metadata fixture read by the Node
// gate (`rtdb-node/scripts/check-go-fixtures.ts`). Regenerate with RTDB_GO_UPDATE_GOLDEN=1.
const goldenDatabaseMetricsFileName = "testdata/go-written-database-metrics.json"

type goldenDatabaseMetricsDay struct {
	DateNumber      uint32                    `json:"dateNumber"`
	SidecarFileName string                    `json:"sidecarFileName"`
	SidecarJSON     string                    `json:"sidecarJson"`
	SidecarHex      string                    `json:"sidecarHex"`
	Fingerprint     string                    `json:"fingerprint"`
	Metrics         []string                  `json:"metrics"`
	Segments        []goldenDayMetricsSegment `json:"segments"`
}

type goldenDatabaseMetrics struct {
	Database    string                     `json:"database"`
	FileName    string                     `json:"fileName"`
	FileBytes   int                        `json:"fileBytes"`
	FileJSON    string                     `json:"fileJson"`
	FileHex     string                     `json:"fileHex"`
	Days        []goldenDatabaseMetricsDay `json:"days"`
	Metrics     []string                   `json:"metrics"`
	Fingerprint string                     `json:"fingerprint"`
}

// TestGoldenDatabaseMetrics keeps the Go-written database-level sidecar fixture in sync with the Go
// writer. The Node gate reads it as-is, re-encodes it and rebuilds it from the fixture segments.
func TestGoldenDatabaseMetrics(t *testing.T) {
	dataDir := t.TempDir()
	database := "golden_db_metrics"
	late := time.Date(2026, time.December, 5, 10, 0, 0, 0, time.Local)
	early := time.Date(2026, time.December, 4, 10, 0, 0, 0, time.Local)
	daySpecs := []struct {
		base    time.Time
		metrics []string
	}{
		{base: late, metrics: []string{"m.alpha", "m.beta", "中文.指标", "quote\"back\\slash"}},
		{base: early, metrics: []string{"m.beta", "station01.backfill"}},
	}

	for _, spec := range daySpecs {
		base := spec.base.UnixMilli()
		appender, err := OpenAppender(AppenderOptions{DataDir: dataDir, Database: database, CreatedAt: base})
		if err != nil {
			t.Fatalf("open appender: %v", err)
		}
		for index, metric := range spec.metrics {
			appendMetricBlock(t, appender, metric, base+int64(index*1000))
		}
		if err := appender.Close(); err != nil {
			t.Fatalf("close appender: %v", err)
		}
	}

	goldenDays := make([]goldenDatabaseMetricsDay, 0, len(daySpecs))
	for _, spec := range daySpecs {
		base := spec.base.UnixMilli()
		dateNumber := format.DateNumberFromTimestamp(base)
		dayDirectory := filepath.Join(dataDir, database, fmt.Sprintf("%08d", dateNumber))
		entries, err := os.ReadDir(dayDirectory)
		if err != nil {
			t.Fatalf("read day directory %d: %v", dateNumber, err)
		}
		segments := make([]goldenDayMetricsSegment, 0, 1)
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) != ".seg" {
				continue
			}
			when := time.UnixMilli(goldenDayMetricsFixedMtime)
			if err := os.Chtimes(filepath.Join(dayDirectory, entry.Name()), when, when); err != nil {
				t.Fatalf("set segment mtime: %v", err)
			}
		}
		for _, entry := range entries {
			if filepath.Ext(entry.Name()) != ".seg" {
				continue
			}
			segmentBytes, err := os.ReadFile(filepath.Join(dayDirectory, entry.Name()))
			if err != nil {
				t.Fatalf("read segment: %v", err)
			}
			indexBytes, err := os.ReadFile(filepath.Join(dayDirectory, strings.TrimSuffix(entry.Name(), ".seg")+".idx"))
			if err != nil {
				t.Fatalf("read index: %v", err)
			}
			segments = append(segments, goldenDayMetricsSegment{
				FileName:  entry.Name(),
				MTimeMs:   goldenDayMetricsFixedMtime,
				FileBytes: int64(len(segmentBytes)),
				FileHex:   hex.EncodeToString(segmentBytes),
				IndexHex:  hex.EncodeToString(indexBytes),
			})
		}
		if len(segments) == 0 {
			t.Fatalf("no segment in day %d", dateNumber)
		}
		snapshot, err := LoadDayMetrics(DayMetricsLoadOptions{
			DataDir: dataDir, Database: database, DateNumber: dateNumber, Persist: true,
		})
		if err != nil {
			t.Fatalf("load day metrics %d: %v", dateNumber, err)
		}
		if !snapshot.Rebuilt || !snapshot.Persisted {
			t.Fatalf("day %d rebuilt/persisted = %v/%v, want true/true", dateNumber, snapshot.Rebuilt, snapshot.Persisted)
		}
		sidecarBytes, err := os.ReadFile(filepath.Join(dayDirectory, format.FormatDayMetricsFileName(dateNumber)))
		if err != nil {
			t.Fatalf("read day sidecar %d: %v", dateNumber, err)
		}
		goldenDays = append(goldenDays, goldenDatabaseMetricsDay{
			DateNumber:      dateNumber,
			SidecarFileName: format.FormatDayMetricsFileName(dateNumber),
			SidecarJSON:     string(sidecarBytes),
			SidecarHex:      hex.EncodeToString(sidecarBytes),
			Fingerprint:     snapshot.Fingerprint,
			Metrics:         snapshot.Metrics,
			Segments:        segments,
		})
	}

	refresh, err := RefreshDatabaseMetrics(DatabaseMetricsRefreshOptions{
		DataDir: dataDir, Database: database, Persist: true,
	})
	if err != nil {
		t.Fatalf("refresh database metrics: %v", err)
	}
	if !refresh.Persisted || len(refresh.RebuiltDays) != 0 {
		t.Fatalf("refresh persisted/rebuilt = %v/%v, want true/[]", refresh.Persisted, refresh.RebuiltDays)
	}
	fileBytes, err := os.ReadFile(filepath.Join(dataDir, database, format.DatabaseMetricsFileName))
	if err != nil {
		t.Fatalf("read metrics.json: %v", err)
	}
	golden := goldenDatabaseMetrics{
		Database:    database,
		FileName:    format.DatabaseMetricsFileName,
		FileBytes:   len(fileBytes),
		FileJSON:    string(fileBytes),
		FileHex:     hex.EncodeToString(fileBytes),
		Days:        goldenDays,
		Metrics:     refresh.Record.Metrics,
		Fingerprint: refresh.Record.Fingerprint,
	}
	encoded, err := json.MarshalIndent(golden, "", "  ")
	if err != nil {
		t.Fatalf("encode golden: %v", err)
	}
	encoded = append(encoded, '\n')

	if os.Getenv("RTDB_GO_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(goldenDatabaseMetricsFileName), 0o755); err != nil {
			t.Fatalf("create testdata directory: %v", err)
		}
		if err := os.WriteFile(goldenDatabaseMetricsFileName, encoded, 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		return
	}
	existing, err := os.ReadFile(goldenDatabaseMetricsFileName)
	if err != nil {
		t.Fatalf("read %s: %v (run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/store -run TestGoldenDatabaseMetrics)", goldenDatabaseMetricsFileName, err)
	}
	if string(existing) != string(encoded) {
		t.Fatalf("%s is stale; run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/store -run TestGoldenDatabaseMetrics", goldenDatabaseMetricsFileName)
	}
}
