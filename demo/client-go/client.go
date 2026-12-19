// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// `demo/client-go`: the Go SDK over the Form B HTTP protocol (SDKN-01..12 / SDKG-01..05). Pure
// net/http + standard library, no engine dependency. Two built-in policies mirror the reference:
// retry only for `429 E_RATE_LIMITED` and transport failures (exponential backoff, at most
// maxRetries extra attempts), and writeBatch chunks the input at maxBatchPoints and sends the
// chunks sequentially. Go counterpart of client-node/src/client.ts.

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Option defaults and clamp bounds (identical to the reference).
const (
	defaultTimeoutMs      = 10_000
	minTimeoutMs          = 1_000
	maxTimeoutMs          = 60_000
	defaultMaxRetries     = 3
	maxRetriesLimit       = 3
	defaultMaxBatchPoints = 100_000
	defaultRetryDelayMs   = 200
	retryableStatus       = 429
)

// Options are the client options (aligned with RtdbClientOptions of the reference).
type Options struct {
	// BaseURL is the service base URL (a trailing slash is ignored).
	BaseURL string
	// Token is sent as `Authorization: Bearer <token>` when non-empty.
	Token string
	// TimeoutMs is the per-request timeout (default 10000, clamped to 1000..60000).
	TimeoutMs int
	// MaxRetries are extra attempts for retryable failures (default 3, capped at 3).
	MaxRetries int
	// MaxBatchPoints is the chunk size of a write batch (default 100000).
	MaxBatchPoints int
	// RetryDelayMs is the backoff base; attempt n waits base * 2^n (default 200).
	RetryDelayMs int
}

// Client is the HTTP SDK (safe for concurrent use once constructed).
type Client struct {
	baseURL        string
	token          string
	timeoutMs      int
	maxRetries     int
	maxBatchPoints int
	retryDelayMs   int
	httpClient     *http.Client
}

// New validates the options and builds a client.
func New(options Options) (*Client, error) {
	if strings.TrimSpace(options.BaseURL) == "" {
		return nil, newClientError(CodeInvalidArgument, "Options.BaseURL must be a non-empty string")
	}
	timeoutMs := clampInt(options.TimeoutMs, minTimeoutMs, maxTimeoutMs)
	if options.TimeoutMs == 0 {
		timeoutMs = defaultTimeoutMs
	}
	maxRetries := options.MaxRetries
	if options.MaxRetries == 0 {
		maxRetries = defaultMaxRetries
	}
	if maxRetries > maxRetriesLimit {
		maxRetries = maxRetriesLimit
	}
	if maxRetries < 0 {
		maxRetries = 0
	}
	maxBatchPoints := options.MaxBatchPoints
	if maxBatchPoints <= 0 {
		maxBatchPoints = defaultMaxBatchPoints
	}
	retryDelayMs := options.RetryDelayMs
	if retryDelayMs < 0 {
		retryDelayMs = 0
	}
	if retryDelayMs == 0 && options.RetryDelayMs == 0 {
		retryDelayMs = defaultRetryDelayMs
	}
	return &Client{
		baseURL:        strings.TrimRight(strings.TrimSpace(options.BaseURL), "/"),
		token:          options.Token,
		timeoutMs:      timeoutMs,
		maxRetries:     maxRetries,
		maxBatchPoints: maxBatchPoints,
		retryDelayMs:   retryDelayMs,
		httpClient:     &http.Client{Timeout: time.Duration(timeoutMs) * time.Millisecond},
	}, nil
}

func clampInt(value int, min int, max int) int {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// requireDatabase validates a database name locally (server-side regex mirror).
func requireDatabase(database string) (string, error) {
	if database == "" {
		return "", newClientError(CodeInvalidArgument, "database must be a non-empty string")
	}
	return database, nil
}

// requireMetric validates a metric name locally.
func requireMetric(metric string) (string, error) {
	if metric == "" {
		return "", newClientError(CodeInvalidArgument, "metricName must be a non-empty string")
	}
	return metric, nil
}

// WriteBatchResult reports the sum of accepted points over all chunks.
type WriteBatchResult struct {
	Accepted int
}

// WriteBatch writes points in ordered chunks of maxBatchPoints. A failed chunk aborts the rest and
// propagates the server error; Accepted sums only the chunks that already succeeded.
func (c *Client) WriteBatch(ctx context.Context, database string, points []WritePoint) (WriteBatchResult, error) {
	databaseName, err := requireDatabase(database)
	if err != nil {
		return WriteBatchResult{}, err
	}
	accepted := 0
	for offset := 0; offset < len(points); offset += c.maxBatchPoints {
		end := offset + c.maxBatchPoints
		if end > len(points) {
			end = len(points)
		}
		chunk := points[offset:end]
		bodies := make([]any, 0, len(chunk))
		for _, point := range chunk {
			encoded, err := encodeWritePoint(point)
			if err != nil {
				return WriteBatchResult{Accepted: accepted}, err
			}
			bodies = append(bodies, encoded)
		}
		body, err := c.request(ctx, "POST", "/api/v1/write?db="+url.QueryEscape(databaseName), bodies)
		if err != nil {
			return WriteBatchResult{Accepted: accepted}, err
		}
		record, ok := body.(map[string]any)
		if !ok {
			return WriteBatchResult{Accepted: accepted}, newClientError(CodeTransport, "write response body must be an object")
		}
		value, err := numberToInt64(record["accepted"], "write response accepted")
		if err != nil {
			return WriteBatchResult{Accepted: accepted}, err
		}
		accepted += int(value)
	}
	return WriteBatchResult{Accepted: accepted}, nil
}

// RangeQueryOptions are the range parameters.
type RangeQueryOptions struct {
	Start int64
	End   int64
	Limit int    // 0 = server default
	Order string // "" (default) | "asc" | "desc"
}

// LastQueryOptions are the last-point parameters.
type LastQueryOptions struct {
	Before int64
	// HasBefore distinguishes an explicit 0 from an omitted before.
	HasBefore bool
}

// CountQueryOptions are the count parameters.
type CountQueryOptions struct {
	Start int64
	End   int64
	Exact bool
}

// AggregateQueryOptions are the aggregate parameters (Type: avg|sum|min|max|count|last).
type AggregateQueryOptions struct {
	Start    int64
	End      int64
	Type     string
	WindowMs int64
}

// AtQueryOptions are the queryAt parameters.
type AtQueryOptions struct {
	Timestamps []int64
	Mode       string // "" (default step) | "linear"
}

// QueryRange implements SDKN-03.
func (c *Client) QueryRange(ctx context.Context, database string, metricName string, options RangeQueryOptions) (Series, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return Series{}, err
	}
	metric, err := requireMetric(metricName)
	if err != nil {
		return Series{}, err
	}
	body := map[string]any{"db": dbName, "metricName": metric, "start": options.Start, "end": options.End}
	if options.Limit > 0 {
		body["limit"] = options.Limit
	}
	if options.Order != "" {
		body["order"] = options.Order
	}
	response, err := c.request(ctx, "POST", "/api/v1/query/range", body)
	if err != nil {
		return Series{}, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return Series{}, newClientError(CodeTransport, "query/range response body must be an object")
	}
	seriesRaw, ok := record["series"].(map[string]any)
	if !ok {
		return Series{}, newClientError(CodeTransport, "query/range response is missing the series object")
	}
	return decodeSeries(seriesRaw)
}

// QueryLast implements SDKN-04 (nil when the metric has no point).
func (c *Client) QueryLast(ctx context.Context, database string, metricName string, options LastQueryOptions) (*Point, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return nil, err
	}
	metric, err := requireMetric(metricName)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"db": dbName, "metricName": metric}
	if options.HasBefore {
		body["before"] = options.Before
	}
	response, err := c.request(ctx, "POST", "/api/v1/query/last", body)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/last response body must be an object")
	}
	pointRaw, present := record["point"]
	if !present || pointRaw == nil {
		return nil, nil
	}
	entry, ok := pointRaw.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/last response point must be an object")
	}
	decoded, err := decodePoint(entry)
	if err != nil {
		return nil, err
	}
	return &decoded, nil
}

// QueryLastBatch implements SDKN-05 (order preserved; missing metrics map to nil).
func (c *Client) QueryLastBatch(ctx context.Context, database string, metricNames []string, options LastQueryOptions) (map[string]*Point, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return nil, err
	}
	if len(metricNames) == 0 {
		return nil, newClientError(CodeInvalidArgument, "QueryLastBatch.metricNames must contain at least one metric name")
	}
	body := map[string]any{"db": dbName, "metricNames": metricNames}
	if options.HasBefore {
		body["before"] = options.Before
	}
	response, err := c.request(ctx, "POST", "/api/v1/query/last-batch", body)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/last-batch response body must be an object")
	}
	entries, ok := record["points"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/last-batch response body.points must be an array")
	}
	latest := make(map[string]*Point, len(entries))
	for _, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "query/last-batch response entries must be objects")
		}
		metric, _ := entry["metricName"].(string)
		if entry["point"] == nil {
			latest[metric] = nil
			continue
		}
		pointRaw, ok := entry["point"].(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "query/last-batch response point must be an object")
		}
		decoded, err := decodePoint(pointRaw)
		if err != nil {
			return nil, err
		}
		latest[metric] = &decoded
	}
	return latest, nil
}

// QueryCount implements SDKN-06.
func (c *Client) QueryCount(ctx context.Context, database string, metricName string, options CountQueryOptions) (int, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return 0, err
	}
	metric, err := requireMetric(metricName)
	if err != nil {
		return 0, err
	}
	body := map[string]any{"db": dbName, "metricName": metric, "start": options.Start, "end": options.End, "exact": options.Exact}
	response, err := c.request(ctx, "POST", "/api/v1/query/count", body)
	if err != nil {
		return 0, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return 0, newClientError(CodeTransport, "query/count response body must be an object")
	}
	count, err := numberToInt64(record["count"], "query/count response count")
	if err != nil {
		return 0, err
	}
	return int(count), nil
}

// QueryAggregate implements SDKN-07.
func (c *Client) QueryAggregate(ctx context.Context, database string, metricName string, options AggregateQueryOptions) ([]AggregateWindowResult, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return nil, err
	}
	metric, err := requireMetric(metricName)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"db": dbName, "metricName": metric,
		"start": options.Start, "end": options.End,
		"type": options.Type, "windowMs": options.WindowMs,
	}
	response, err := c.request(ctx, "POST", "/api/v1/query/aggregate", body)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/aggregate response body must be an object")
	}
	windows, ok := record["windows"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/aggregate response is missing the windows array")
	}
	return decodeAggregateWindows(windows)
}

// QueryAt implements SDKN-08.
func (c *Client) QueryAt(ctx context.Context, database string, metricName string, options AtQueryOptions) ([]AtPoint, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return nil, err
	}
	metric, err := requireMetric(metricName)
	if err != nil {
		return nil, err
	}
	if len(options.Timestamps) == 0 {
		return nil, newClientError(CodeInvalidArgument, "QueryAt requires a non-empty timestamps array")
	}
	body := map[string]any{"db": dbName, "metricName": metric, "timestamps": options.Timestamps}
	if options.Mode != "" {
		body["mode"] = options.Mode
	}
	response, err := c.request(ctx, "POST", "/api/v1/query/at", body)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/at response body must be an object")
	}
	points, ok := record["points"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "query/at response is missing the points array")
	}
	return decodeAtPoints(points)
}

// DiskStatus describes the host filesystem usage exposed by the status `disk` block.
type DiskStatus struct {
	Path            string
	TotalBytes      int64
	UsedBytes       int64
	AvailableBytes  int64
	UsedPercent     float64
	WarnPercent     int64
	CriticalPercent int64
	State           string
}

// StatusReport mirrors the GET /api/v1/status report (SDKN-09).
type StatusReport struct {
	UptimeMs  int64
	Databases int
	Metrics   int
	Write     struct {
		PointsPerSec   float64
		Buffered       int64
		Duplicates     int64
		Backfilled     int64
		QualityDropped int64
		TagsIgnored    int64
	}
	Wal struct {
		PendingBytes       int64
		OutstandingBatches int64
		PendingPoints      int64
		LastFsyncMs        int64
	}
	Segments struct {
		OpenFiles  int64
		BytesToday int64
	}
	// Disk is nil when the server reports no disk block (older servers) or cannot measure the path.
	Disk *DiskStatus
	Cpu  struct {
		Percent       float64
		SystemPercent float64
		UserMs        float64
		SystemMs      float64
	}
	Memory struct {
		RssMb         float64
		HeapTotalMb   float64
		HeapUsedMb    float64
		ExternalMb    float64
		SystemTotalMb float64
		SystemPercent float64
		HeapPercent   float64
	}
	Cache struct {
		Blocks       int64
		BlockHitRate float64
		HeapUsedMb   float64
		ExternalMb   float64
	}
	Gc struct {
		Count   int64
		TotalMs float64
		MaxMs   float64
	}
	Query struct {
		Count int64
		P50Ms float64
		P95Ms float64
		P99Ms float64
		MaxMs float64
	}
}

// StatusRaw returns the GET /api/v1/status response body verbatim (used by `rtdbctl status --json`,
// which must be field-identical to the HTTP payload).
func (c *Client) StatusRaw(ctx context.Context) (map[string]any, error) {
	response, err := c.request(ctx, "GET", "/api/v1/status", nil)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "status response body must be an object")
	}
	return record, nil
}

// Status fetches the runtime report.
func (c *Client) Status(ctx context.Context) (StatusReport, error) {
	response, err := c.request(ctx, "GET", "/api/v1/status", nil)
	if err != nil {
		return StatusReport{}, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return StatusReport{}, newClientError(CodeTransport, "status response body must be an object")
	}
	var report StatusReport
	report.UptimeMs, _ = numberToInt64(record["uptimeMs"], "status.uptimeMs")
	var dbCount int64
	dbCount, _ = numberToInt64(record["databases"], "status.databases")
	report.Databases = int(dbCount)
	var metricCount int64
	metricCount, _ = numberToInt64(record["metrics"], "status.metrics")
	report.Metrics = int(metricCount)
	section := func(name string) map[string]any {
		entry, _ := record[name].(map[string]any)
		return entry
	}
	if write := section("write"); write != nil {
		report.Write.PointsPerSec, _ = numberToFloat(write["pointsPerSec"])
		report.Write.Buffered, _ = numberToInt64(write["buffered"], "write.buffered")
		report.Write.Duplicates, _ = numberToInt64(write["duplicates"], "write.duplicates")
		report.Write.Backfilled, _ = numberToInt64(write["backfilled"], "write.backfilled")
		report.Write.QualityDropped, _ = numberToInt64(write["qualityDropped"], "write.qualityDropped")
		report.Write.TagsIgnored, _ = numberToInt64(write["tagsIgnored"], "write.tagsIgnored")
	}
	if wal := section("wal"); wal != nil {
		report.Wal.PendingBytes, _ = numberToInt64(wal["pendingBytes"], "wal.pendingBytes")
		report.Wal.OutstandingBatches, _ = numberToInt64(wal["outstandingBatches"], "wal.outstandingBatches")
		report.Wal.PendingPoints, _ = numberToInt64(wal["pendingPoints"], "wal.pendingPoints")
		report.Wal.LastFsyncMs, _ = numberToInt64(wal["lastFsyncMs"], "wal.lastFsyncMs")
	}
	if segments := section("segments"); segments != nil {
		report.Segments.OpenFiles, _ = numberToInt64(segments["openFiles"], "segments.openFiles")
		report.Segments.BytesToday, _ = numberToInt64(segments["bytesToday"], "segments.bytesToday")
	}
	if disk := section("disk"); disk != nil {
		status := &DiskStatus{}
		status.Path, _ = disk["path"].(string)
		status.TotalBytes, _ = numberToInt64(disk["totalBytes"], "disk.totalBytes")
		status.UsedBytes, _ = numberToInt64(disk["usedBytes"], "disk.usedBytes")
		status.AvailableBytes, _ = numberToInt64(disk["availableBytes"], "disk.availableBytes")
		status.UsedPercent, _ = numberToFloat(disk["usedPercent"])
		status.WarnPercent, _ = numberToInt64(disk["warnPercent"], "disk.warnPercent")
		status.CriticalPercent, _ = numberToInt64(disk["criticalPercent"], "disk.criticalPercent")
		status.State, _ = disk["state"].(string)
		report.Disk = status
	}
	if cpu := section("cpu"); cpu != nil {
		report.Cpu.Percent, _ = numberToFloat(cpu["percent"])
		report.Cpu.SystemPercent, _ = numberToFloat(cpu["systemPercent"])
		report.Cpu.UserMs, _ = numberToFloat(cpu["userMs"])
		report.Cpu.SystemMs, _ = numberToFloat(cpu["systemMs"])
	}
	if memory := section("memory"); memory != nil {
		report.Memory.RssMb, _ = numberToFloat(memory["rssMb"])
		report.Memory.HeapTotalMb, _ = numberToFloat(memory["heapTotalMb"])
		report.Memory.HeapUsedMb, _ = numberToFloat(memory["heapUsedMb"])
		report.Memory.ExternalMb, _ = numberToFloat(memory["externalMb"])
		report.Memory.SystemTotalMb, _ = numberToFloat(memory["systemTotalMb"])
		report.Memory.SystemPercent, _ = numberToFloat(memory["systemPercent"])
		report.Memory.HeapPercent, _ = numberToFloat(memory["heapPercent"])
	}
	if cache := section("cache"); cache != nil {
		report.Cache.Blocks, _ = numberToInt64(cache["blocks"], "cache.blocks")
		report.Cache.BlockHitRate, _ = numberToFloat(cache["blockHitRate"])
		report.Cache.HeapUsedMb, _ = numberToFloat(cache["heapUsedMb"])
		report.Cache.ExternalMb, _ = numberToFloat(cache["externalMb"])
	}
	if gc := section("gc"); gc != nil {
		report.Gc.Count, _ = numberToInt64(gc["count"], "gc.count")
		report.Gc.TotalMs, _ = numberToFloat(gc["totalMs"])
		report.Gc.MaxMs, _ = numberToFloat(gc["maxMs"])
	}
	if query := section("query"); query != nil {
		report.Query.Count, _ = numberToInt64(query["count"], "query.count")
		report.Query.P50Ms, _ = numberToFloat(query["p50Ms"])
		report.Query.P95Ms, _ = numberToFloat(query["p95Ms"])
		report.Query.P99Ms, _ = numberToFloat(query["p99Ms"])
		report.Query.MaxMs, _ = numberToFloat(query["maxMs"])
	}
	return report, nil
}

// ListDatabases implements SDKN-09.
func (c *Client) ListDatabases(ctx context.Context) ([]string, error) {
	response, err := c.request(ctx, "GET", "/api/v1/databases", nil)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "databases response body must be an object")
	}
	names, ok := record["databases"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "databases response is missing the databases array")
	}
	result := make([]string, 0, len(names))
	for _, name := range names {
		result = append(result, fmt.Sprintf("%v", name))
	}
	return result, nil
}

// ListMetrics implements SDKN-09.
func (c *Client) ListMetrics(ctx context.Context, database string) ([]MetricSummary, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return nil, err
	}
	response, err := c.request(ctx, "GET", "/api/v1/metrics/"+url.PathEscape(dbName), nil)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "metrics response body must be an object")
	}
	items, ok := record["metrics"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "metrics response is missing the metrics array")
	}
	summaries := make([]MetricSummary, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "metrics entries must be objects")
		}
		summary := MetricSummary{MetricName: fmt.Sprintf("%v", entry["metricName"])}
		summary.FirstTs, _ = numberToInt64(entry["firstTs"], "metrics.firstTs")
		summary.LastTs, _ = numberToInt64(entry["lastTs"], "metrics.lastTs")
		if entry["valueType"] != nil {
			marker, err := numberToUint8(entry["valueType"], "metrics.valueType")
			if err != nil {
				return nil, err
			}
			summary.ValueType = &marker
		}
		summaries = append(summaries, summary)
	}
	return summaries, nil
}

// ListMetricMetadata returns the per-metric metadata stored in the server's metrics.json.
func (c *Client) ListMetricMetadata(ctx context.Context, database string) ([]MetricMetadata, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return nil, err
	}
	response, err := c.request(ctx, "GET", "/api/v1/metrics/"+url.PathEscape(dbName)+"/metadata", nil)
	if err != nil {
		return nil, err
	}
	return decodeMetricMetadataList(response)
}

// UpdateMetricMetadata merges label / unit / tags for the given metrics into metrics.json.
func (c *Client) UpdateMetricMetadata(
	ctx context.Context,
	database string,
	updates []MetricMetadata,
) ([]MetricMetadata, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(updates))
	for _, update := range updates {
		item := map[string]any{"name": update.Name, "label": update.Label, "unit": update.Unit, "tags": update.Tags}
		items = append(items, item)
	}
	response, err := c.request(ctx, "PUT", "/api/v1/metrics/"+url.PathEscape(dbName)+"/metadata",
		map[string]any{"metrics": items})
	if err != nil {
		return nil, err
	}
	return decodeMetricMetadataList(response)
}

func decodeMetricMetadataList(response any) ([]MetricMetadata, error) {
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "metric metadata response body must be an object")
	}
	items, ok := record["metrics"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "metric metadata response is missing the metrics array")
	}
	result := make([]MetricMetadata, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "metric metadata entries must be objects")
		}
		metadata := MetricMetadata{
			Name:  fmt.Sprintf("%v", entry["name"]),
			Label: fmt.Sprintf("%v", entry["label"]),
			Unit:  fmt.Sprintf("%v", entry["unit"]),
			Tags:  map[string]string{},
		}
		if entry["valueType"] != nil {
			valueType, err := numberToUint8(entry["valueType"], "metrics.valueType")
			if err != nil {
				return nil, err
			}
			metadata.ValueType = &valueType
		}
		if tags, ok := entry["tags"].(map[string]any); ok {
			for key, value := range tags {
				metadata.Tags[key] = fmt.Sprintf("%v", value)
			}
		}
		result = append(result, metadata)
	}
	return result, nil
}

// SetRetention implements SDKN-09.
func (c *Client) SetRetention(ctx context.Context, database string, days int) error {
	dbName, err := requireDatabase(database)
	if err != nil {
		return err
	}
	_, err = c.request(ctx, "PUT", "/api/v1/retention/"+url.PathEscape(dbName), map[string]any{"days": days})
	return err
}

// BackupReport is the result of Backup (SDKN-09).
type BackupReport struct {
	Database        string
	TargetDirectory string
	Files           int
	TotalBytes      int64
	Partial         bool
	Range           *BackupRangeReport
	Days            []int64
}

// BackupRangeReport mirrors the server's `range` object of a range backup.
type BackupRangeReport struct {
	StartDay       int64
	EndDay         int64
	DayCount       int
	StartTimestamp int64
	EndTimestamp   int64
}

// BackupRangeOptions select the day range of a partial backup.
type BackupRangeOptions struct {
	StartDay string
	EndDay   string
}

// Backup implements SDKN-09 (a day range produces a partial backup).
func (c *Client) Backup(ctx context.Context, database string, targetDirectory string, options *BackupRangeOptions) (BackupReport, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return BackupReport{}, err
	}
	if targetDirectory == "" {
		return BackupReport{}, newClientError(CodeInvalidArgument, "Backup.targetDirectory must be a non-empty string")
	}
	body := map[string]any{"targetDir": targetDirectory}
	if options != nil {
		if options.StartDay != "" {
			body["startDay"] = options.StartDay
		}
		if options.EndDay != "" {
			body["endDay"] = options.EndDay
		}
	}
	response, err := c.request(ctx, "POST", "/api/v1/backup/"+url.PathEscape(dbName), body)
	if err != nil {
		return BackupReport{}, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return BackupReport{}, newClientError(CodeTransport, "backup response body must be an object")
	}
	report := BackupReport{Database: dbName}
	if value, ok := record["database"].(string); ok {
		report.Database = value
	}
	if value, ok := record["targetDirectory"].(string); ok {
		report.TargetDirectory = value
	}
	files, _ := numberToInt64(record["files"], "backup.files")
	report.Files = int(files)
	report.TotalBytes, _ = numberToInt64(record["totalBytes"], "backup.totalBytes")
	report.Partial, _ = record["partial"].(bool)
	if rangeRaw, ok := record["range"].(map[string]any); ok {
		startDay, errStart := numberToInt64(rangeRaw["startDay"], "backup.range.startDay")
		endDay, errEnd := numberToInt64(rangeRaw["endDay"], "backup.range.endDay")
		dayCount, errCount := numberToInt64(rangeRaw["dayCount"], "backup.range.dayCount")
		startTs, errStartTs := numberToInt64(rangeRaw["startTimestamp"], "backup.range.startTimestamp")
		endTs, errEndTs := numberToInt64(rangeRaw["endTimestamp"], "backup.range.endTimestamp")
		if errStart == nil && errEnd == nil && errCount == nil && errStartTs == nil && errEndTs == nil {
			report.Range = &BackupRangeReport{
				StartDay:       startDay,
				EndDay:         endDay,
				DayCount:       int(dayCount),
				StartTimestamp: startTs,
				EndTimestamp:   endTs,
			}
		}
	}
	if days, ok := record["days"].([]any); ok {
		for _, day := range days {
			value, err := numberToInt64(day, "backup.days")
			if err == nil {
				report.Days = append(report.Days, value)
			}
		}
	}
	return report, nil
}

// UserInfo is one user as returned by the admin API (SDKN-10).
type UserInfo struct {
	Username  string
	Role      string
	Enabled   bool
	CreatedAt int64
	UpdatedAt int64
}

// CreateUserRequest carries the create-user fields.
type CreateUserRequest struct {
	Username string
	Password string
	Role     string
	Enabled  *bool
}

// UpdateUserRequest carries the partial user patch.
type UpdateUserRequest struct {
	Role        string
	Password    string
	Enabled     *bool
	HasRole     bool
	HasPassword bool
}

// ListUsers implements SDKN-10.
func (c *Client) ListUsers(ctx context.Context) ([]UserInfo, error) {
	response, err := c.request(ctx, "GET", "/api/v1/admin/users", nil)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "admin/users response body must be an object")
	}
	items, ok := record["users"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "admin/users response is missing the users array")
	}
	users := make([]UserInfo, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "admin/users entries must be objects")
		}
		users = append(users, readUserInfo(entry))
	}
	return users, nil
}

// readUserInfo maps one wire user.
func readUserInfo(entry map[string]any) UserInfo {
	info := UserInfo{Username: fmt.Sprintf("%v", entry["username"]), Role: fmt.Sprintf("%v", entry["role"])}
	info.Enabled, _ = entry["enabled"].(bool)
	info.CreatedAt, _ = numberToInt64(entry["createdAt"], "user.createdAt")
	info.UpdatedAt, _ = numberToInt64(entry["updatedAt"], "user.updatedAt")
	return info
}

// CreateUser implements SDKN-10.
func (c *Client) CreateUser(ctx context.Context, input CreateUserRequest) (UserInfo, error) {
	body := map[string]any{"username": input.Username, "password": input.Password}
	if input.Role != "" {
		body["role"] = input.Role
	}
	if input.Enabled != nil {
		body["enabled"] = *input.Enabled
	}
	response, err := c.request(ctx, "POST", "/api/v1/admin/users", body)
	if err != nil {
		return UserInfo{}, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return UserInfo{}, newClientError(CodeTransport, "admin/users create response body must be an object")
	}
	user, ok := record["user"].(map[string]any)
	if !ok {
		return UserInfo{}, newClientError(CodeTransport, "admin/users create response is missing the user object")
	}
	return readUserInfo(user), nil
}

// UpdateUser implements SDKN-10.
func (c *Client) UpdateUser(ctx context.Context, username string, patch UpdateUserRequest) (UserInfo, error) {
	name, err := requireUserName(username)
	if err != nil {
		return UserInfo{}, err
	}
	body := map[string]any{}
	if patch.HasRole {
		body["role"] = patch.Role
	}
	if patch.HasPassword {
		body["password"] = patch.Password
	}
	if patch.Enabled != nil {
		body["enabled"] = *patch.Enabled
	}
	response, err := c.request(ctx, "PUT", "/api/v1/admin/users/"+url.PathEscape(name), body)
	if err != nil {
		return UserInfo{}, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return UserInfo{}, newClientError(CodeTransport, "admin/users update response body must be an object")
	}
	user, ok := record["user"].(map[string]any)
	if !ok {
		return UserInfo{}, newClientError(CodeTransport, "admin/users update response is missing the user object")
	}
	return readUserInfo(user), nil
}

// RemoveUser implements SDKN-10.
func (c *Client) RemoveUser(ctx context.Context, username string) error {
	name, err := requireUserName(username)
	if err != nil {
		return err
	}
	_, err = c.request(ctx, "DELETE", "/api/v1/admin/users/"+url.PathEscape(name), nil)
	return err
}

// requireUserName validates a user name locally.
func requireUserName(username string) (string, error) {
	if username == "" {
		return "", newClientError(CodeInvalidArgument, "username must be a non-empty string")
	}
	return username, nil
}

// TokenInfo is one API token as returned by the admin endpoints (SDKN-11).
type TokenInfo struct {
	TokenID   string
	User      string
	Role      string
	Label     string
	CreatedAt int64
	ExpiresAt *int64
	RevokedAt *int64
}

// IssueTokenRequest carries the issue-token fields.
type IssueTokenRequest struct {
	User   string
	Role   string
	Label  string
	TTLMs  int64
	HasTTL bool
}

// IssuedTokenResult is the issueToken result (the plaintext appears only here).
type IssuedTokenResult struct {
	Token       string
	TokenRecord TokenInfo
}

// IssueToken implements SDKN-11.
func (c *Client) IssueToken(ctx context.Context, input IssueTokenRequest) (IssuedTokenResult, error) {
	body := map[string]any{"user": input.User}
	if input.Role != "" {
		body["role"] = input.Role
	}
	if input.Label != "" {
		body["label"] = input.Label
	}
	if input.HasTTL {
		body["ttlMs"] = input.TTLMs
	}
	response, err := c.request(ctx, "POST", "/api/v1/admin/tokens", body)
	if err != nil {
		return IssuedTokenResult{}, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return IssuedTokenResult{}, newClientError(CodeTransport, "admin/tokens issue response body must be an object")
	}
	token, _ := record["token"].(string)
	if token == "" {
		return IssuedTokenResult{}, newClientError(CodeTransport, "admin/tokens issue response is missing the plaintext token")
	}
	tokenRecord, ok := record["tokenRecord"].(map[string]any)
	if !ok {
		return IssuedTokenResult{}, newClientError(CodeTransport, "admin/tokens issue response is missing the tokenRecord")
	}
	return IssuedTokenResult{Token: token, TokenRecord: readTokenInfo(tokenRecord)}, nil
}

// ListTokens implements SDKN-11.
func (c *Client) ListTokens(ctx context.Context) ([]TokenInfo, error) {
	response, err := c.request(ctx, "GET", "/api/v1/admin/tokens", nil)
	if err != nil {
		return nil, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return nil, newClientError(CodeTransport, "admin/tokens response body must be an object")
	}
	items, ok := record["tokens"].([]any)
	if !ok {
		return nil, newClientError(CodeTransport, "admin/tokens response is missing the tokens array")
	}
	tokens := make([]TokenInfo, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, newClientError(CodeTransport, "admin/tokens entries must be objects")
		}
		tokens = append(tokens, readTokenInfo(entry))
	}
	return tokens, nil
}

// RevokeToken implements SDKN-11.
func (c *Client) RevokeToken(ctx context.Context, tokenID string) error {
	if tokenID == "" {
		return newClientError(CodeInvalidArgument, "tokenId must be a non-empty string")
	}
	_, err := c.request(ctx, "DELETE", "/api/v1/admin/tokens/"+url.PathEscape(tokenID), nil)
	return err
}

// readTokenInfo maps one wire token.
func readTokenInfo(entry map[string]any) TokenInfo {
	info := TokenInfo{
		TokenID: fmt.Sprintf("%v", entry["tokenId"]),
		User:    fmt.Sprintf("%v", entry["user"]),
		Role:    fmt.Sprintf("%v", entry["role"]),
		Label:   fmt.Sprintf("%v", entry["label"]),
	}
	info.CreatedAt, _ = numberToInt64(entry["createdAt"], "token.createdAt")
	if entry["expiresAt"] != nil {
		if value, err := numberToInt64(entry["expiresAt"], "token.expiresAt"); err == nil {
			info.ExpiresAt = &value
		}
	}
	if entry["revokedAt"] != nil {
		if value, err := numberToInt64(entry["revokedAt"], "token.revokedAt"); err == nil {
			info.RevokedAt = &value
		}
	}
	return info
}

// request sends one request with retry (429 / transport failures back off exponentially).
func (c *Client) request(ctx context.Context, method string, path string, body any) (any, error) {
	var payload []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, newClientError(CodeInvalidArgument, "request serialization failed: %v", err)
		}
		payload = encoded
	}
	var lastError error
	for attempt := 0; ; attempt++ {
		response, err := c.attempt(ctx, method, path, payload)
		if err == nil {
			return response, nil
		}
		lastError = err
		retryable := false
		if clientErr, ok := err.(*ClientError); ok {
			retryable = clientErr.Status == retryableStatus || clientErr.Status == 0
		}
		if !retryable || attempt >= c.maxRetries {
			return nil, lastError
		}
		delay := time.Duration(math.Min(
			float64(c.retryDelayMs)*math.Pow(2, float64(attempt)),
			float64(30_000))) * time.Millisecond
		select {
		case <-ctx.Done():
			return nil, timeoutError(ctx.Err())
		case <-time.After(delay):
		}
	}
}

// attempt performs exactly one HTTP round trip.
func (c *Client) attempt(ctx context.Context, method string, path string, payload []byte) (any, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return nil, newClientError(CodeInvalidArgument, "request build failed: %v", err)
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, timeoutError(err)
		}
		return nil, transportError(err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64*1024*1024))
	if err != nil {
		return nil, transportError(err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, parseServerError(response.StatusCode, raw)
	}
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, newClientError(CodeTransport, "response body is not valid JSON: %v", err)
	}
	return decoded, nil
}

// parseServerError maps a non-2xx body to a ClientError.
func parseServerError(status int, raw []byte) error {
	var body struct {
		Error   string `json:"error"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Details []any  `json:"details"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return serverError(status, "E_INTERNAL", "unparsable error body: "+string(raw), nil)
	}
	code := body.Error
	if code == "" {
		code = body.Code
	}
	if code == "" {
		code = "E_INTERNAL"
	}
	message := body.Message
	if message == "" {
		message = "HTTP " + strconv.Itoa(status)
	}
	return serverError(status, code, message, body.Details)
}

// numberToFloat converts a JSON number to float64.
func numberToFloat(value any) (float64, error) {
	switch typed := value.(type) {
	case float64:
		return typed, nil
	case json.Number:
		return typed.Float64()
	case nil:
		return 0, nil
	default:
		return 0, newClientError(CodeTransport, "value must be a number")
	}
}
