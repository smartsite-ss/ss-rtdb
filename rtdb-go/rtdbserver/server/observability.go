// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Observability endpoints: GET /api/v1/status (runtime report), GET /metrics (Prometheus text)
// and the API documentation placeholders. Runtime counters come from the engine stats snapshot;
// process-level figures use the Go runtime (documented deviation from the Node figures).

package server

import (
	"net/http"
	"runtime"
	"strconv"
	"strings"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/compat"
)

// handleStatus implements GET /api/v1/status (exempt from authentication).
func (s *Server) handleStatus(writer http.ResponseWriter, request *http.Request) {
	stats, err := s.engine.Stats(request.Context())
	if err != nil {
		writeError(writer, err)
		return
	}
	memory := s.memorySnapshot()
	compatStats := s.compatStatsSnapshot()
	writeJSON(writer, http.StatusOK, map[string]any{
		"uptimeMs":  stats.UptimeMs,
		"databases": stats.Databases,
		"metrics":   stats.Metrics,
		// Runtime identity: the console shows backend / version / release date on the status page.
		"build": buildStatusBody(),
		"write": map[string]any{
			"pointsPerSec":   stats.Write.PointsPerSecond,
			"buffered":       stats.Write.BufferedPoints,
			"duplicates":     stats.Write.DuplicatePoints,
			"backfilled":     stats.Write.BackfilledPoints,
			"qualityDropped": stats.Write.QualityDropped,
			"tagsIgnored":    s.tagsIgnoredTotal(),
		},
		"wal": map[string]any{
			"pendingBytes":       stats.WAL.PendingBytes,
			"outstandingBatches": stats.WAL.OutstandingBatches,
			"pendingPoints":      stats.WAL.PendingPoints,
			"lastFsyncMs":        stats.WAL.LastFsyncMs,
		},
		"segments": map[string]any{
			"openFiles":  0,
			"bytesToday": stats.SegmentsBytesToday,
		},
		// Filesystem usage of monitor.diskPath (else dataDir) with the configured warning/critical thresholds.
		"disk": s.diskUsageBody(),
		"cpu":  s.cpuSnapshot(),
		"memory": map[string]any{
			"rssMb":         memory.rssMb,
			"heapTotalMb":   memory.heapTotalMb,
			"heapUsedMb":    memory.heapUsedMb,
			"externalMb":    memory.externalMb,
			"systemTotalMb": memory.systemTotalMb,
			"systemPercent": memory.systemPercent,
			"heapPercent":   memory.heapPercent,
		},
		"cache": map[string]any{
			"blocks":       s.engine.Options().CacheBlocks,
			"blockHitRate": 0,
			"heapUsedMb":   memory.heapUsedMb,
			"externalMb":   memory.externalMb,
		},
		"gc": s.gcSnapshot(),
		"query": map[string]any{
			"count": stats.Query.Count,
			"p50Ms": stats.Query.P50Ms,
			"p95Ms": stats.Query.P95Ms,
			"p99Ms": stats.Query.P99Ms,
			"maxMs": stats.Query.MaxMs,
		},
		"compat": map[string]any{
			"influx": compatInfluxBody(s, compatStats),
		},
	})
}

// compatStatsSnapshot snapshots the compat counters (zeroed when the adapter is disabled).
func (s *Server) compatStatsSnapshot() compat.StatsSnapshot {
	if s.compat == nil {
		return compat.StatsSnapshot{}
	}
	return s.compat.Stats.Snapshot()
}

// compatInfluxBody builds the compat.influx section of the status report.
func compatInfluxBody(server *Server, stats compat.StatsSnapshot) map[string]any {
	return map[string]any{
		"enabled":         server.config.CompatInfluxEnabled,
		"tagFolding":      server.config.CompatInfluxTagFolding,
		"fieldFolding":    server.config.CompatInfluxFieldFolding,
		"influxql":        server.config.CompatInfluxInfluxQL,
		"requests":        stats.Requests,
		"writePoints":     stats.WritePoints,
		"duplicates":      stats.Duplicates,
		"truncatedPoints": stats.TruncatedPoints,
		"rejectedLines":   stats.RejectedLines,
		"tagsFolded":      stats.TagsFolded,
		"tagsDropped":     stats.TagsDropped,
		"influxqlQueries": stats.InfluxQLQueries,
		"unmappedMetrics": stats.UnmappedMetrics,
		"cardinalityWarn": stats.CardinalityWarn,
	}
}

// runtimeMemory is the Go runtime memory snapshot (documented deviation: Go figures differ from
// process.memoryUsage but keep the same keys).
type runtimeMemory struct {
	rssMb         float64
	heapTotalMb   float64
	heapUsedMb    float64
	externalMb    float64
	systemTotalMb float64
	systemPercent float64
	heapPercent   float64
}

func mb(bytes uint64) float64 {
	return float64(bytes) / 1_000_000
}

// memorySnapshot reads runtime.MemStats once.
func (s *Server) memorySnapshot() runtimeMemory {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	snapshot := runtimeMemory{
		rssMb:       mb(stats.Sys),
		heapTotalMb: mb(stats.HeapSys),
		heapUsedMb:  mb(stats.HeapAlloc),
		externalMb:  mb(stats.Sys - stats.HeapSys),
	}
	if snapshot.systemTotalMb > 0 {
		snapshot.systemPercent = round2(snapshot.rssMb / snapshot.systemTotalMb * 100)
	}
	if snapshot.heapTotalMb > 0 {
		snapshot.heapPercent = round2(snapshot.heapUsedMb / snapshot.heapTotalMb * 100)
	}
	return snapshot
}

// cpuSnapshot returns the process CPU figures from the process CPU sampler (see cpu_sampler.go).
func (s *Server) cpuSnapshot() map[string]any {
	percent, systemPercent, userMs, systemMs := s.cpu.snapshot()
	return map[string]any{
		"percent":       percent,
		"systemPercent": systemPercent,
		"userMs":        userMs,
		"systemMs":      systemMs,
	}
}

// gcSnapshot maps runtime.MemStats GC counters to the gc shape (count, totalMs, maxMs).
func (s *Server) gcSnapshot() map[string]any {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	var maxPauseMs float64
	for _, pause := range stats.PauseNs {
		pauseMs := float64(pause) / 1_000_000
		if pauseMs > maxPauseMs {
			maxPauseMs = pauseMs
		}
	}
	return map[string]any{
		"count":   stats.NumGC,
		"totalMs": round2(float64(stats.PauseTotalNs) / 1_000_000),
		"maxMs":   round2(maxPauseMs),
	}
}

func round2(value float64) float64 {
	return float64(int64(value*100+0.5)) / 100
}

// handleMetrics implements GET /metrics (Prometheus 0.0.4 text format).
func (s *Server) handleMetrics(writer http.ResponseWriter, request *http.Request) {
	stats, err := s.engine.Stats(request.Context())
	if err != nil {
		writeError(writer, err)
		return
	}
	memory := s.memorySnapshot()
	gc := s.gcSnapshot()
	uptimeSeconds := float64(stats.UptimeMs) / 1000

	var body strings.Builder
	// Names, HELP text and TYPE come from the shared metrics.json catalog (see metrics_catalog.go).
	sample := func(name string, value any) {
		entry := goMetricEntry(name)
		body.WriteString("# HELP " + name + " " + entry.goHelpText() + "\n")
		body.WriteString("# TYPE " + name + " " + entry.goTypeText() + "\n")
		body.WriteString(name + " " + formatPromValue(value) + "\n")
	}

	sample("rtdb_uptime_seconds", uptimeSeconds)
	sample("rtdb_databases", stats.Databases)
	sample("rtdb_metrics", stats.Metrics)
	sample("rtdb_write_points_per_second", stats.Write.PointsPerSecond)
	sample("rtdb_write_buffered_points", stats.Write.BufferedPoints)
	sample("rtdb_write_duplicate_points_total", stats.Write.DuplicatePoints)
	sample("rtdb_write_backfilled_total", stats.Write.BackfilledPoints)
	sample("rtdb_write_quality_dropped_total", stats.Write.QualityDropped)
	sample("rtdb_write_tags_ignored_total", s.tagsIgnoredTotal())
	blockEntry := goMetricEntry("rtdb_block_points")
	body.WriteString("# HELP rtdb_block_points " + blockEntry.goHelpText() + "\n")
	body.WriteString("# TYPE rtdb_block_points " + blockEntry.goTypeText() + "\n")
	for index := 0; index < len(stats.Blocks.Buckets); index++ {
		bound := "+Inf"
		if index < len(rtdbcore.BlockPointBuckets) {
			bound = strconv.Itoa(rtdbcore.BlockPointBuckets[index])
		}
		body.WriteString("rtdb_block_points_bucket{le=\"" + bound + "\"} " +
			formatPromValue(stats.Blocks.Buckets[index]) + "\n")
	}
	body.WriteString("rtdb_block_points_sum " + formatPromValue(stats.Blocks.SumPoints) + "\n")
	body.WriteString("rtdb_block_points_count " + formatPromValue(stats.Blocks.Count) + "\n")
	sample("rtdb_block_avg_points", stats.Blocks.AvgPoints)
	sample("rtdb_wal_pending_bytes", stats.WAL.PendingBytes)
	sample("rtdb_wal_outstanding_batches", stats.WAL.OutstandingBatches)
	sample("rtdb_wal_pending_points", stats.WAL.PendingPoints)
	if stats.WAL.LastFsyncMs > 0 {
		sample("rtdb_wal_last_fsync_timestamp_seconds", float64(stats.WAL.LastFsyncMs)/1000)
	} else {
		sample("rtdb_wal_last_fsync_timestamp_seconds", 0)
	}
	sample("rtdb_segments_bytes_today", stats.SegmentsBytesToday)
	disk := s.diskUsageSnapshot()
	if disk == nil {
		sample("rtdb_disk_total_bytes", 0)
		sample("rtdb_disk_used_bytes", 0)
		sample("rtdb_disk_available_bytes", 0)
		sample("rtdb_disk_used_percent", 0)
		sample("rtdb_disk_state", 3)
	} else {
		sample("rtdb_disk_total_bytes", disk.TotalBytes)
		sample("rtdb_disk_used_bytes", disk.UsedBytes)
		sample("rtdb_disk_available_bytes", disk.AvailableBytes)
		sample("rtdb_disk_used_percent", disk.UsedPercent)
		sample("rtdb_disk_state", diskStateCode(disk.State))
	}
	cpuPercent, cpuSystemPercent, cpuUserMs, cpuSystemMs := s.cpu.snapshot()
	sample("rtdb_process_cpu_percent", cpuPercent)
	sample("rtdb_process_cpu_system_percent", cpuSystemPercent)
	sample("rtdb_process_cpu_user_seconds_total", cpuUserMs/1000)
	sample("rtdb_process_cpu_system_seconds_total", cpuSystemMs/1000)
	sample("rtdb_process_resident_memory_bytes", uint64(memory.rssMb*1_000_000))
	sample("rtdb_process_heap_total_bytes", uint64(memory.heapTotalMb*1_000_000))
	sample("rtdb_process_heap_used_bytes", uint64(memory.heapUsedMb*1_000_000))
	sample("rtdb_process_external_bytes", uint64(memory.externalMb*1_000_000))
	sample("rtdb_gc_count_total", gc["count"])
	sample("rtdb_gc_pause_total_seconds", gc["totalMs"].(float64)/1000)
	sample("rtdb_gc_pause_max_seconds", gc["maxMs"].(float64)/1000)
	sample("rtdb_query_count_total", stats.Query.Count)
	// Latency quantiles carry the quantile label (0.0.4 exposition).
	latencyEntry := goMetricEntry("rtdb_query_duration_seconds")
	for _, quantile := range []struct {
		label string
		value float64
	}{{"0.5", stats.Query.P50Ms}, {"0.95", stats.Query.P95Ms}, {"0.99", stats.Query.P99Ms}} {
		body.WriteString("# HELP rtdb_query_duration_seconds " + latencyEntry.goHelpText() + "\n")
		body.WriteString("# TYPE rtdb_query_duration_seconds " + latencyEntry.goTypeText() + "\n")
		body.WriteString("rtdb_query_duration_seconds{quantile=\"" + quantile.label + "\"} " +
			formatPromValue(quantile.value/1000) + "\n")
	}
	sample("rtdb_query_duration_max_seconds", stats.Query.MaxMs/1000)

	// Compat families (only when the adapter is enabled).
	if s.compat != nil {
		compatStats := s.compatStatsSnapshot()
		sample("rtdb_compat_influx_requests_total", compatStats.Requests)
		sample("rtdb_compat_influx_write_points_total", compatStats.WritePoints)
		sample("rtdb_compat_influx_write_duplicates_total", compatStats.Duplicates)
		sample("rtdb_compat_influx_truncated_points_total", compatStats.TruncatedPoints)
		sample("rtdb_compat_influx_rejected_lines_total", compatStats.RejectedLines)
		sample("rtdb_compat_influx_tags_folded_total", compatStats.TagsFolded)
		sample("rtdb_compat_influx_tags_dropped_total", compatStats.TagsDropped)
		sample("rtdb_compat_influx_influxql_queries_total", compatStats.InfluxQLQueries)
		sample("rtdb_compat_influx_unmapped_metrics_total", compatStats.UnmappedMetrics)
		cardinality := 0
		if compatStats.CardinalityWarn {
			cardinality = 1
		}
		sample("rtdb_compat_influx_cardinality_warn", cardinality)
	}

	writer.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(body.String()))
}

// formatPromValue renders a numeric Prometheus sample (non-finite values keep Go's text form).
func formatPromValue(value any) string {
	switch typed := value.(type) {
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(typed), 'g', -1, 32)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case uint64:
		return strconv.FormatUint(typed, 10)
	case bool:
		if typed {
			return "1"
		}
		return "0"
	default:
		return "0"
	}
}

// handleDocs implements GET /api/docs: the self-contained, configuration-aware HTML reference
// generated by apidocs.go (same page as the Node runtime).
func (s *Server) handleDocs(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(writer, "GET")
		return
	}
	writer.Header().Set("Content-Type", apiDocsContentType)
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(renderAPIDocsPage(s.config)))
}

// handleOpenAPIJSON implements GET /api/docs/openapi.json: the OpenAPI 3.1 document generated from
// the same endpoint table as the HTML page.
func (s *Server) handleOpenAPIJSON(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(writer, "GET")
		return
	}
	document, err := marshalOpenAPI(buildOpenAPIDocument(s.config))
	if err != nil {
		writeError(writer, protocolError("E_INTERNAL", "response serialization failed", http.StatusInternalServerError))
		return
	}
	writer.Header().Set("Content-Type", apiDocsSpecContentType)
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(document)
}
