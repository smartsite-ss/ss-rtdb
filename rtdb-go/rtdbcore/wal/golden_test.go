// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package wal

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// goldenFileName is the WAL half of the cross-runtime gate: rtdb-node parses this file with the
// reference reader. Regenerate it with RTDB_GO_UPDATE_GOLDEN=1 after an intentional format change.
const goldenFileName = "testdata/go-written.json"

// goldenDateNumber is a label for the reader; the file content itself is timezone independent.
const goldenDateNumber uint32 = 20261205

type goldenEntry struct {
	MetricName string `json:"metricName"`
	Timestamp  int64  `json:"t"`
	Value      any    `json:"v"`
	Quality    uint8  `json:"q,omitempty"`
}

type goldenFile struct {
	GeneratedBy string        `json:"generatedBy"`
	Database    string        `json:"database"`
	DateNumber  uint32        `json:"dateNumber"`
	FileName    string        `json:"fileName"`
	FileBytes   int           `json:"fileBytes"`
	ContentHex  string        `json:"contentHex"`
	Entries     []goldenEntry `json:"entries"`
}

func goldenPoints() []Point {
	return []Point{
		{MetricName: "go.wal.power.kwh", Timestamp: baseTimestamp, Value: 12.5},
		{MetricName: "go.wal.switch.on", Timestamp: baseTimestamp + 1000, Value: false},
		{MetricName: "go.wal.counter", Timestamp: baseTimestamp + 2000, Value: int64(9007199254740991)},
		{MetricName: "go.wal.mode", Timestamp: baseTimestamp + 3000, Value: "café"},
		{MetricName: "go.wal.temperature", Timestamp: baseTimestamp + 4000, Value: 23.5, Quality: 64},
	}
}

func buildGoldenWAL(t *testing.T) ([]byte, goldenFile) {
	t.Helper()
	dataDir := t.TempDir()
	log, err := Open(Options{DataDir: dataDir, Database: "go_fixture_db"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	receipt, err := log.Append(goldenPoints())
	if err != nil {
		_ = log.Close()
		t.Fatalf("append: %v", err)
	}
	if len(receipt.FileRanges) != 1 {
		_ = log.Close()
		t.Fatalf("file ranges = %d, want 1", len(receipt.FileRanges))
	}
	path := log.files[receipt.FileRanges[0].DateNumber].path
	if err := log.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	entries := make([]goldenEntry, 0, len(goldenPoints()))
	for _, point := range goldenPoints() {
		entry := goldenEntry{MetricName: point.MetricName, Timestamp: point.Timestamp, Quality: point.Quality}
		if value, ok := point.Value.(int64); ok {
			entry.Value = fmt.Sprintf("%d", value)
		} else {
			entry.Value = point.Value
		}
		entries = append(entries, entry)
	}
	payload := goldenFile{
		GeneratedBy: "rtdb-go/rtdbcore/wal",
		Database:    "go_fixture_db",
		DateNumber:  goldenDateNumber,
		FileName:    fmt.Sprintf("%08d.wal", goldenDateNumber),
		FileBytes:   len(content),
		ContentHex:  hex.EncodeToString(content),
		Entries:     entries,
	}
	encoded, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal golden payload: %v", err)
	}
	return append(encoded, '\n'), payload
}

// TestGoldenWAL keeps testdata/go-written.json in sync with the writer; rtdb-node's
// scripts/check-go-fixtures.ts consumes it.
func TestGoldenWAL(t *testing.T) {
	encoded, _ := buildGoldenWAL(t)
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
		t.Fatalf("read %s: %v (run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/wal -run TestGoldenWAL)", goldenFileName, err)
	}
	if !bytes.Equal(existing, encoded) {
		t.Fatalf("%s is stale; run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbcore/wal -run TestGoldenWAL", goldenFileName)
	}
}
