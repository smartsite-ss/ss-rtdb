// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/config"
)

// TestClassifyDiskState checks the shared threshold rules (defaults 70 / 80; critical wins).
func TestClassifyDiskState(t *testing.T) {
	cases := []struct {
		percent  float64
		warn     int
		critical int
		want     string
	}{
		{0, 70, 80, "ok"},
		{69.99, 70, 80, "ok"},
		{70, 70, 80, "warning"},
		{79.99, 70, 80, "warning"},
		{80, 70, 80, "critical"},
		{100, 70, 80, "critical"},
		{50, 40, 60, "warning"},
		{60, 40, 60, "critical"},
		{50, 60, 40, "critical"},
		{30, 60, 40, "ok"},
	}
	for _, tc := range cases {
		if got := classifyDiskState(tc.percent, tc.warn, tc.critical); got != tc.want {
			t.Errorf("classifyDiskState(%v, %d, %d) = %q, want %q", tc.percent, tc.warn, tc.critical, got, tc.want)
		}
	}
}

// TestStatusDiskBlockAndMetrics verifies the status.disk shape and the Prometheus disk families.
func TestStatusDiskBlockAndMetrics(t *testing.T) {
	server, _ := newTestServer(t, nil)
	status, payload := doJSON(t, "GET", server.URL+"/api/v1/status", "", "")
	if status != 200 {
		t.Fatalf("status = %d %v", status, payload)
	}
	disk, ok := payload["disk"].(map[string]any)
	if !ok {
		t.Fatalf("status.disk = %T, want an object", payload["disk"])
	}
	if path, _ := disk["path"].(string); !filepath.IsAbs(path) {
		t.Errorf("status.disk.path = %v, want an absolute path", disk["path"])
	}
	for _, key := range []string{"totalBytes", "usedBytes", "availableBytes"} {
		value, ok := disk[key].(float64)
		if !ok || value <= 0 {
			t.Errorf("status.disk.%s = %v, want a positive number", key, disk[key])
		}
	}
	percent, ok := disk["usedPercent"].(float64)
	if !ok || percent < 0 || percent > 100 {
		t.Errorf("status.disk.usedPercent = %v, want 0..100", disk["usedPercent"])
	}
	if disk["warnPercent"] != float64(70) || disk["criticalPercent"] != float64(80) {
		t.Errorf("status.disk thresholds = %v/%v, want 70/80", disk["warnPercent"], disk["criticalPercent"])
	}
	state, _ := disk["state"].(string)
	if state != "ok" && state != "warning" && state != "critical" {
		t.Errorf("status.disk.state = %q", state)
	}

	response, err := http.Get(server.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	text := string(raw)
	for _, family := range []string{
		"rtdb_disk_total_bytes ",
		"rtdb_disk_used_bytes ",
		"rtdb_disk_available_bytes ",
		"rtdb_disk_used_percent ",
		"rtdb_disk_state ",
	} {
		if !strings.Contains(text, family) {
			t.Errorf("/metrics missing %q", family)
		}
	}
}

// TestDiskUsageSnapshotMissingPath returns nil (JSON null) when the monitored path cannot be inspected.
func TestDiskUsageSnapshotMissingPath(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = filepath.Join(t.TempDir(), "data")
	cfg.MonitorDiskPath = filepath.Join(t.TempDir(), "does-not-exist")
	server := &Server{config: cfg}
	if snapshot := server.diskUsageSnapshot(); snapshot != nil {
		t.Fatalf("diskUsageSnapshot() = %+v, want nil", snapshot)
	}
	if body := server.diskUsageBody(); body != nil {
		t.Fatalf("diskUsageBody() = %v, want nil", body)
	}
}
