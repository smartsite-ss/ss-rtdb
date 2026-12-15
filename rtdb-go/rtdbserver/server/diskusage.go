// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Disk-space monitoring for GET /api/v1/status and GET /metrics (monitor.* configuration).
//
// Measures the filesystem that holds monitor.diskPath (empty = dataDir, so the default layout
// watches the same mount as the data root, e.g. /home). Used percent follows GNU df:
// used / (used + available) * 100, where used excludes the filesystem's reserved blocks and
// available is the unprivileged available space. The same math ships in Node (disk-usage.ts).

package server

import (
	"path/filepath"
)

// diskUsageSnapshot mirrors the status.disk block.
type diskUsageSnapshot struct {
	Path            string
	TotalBytes      uint64
	UsedBytes       uint64
	AvailableBytes  uint64
	UsedPercent     float64
	WarnPercent     int
	CriticalPercent int
	State           string
}

// diskSpace is the raw statfs / GetDiskFreeSpaceEx result (bytes).
type diskSpace struct {
	totalBytes     uint64
	freeBytes      uint64
	availableBytes uint64
}

// classifyDiskState evaluates the configured thresholds; critical wins when both match.
func classifyDiskState(usedPercent float64, warnPercent, criticalPercent int) string {
	if usedPercent >= float64(criticalPercent) {
		return "critical"
	}
	if usedPercent >= float64(warnPercent) {
		return "warning"
	}
	return "ok"
}

// diskStateCode encodes disk.state for Prometheus (3 = unavailable).
func diskStateCode(state string) int {
	switch state {
	case "ok":
		return 0
	case "warning":
		return 1
	case "critical":
		return 2
	default:
		return 3
	}
}

// diskUsageSnapshot measures the monitored filesystem; nil when the path cannot be inspected.
func (s *Server) diskUsageSnapshot() *diskUsageSnapshot {
	configured := s.config.MonitorDiskPath
	if configured == "" {
		configured = s.config.DataDir
	}
	path, err := filepath.Abs(configured)
	if err != nil {
		path = configured
	}
	space, err := statFilesystem(path)
	if err != nil || space.totalBytes == 0 {
		return nil
	}
	var usedBytes uint64
	if space.totalBytes > space.freeBytes {
		usedBytes = space.totalBytes - space.freeBytes
	}
	usable := usedBytes + space.availableBytes
	usedPercent := 0.0
	if usable > 0 {
		usedPercent = round2(float64(usedBytes) / float64(usable) * 100)
	}
	return &diskUsageSnapshot{
		Path:            path,
		TotalBytes:      space.totalBytes,
		UsedBytes:       usedBytes,
		AvailableBytes:  space.availableBytes,
		UsedPercent:     usedPercent,
		WarnPercent:     s.config.MonitorDiskWarnPercent,
		CriticalPercent: s.config.MonitorDiskCriticalPct,
		State:           classifyDiskState(usedPercent, s.config.MonitorDiskWarnPercent, s.config.MonitorDiskCriticalPct),
	}
}

// diskUsageBody renders the status.disk block (nil when unavailable -> JSON null).
func (s *Server) diskUsageBody() map[string]any {
	snapshot := s.diskUsageSnapshot()
	if snapshot == nil {
		return nil
	}
	return map[string]any{
		"path":            snapshot.Path,
		"totalBytes":      snapshot.TotalBytes,
		"usedBytes":       snapshot.UsedBytes,
		"availableBytes":  snapshot.AvailableBytes,
		"usedPercent":     snapshot.UsedPercent,
		"warnPercent":     snapshot.WarnPercent,
		"criticalPercent": snapshot.CriticalPercent,
		"state":           snapshot.State,
	}
}
