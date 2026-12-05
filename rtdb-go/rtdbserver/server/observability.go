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
	"sort"
	"strconv"
	"strings"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/compat"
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
		"write": map[string]any{
			"pointsPerSec":   stats.Write.PointsPerSecond,
			"buffered":       stats.Write.BufferedPoints,
			"duplicates":     stats.Write.DuplicatePoints,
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
		"cpu": s.cpuSnapshot(),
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

// cpuSnapshot returns the process CPU figures. The Go runtime does not expose process CPU time
// portably; the counters stay zero until G1c adds a platform sampler (documented deviation).
func (s *Server) cpuSnapshot() map[string]any {
	return map[string]any{
		"percent":       0,
		"systemPercent": 0,
		"userMs":        0,
		"systemMs":      0,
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
	sample := func(name string, help string, kind string, value any) {
		body.WriteString("# HELP " + name + " " + help + "\n")
		body.WriteString("# TYPE " + name + " " + kind + "\n")
		body.WriteString(name + " " + formatPromValue(value) + "\n")
	}

	sample("rtdb_uptime_seconds", "Engine uptime in seconds.", "gauge", uptimeSeconds)
	sample("rtdb_databases", "Number of databases under the data root.", "gauge", stats.Databases)
	sample("rtdb_metrics", "Number of metrics across all databases.", "gauge", stats.Metrics)
	sample("rtdb_write_points_per_second", "Session average accepted points per second.", "gauge", stats.Write.PointsPerSecond)
	sample("rtdb_write_buffered_points", "Points accepted but not yet encoded into a block.", "gauge", stats.Write.BufferedPoints)
	sample("rtdb_write_duplicate_points_total", "Duplicate points discarded this session.", "counter", stats.Write.DuplicatePoints)
	sample("rtdb_write_quality_dropped_total", "Points dropped by the quality store policy.", "counter", stats.Write.QualityDropped)
	sample("rtdb_write_tags_ignored_total", "Tag-like fields dropped by the native line parser.", "counter", s.tagsIgnoredTotal())
	sample("rtdb_wal_pending_bytes", "WAL bytes not yet fsynced into segments.", "gauge", stats.WAL.PendingBytes)
	sample("rtdb_wal_outstanding_batches", "WAL batches awaiting the durability safe point.", "gauge", stats.WAL.OutstandingBatches)
	sample("rtdb_wal_pending_points", "WAL points awaiting the durability safe point.", "gauge", stats.WAL.PendingPoints)
	if stats.WAL.LastFsyncMs > 0 {
		sample("rtdb_wal_last_fsync_timestamp_seconds", "Timestamp of the last WAL fsync.", "gauge", float64(stats.WAL.LastFsyncMs)/1000)
	} else {
		sample("rtdb_wal_last_fsync_timestamp_seconds", "Timestamp of the last WAL fsync.", "gauge", 0)
	}
	sample("rtdb_segments_bytes_today", "Bytes written into today's segments.", "gauge", stats.SegmentsBytesToday)
	sample("rtdb_process_cpu_percent", "Process CPU usage (platform sampler pending).", "gauge", 0)
	sample("rtdb_process_resident_memory_bytes", "Process resident memory.", "gauge", uint64(memory.rssMb*1_000_000))
	sample("rtdb_process_heap_total_bytes", "Total heap reserved by the runtime.", "gauge", uint64(memory.heapTotalMb*1_000_000))
	sample("rtdb_process_heap_used_bytes", "Heap bytes currently in use.", "gauge", uint64(memory.heapUsedMb*1_000_000))
	sample("rtdb_process_external_bytes", "Non-heap memory outside the Go heap.", "gauge", uint64(memory.externalMb*1_000_000))
	sample("rtdb_gc_count_total", "Number of GC cycles this session.", "counter", gc["count"])
	sample("rtdb_gc_pause_total_seconds", "Total GC pause time in seconds.", "counter", gc["totalMs"].(float64)/1000)
	sample("rtdb_gc_pause_max_seconds", "Longest GC pause in seconds.", "gauge", gc["maxMs"].(float64)/1000)
	sample("rtdb_query_count_total", "Successful query calls this session.", "counter", stats.Query.Count)
	// Latency quantiles carry the quantile label (0.0.4 exposition).
	for _, quantile := range []struct {
		label string
		value float64
	}{{"0.5", stats.Query.P50Ms}, {"0.95", stats.Query.P95Ms}, {"0.99", stats.Query.P99Ms}} {
		body.WriteString("# HELP rtdb_query_duration_seconds Query latency in seconds.\n")
		body.WriteString("# TYPE rtdb_query_duration_seconds summary\n")
		body.WriteString("rtdb_query_duration_seconds{quantile=\"" + quantile.label + "\"} " +
			formatPromValue(quantile.value/1000) + "\n")
	}
	sample("rtdb_query_duration_max_seconds", "Longest query this session.", "gauge", stats.Query.MaxMs/1000)

	// Compat families (only when the adapter is enabled).
	if s.compat != nil {
		compatStats := s.compatStatsSnapshot()
		sample("rtdb_compat_influx_requests_total", "Compat surface requests.", "counter", compatStats.Requests)
		sample("rtdb_compat_influx_write_points_total", "Points accepted through the compat write pipeline.", "counter", compatStats.WritePoints)
		sample("rtdb_compat_influx_write_duplicates_total", "Duplicates through the compat write pipeline.", "counter", compatStats.Duplicates)
		sample("rtdb_compat_influx_truncated_points_total", "Same-millisecond points merged by the compat pipeline.", "counter", compatStats.TruncatedPoints)
		sample("rtdb_compat_influx_rejected_lines_total", "Compat line protocol lines rejected.", "counter", compatStats.RejectedLines)
		sample("rtdb_compat_influx_tags_folded_total", "Tag pairs folded into metric names.", "counter", compatStats.TagsFolded)
		sample("rtdb_compat_influx_tags_dropped_total", "Tag pairs dropped by tagFolding=ignore.", "counter", compatStats.TagsDropped)
		sample("rtdb_compat_influx_influxql_queries_total", "InfluxQL queries executed.", "counter", compatStats.InfluxQLQueries)
		sample("rtdb_compat_influx_unmapped_metrics_total", "Metrics invisible to InfluxQL (unfold failed).", "counter", compatStats.UnmappedMetrics)
		cardinality := 0
		if compatStats.CardinalityWarn {
			cardinality = 1
		}
		sample("rtdb_compat_influx_cardinality_warn", "Cardinality warning flag (currently always 0).", "gauge", cardinality)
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

// handleDocs implements GET /api/docs (minimal reference page; OBS-05 partial).
func (s *Server) handleDocs(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(writer, "GET")
		return
	}
	families := []string{
		"GET /healthz, /health, /ping, /metrics, /api/v1/status (exempt)",
		"GET /api/v1/databases, GET /api/v1/databases/:db, GET /api/v1/metrics/:db",
		"POST /api/v1/write (JSON batch or Line Protocol)",
		"POST /api/v1/query/range|last|last-batch|count|aggregate|at",
		"PUT /api/v1/retention/:db, POST /api/v1/backup/:db",
		"POST /api/v1/auth/login, GET /api/v1/auth/session, POST /api/v1/auth/logout",
		"GET|POST /api/v1/admin/users, PUT|DELETE /api/v1/admin/users/:username",
		"GET|POST /api/v1/admin/tokens, DELETE /api/v1/admin/tokens/:tokenId",
	}
	sort.Strings(families)
	var page strings.Builder
	page.WriteString("<!DOCTYPE html><html><head><meta charset=\"utf-8\">")
	page.WriteString("<title>ss-rtdb API reference</title></head><body>")
	page.WriteString("<h1>ss-rtdb " + serverVersion + " API</h1><ul>")
	for _, family := range families {
		page.WriteString("<li>" + family + "</li>")
	}
	page.WriteString("</ul></body></html>")
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(page.String()))
}

// handleOpenAPIJSON serves the machine-readable contract (OBS-06: served from the repository
// spec copy when present; the Go runtime cannot embed the generated artifact yet).
func (s *Server) handleOpenAPIJSON(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		methodNotAllowed(writer, "GET")
		return
	}
	writeError(writer, protocolError("E_NOT_FOUND",
		"The OpenAPI document is served by the Node reference runtime; the Go runtime has not embedded it yet", 404))
}
