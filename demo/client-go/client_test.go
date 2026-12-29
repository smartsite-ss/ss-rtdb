// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// HTTP-level tests of the Go SDK against stub servers (net/http/httptest): write sharding, i64 wire
// encoding, 429 exponential backoff, server error mapping and query decoding.

package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// stubServer builds a client bound to a stub handler and returns both.
func stubServer(t *testing.T, handler http.HandlerFunc, options Options) (*Client, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	if options.BaseURL == "" {
		options.BaseURL = server.URL
	}
	client, err := New(options)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	return client, server
}

func TestNewRejectsEmptyBaseURL(t *testing.T) {
	_, err := New(Options{BaseURL: "   "})
	if err == nil {
		t.Fatal("New() with empty BaseURL must fail")
	}
	if !IsClientError(err) || err.(*ClientError).Code != CodeInvalidArgument {
		t.Fatalf("expected E_CLIENT_INVALID_ARGUMENT, got %v", err)
	}
}

func TestNewClampsOptions(t *testing.T) {
	client, err := New(Options{BaseURL: "http://127.0.0.1:1/", TimeoutMs: 1, MaxRetries: 99, MaxBatchPoints: -5, RetryDelayMs: -1})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if client.timeoutMs != minTimeoutMs {
		t.Fatalf("timeout clamp: got %d, want %d", client.timeoutMs, minTimeoutMs)
	}
	if client.maxRetries != maxRetriesLimit {
		t.Fatalf("maxRetries clamp: got %d, want %d", client.maxRetries, maxRetriesLimit)
	}
	if client.maxBatchPoints != defaultMaxBatchPoints {
		t.Fatalf("maxBatchPoints default: got %d", client.maxBatchPoints)
	}
	if client.retryDelayMs != 0 {
		t.Fatalf("negative retryDelayMs must clamp to 0, got %d", client.retryDelayMs)
	}
}

func TestWriteBatchEncodesInt64AsStringWithVt(t *testing.T) {
	var captured map[string]any
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/api/v1/write") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
			t.Errorf("Authorization header: got %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type header: got %q", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var points []map[string]any
		if err := json.Unmarshal(raw, &points); err != nil {
			t.Fatalf("body is not a point array: %v", err)
		}
		captured = points[0]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accepted":1,"duplicates":0}`))
	}, Options{Token: "tok-1"})

	result, err := client.WriteBatch(context.Background(), "demo", []WritePoint{
		{Metric: "m.i64", Timestamp: 1000, Value: int64(42)},
	})
	if err != nil {
		t.Fatalf("WriteBatch failed: %v", err)
	}
	if result.Accepted != 1 {
		t.Fatalf("accepted: got %d, want 1", result.Accepted)
	}
	if captured["value"] != "42" {
		t.Fatalf("i64 value must be a decimal string, got %v (%T)", captured["value"], captured["value"])
	}
	if got := captured["vt"]; got != float64(VtInt64) {
		t.Fatalf("vt marker: got %v, want 2", got)
	}
}

func TestWriteBatchShardsAndSumsAccepted(t *testing.T) {
	var requestCount atomic.Int64
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		n := requestCount.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var points []map[string]any
		if err := json.Unmarshal(raw, &points); err != nil {
			t.Fatalf("chunk body is not a point array: %v", err)
		}
		want := 2
		if n == 3 {
			want = 1
		}
		if len(points) != want {
			t.Errorf("chunk %d size: got %d, want %d", n, len(points), want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accepted":2}`))
	}, Options{MaxBatchPoints: 2})

	points := make([]WritePoint, 5)
	for i := range points {
		points[i] = WritePoint{Metric: "m.f", Timestamp: int64(i), Value: float64(i)}
	}
	result, err := client.WriteBatch(context.Background(), "demo", points)
	if err != nil {
		t.Fatalf("WriteBatch failed: %v", err)
	}
	if result.Accepted != 6 {
		t.Fatalf("accepted sum: got %d, want 6", result.Accepted)
	}
	if got := requestCount.Load(); got != 3 {
		t.Fatalf("chunk requests: got %d, want 3", got)
	}
}

func TestWriteBatchRejectsInvalidPointBeforeSending(t *testing.T) {
	var requestCount atomic.Int64
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		_, _ = w.Write([]byte(`{"accepted":1}`))
	}, Options{})

	_, err := client.WriteBatch(context.Background(), "demo", []WritePoint{
		{Metric: "ok", Timestamp: 1, Value: 1.5},
		{Metric: "", Timestamp: 2, Value: 2.5},
	})
	if err == nil {
		t.Fatal("empty metric name must fail locally")
	}
	if got := requestCount.Load(); got != 0 {
		t.Fatalf("no request must be sent on local validation failure, got %d", got)
	}
}

func TestWriteBatchAbortsOnServerErrorAndReportsPartial(t *testing.T) {
	var requestCount atomic.Int64
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		if requestCount.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"E_TYPE_MISMATCH","message":"value type locked"}`))
			return
		}
		t.Error("second chunk must not be sent after a failed chunk")
		_, _ = w.Write([]byte(`{"accepted":2}`))
	}, Options{MaxBatchPoints: 2, MaxRetries: 0, RetryDelayMs: 0})

	points := []WritePoint{
		{Metric: "a", Timestamp: 1, Value: 1.0},
		{Metric: "a", Timestamp: 2, Value: 2.0},
		{Metric: "a", Timestamp: 3, Value: 3.0},
	}
	result, err := client.WriteBatch(context.Background(), "demo", points)
	if err == nil {
		t.Fatal("server error must propagate")
	}
	if result.Accepted != 0 {
		t.Fatalf("accepted after failed first chunk: got %d, want 0", result.Accepted)
	}
	clientErr, ok := err.(*ClientError)
	if !ok {
		t.Fatalf("error type: got %T", err)
	}
	if clientErr.Status != http.StatusConflict || clientErr.Code != "E_TYPE_MISMATCH" {
		t.Fatalf("error mapping: got %d %s", clientErr.Status, clientErr.Code)
	}
}

func TestRetryOn429WithExponentialBackoff(t *testing.T) {
	var requestCount atomic.Int64
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if requestCount.Add(1) <= 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"E_RATE_LIMITED","message":"slow down"}`))
			return
		}
		_, _ = w.Write([]byte(`{"accepted":1}`))
	}, Options{RetryDelayMs: 1, MaxRetries: 3})

	result, err := client.WriteBatch(context.Background(), "demo", []WritePoint{
		{Metric: "m", Timestamp: 1, Value: true},
	})
	if err != nil {
		t.Fatalf("WriteBatch with retries failed: %v", err)
	}
	if result.Accepted != 1 {
		t.Fatalf("accepted: got %d", result.Accepted)
	}
	if got := requestCount.Load(); got != 3 {
		t.Fatalf("attempts after two 429s: got %d, want 3", got)
	}
}

func TestNoRetryOnNonRetryableStatus(t *testing.T) {
	var requestCount atomic.Int64
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"E_AUTH","message":"bad token","details":["hint"]}`))
	}, Options{})

	_, err := client.ListDatabases(context.Background())
	if err == nil {
		t.Fatal("401 must fail")
	}
	clientErr := err.(*ClientError)
	if clientErr.Status != http.StatusUnauthorized || clientErr.Code != "E_AUTH" {
		t.Fatalf("error mapping: got %d %s", clientErr.Status, clientErr.Code)
	}
	if len(clientErr.Details) != 1 || clientErr.Details[0] != "hint" {
		t.Fatalf("details passthrough: got %v", clientErr.Details)
	}
	if got := requestCount.Load(); got != 1 {
		t.Fatalf("401 must not retry, got %d attempts", got)
	}
}

func TestTransportFailureRetriesThenReportsCodeTransport(t *testing.T) {
	client, err := New(Options{BaseURL: "http://127.0.0.1:1", MaxRetries: 2, RetryDelayMs: 1})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	_, err = client.Status(context.Background())
	if err == nil {
		t.Fatal("closed endpoint must fail")
	}
	clientErr, ok := err.(*ClientError)
	if !ok || clientErr.Status != 0 || clientErr.Code != CodeTransport {
		t.Fatalf("transport error mapping: got %#v", err)
	}
}

func TestQueryRangeDecodesSeries(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query/range" {
			t.Errorf("path: got %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("body: %v", err)
		}
		if body["limit"] != float64(10) || body["order"] != "desc" {
			t.Fatalf("options not forwarded: %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"series":{"metricName":"m.i64","points":[` +
			`{"t":1000,"v":"42","vt":2,"quality":0},` +
			`{"t":2000,"v":1.5,"vt":1,"quality":0}` +
			`],"received":{"min":1000,"max":2000}}}`))
	}, Options{})

	series, err := client.QueryRange(context.Background(), "demo", "m.i64", RangeQueryOptions{Start: 0, End: 5000, Limit: 10, Order: "desc"})
	if err != nil {
		t.Fatalf("QueryRange failed: %v", err)
	}
	if series.MetricName != "m.i64" || len(series.Points) != 2 {
		t.Fatalf("series shape: %+v", series)
	}
	if v, ok := series.Points[0].Value.(int64); !ok || v != 42 {
		t.Fatalf("i64 decode: got %v (%T)", series.Points[0].Value, series.Points[0].Value)
	}
	if series.Points[1].Value != 1.5 {
		t.Fatalf("f64 decode: got %v", series.Points[1].Value)
	}
	if series.Received == nil || series.Received.Min != 1000 || series.Received.Max != 2000 {
		t.Fatalf("received window: %+v", series.Received)
	}
}

func TestQueryLastReturnsNilForMissingPoint(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"point":null}`))
	}, Options{})

	point, err := client.QueryLast(context.Background(), "demo", "m", LastQueryOptions{})
	if err != nil {
		t.Fatalf("QueryLast failed: %v", err)
	}
	if point != nil {
		t.Fatalf("missing point must decode to nil, got %+v", point)
	}
}

func TestQueryLastBatchMapsMissingMetricsToNil(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"points":[` +
			`{"metricName":"m.a","point":{"t":1,"v":"7","vt":2}},` +
			`{"metricName":"m.b","point":null}` +
			`]}`))
	}, Options{})

	latest, err := client.QueryLastBatch(context.Background(), "demo", []string{"m.a", "m.b"}, LastQueryOptions{})
	if err != nil {
		t.Fatalf("QueryLastBatch failed: %v", err)
	}
	if len(latest) != 2 {
		t.Fatalf("map size: got %d, want 2", len(latest))
	}
	if latest["m.a"] == nil || latest["m.a"].Value.(int64) != 7 {
		t.Fatalf("m.a decode: %+v", latest["m.a"])
	}
	if point, ok := latest["m.b"]; !ok || point != nil {
		t.Fatalf("m.b must map to an explicit nil, got %v (%T)", latest["m.b"], latest["m.b"])
	}
}

func TestQueryLastBatchRejectsEmptyMetricList(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("no request must be sent")
	}, Options{})

	_, err := client.QueryLastBatch(context.Background(), "demo", nil, LastQueryOptions{})
	if err == nil || !IsClientError(err) {
		t.Fatalf("empty metric list must fail locally, got %v", err)
	}
}

func TestQueryCountAndAggregate(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query/count":
			_, _ = w.Write([]byte(`{"count":123,"approx":false}`))
		case "/api/v1/query/aggregate":
			_, _ = w.Write([]byte(`{"windows":[{"start":0,"end":1000,"v":2.5,"vt":1,"count":4}]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}, Options{})

	count, err := client.QueryCount(context.Background(), "demo", "m", CountQueryOptions{Start: 0, End: 1000, Exact: true})
	if err != nil || count != 123 {
		t.Fatalf("QueryCount: %v %d", err, count)
	}
	windows, err := client.QueryAggregate(context.Background(), "demo", "m", AggregateQueryOptions{Start: 0, End: 1000, Type: "avg", WindowMs: 1000})
	if err != nil {
		t.Fatalf("QueryAggregate failed: %v", err)
	}
	if len(windows) != 1 || windows[0].Value != 2.5 || windows[0].Count != 4 {
		t.Fatalf("windows decode: %+v", windows)
	}
}

func TestQueryAtDecodesRows(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("body: %v", err)
		}
		if body["mode"] != "linear" || len(body["timestamps"].([]any)) != 2 {
			t.Fatalf("options not forwarded: %v", body)
		}
		_, _ = w.Write([]byte(`{"points":[` +
			`{"t":1000,"v":"9","vt":2,"state":"exact"},` +
			`{"t":1500,"v":2.25,"vt":1,"q":32,"state":"interpolated"}` +
			`]}`))
	}, Options{})

	rows, err := client.QueryAt(context.Background(), "demo", "m", AtQueryOptions{Timestamps: []int64{1000, 1500}, Mode: "linear"})
	if err != nil {
		t.Fatalf("QueryAt failed: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	if rows[0].State != "exact" || rows[0].Value.(int64) != 9 || rows[0].Quality != 0 {
		t.Fatalf("row 0: %+v", rows[0])
	}
	if rows[1].State != "interpolated" || rows[1].Value != 2.25 || rows[1].Quality != 0x20 {
		t.Fatalf("row 1: %+v", rows[1])
	}
}

func TestWriteSnapshotSendsOneBatchWithSharedTimestamp(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/write" || r.URL.Query().Get("db") != "demo" {
			t.Errorf("unexpected request %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		raw, _ := io.ReadAll(r.Body)
		var points []map[string]any
		if err := json.Unmarshal(raw, &points); err != nil {
			t.Fatalf("body: %v", err)
		}
		if len(points) != 2 {
			t.Fatalf("points: %v", points)
		}
		// Fields are sent in sorted metric order with the shared timestamp.
		if points[0]["metricName"] != "a" || points[1]["metricName"] != "b" {
			t.Fatalf("metric order: %v", points)
		}
		if points[0]["timestamp"] != float64(1000) || points[1]["timestamp"] != float64(1000) {
			t.Fatalf("shared timestamp: %v", points)
		}
		_, _ = w.Write([]byte(`{"accepted":2,"duplicates":0}`))
	}, Options{})

	result, err := client.WriteSnapshot(context.Background(), "demo", 1000, map[string]any{"b": 2.5, "a": int64(1)})
	if err != nil {
		t.Fatalf("WriteSnapshot failed: %v", err)
	}
	if result.Accepted != 2 {
		t.Fatalf("Accepted: got %d, want 2", result.Accepted)
	}
}

func TestWriteSnapshotRejectsInvalidArgumentsLocally(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("no request must be sent for local validation failures")
	}, Options{})

	if _, err := client.WriteSnapshot(context.Background(), "demo", 1000, nil); err == nil || !IsClientError(err) {
		t.Fatalf("empty fields must fail locally, got %v", err)
	}
}

func TestQueryBatchDecodesRangeAndCountGroups(t *testing.T) {
	requests := 0
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/v1/query/batch" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("body: %v", err)
		}
		if body["db"] != "demo" || body["op"] != "range" {
			t.Fatalf("request not forwarded: %v", body)
		}
		filter, ok := body["tagFilter"].(map[string]any)
		if !ok || filter["site"] != "A" {
			t.Fatalf("tagFilter not forwarded: %v", body)
		}
		_, _ = w.Write([]byte(`{"op":"range","groups":[{"tags":{"site":"A"},"results":[` +
			`{"metricName":"m.a","series":{"metricName":"m.a","points":[{"t":1000,"v":1.5,"vt":1}]}}` +
			`]}],"missing":["ghost"]}`))
	}, Options{})

	start, end := int64(0), int64(2000)
	response, err := client.QueryBatch(context.Background(), "demo", BatchQueryRequest{
		Op:        "range",
		TagFilter: map[string]string{"site": "A"},
		GroupBy:   "site",
		Start:     &start,
		End:       &end,
	})
	if err != nil {
		t.Fatalf("QueryBatch failed: %v", err)
	}
	if requests != 1 {
		t.Fatalf("requests: got %d, want 1", requests)
	}
	if response.Op != "range" || len(response.Groups) != 1 {
		t.Fatalf("response: %+v", response)
	}
	if response.Groups[0].Tags["site"] != "A" {
		t.Fatalf("group tags: %+v", response.Groups[0].Tags)
	}
	result := response.Groups[0].Results[0]
	if result.MetricName != "m.a" || result.Series == nil || result.Series.Points[0].Value != 1.5 {
		t.Fatalf("metric result: %+v", result)
	}
	if len(response.Missing) != 1 || response.Missing[0] != "ghost" {
		t.Fatalf("missing: %+v", response.Missing)
	}

	// The count primitive decodes into Count while leaving other fields zero-valued.
	countClient, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"op":"count","groups":[{"tags":{},"results":[{"metricName":"m.a","count":3}]}],"missing":[]}`))
	}, Options{})
	counted, err := countClient.QueryBatch(context.Background(), "demo", BatchQueryRequest{
		Op:          "count",
		MetricNames: []string{"m.a"},
		Start:       &start,
		End:         &end,
	})
	if err != nil {
		t.Fatalf("QueryBatch count failed: %v", err)
	}
	if counted.Groups[0].Results[0].Count != 3 {
		t.Fatalf("count: %+v", counted.Groups[0].Results[0])
	}
}

func TestQueryBatchRejectsInvalidMetricNameLocally(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("no request must be sent for local validation failures")
	}, Options{})

	_, err := client.QueryBatch(context.Background(), "demo", BatchQueryRequest{Op: "count", MetricNames: []string{""}})
	if err == nil || !IsClientError(err) || err.(*ClientError).Code != CodeInvalidArgument {
		t.Fatalf("expected E_CLIENT_INVALID_ARGUMENT, got %v", err)
	}
}

func TestLocalInvalidArguments(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("no request must be sent for local validation failures")
	}, Options{})

	ctx := context.Background()
	cases := []struct {
		name string
		call func() error
	}{
		{"empty database", func() error { _, err := client.QueryRange(ctx, "", "m", RangeQueryOptions{}); return err }},
		{"empty metric", func() error { _, err := client.QueryLast(ctx, "demo", "", LastQueryOptions{}); return err }},
		{"empty timestamps", func() error { _, err := client.QueryAt(ctx, "demo", "m", AtQueryOptions{}); return err }},
		{"empty backup target", func() error { _, err := client.Backup(ctx, "demo", "", nil); return err }},
		{"empty username", func() error { return client.RemoveUser(ctx, "") }},
		{"empty token id", func() error { return client.RevokeToken(ctx, "") }},
	}
	for _, testCase := range cases {
		err := testCase.call()
		if err == nil {
			t.Fatalf("%s: expected an error", testCase.name)
		}
		clientErr, ok := err.(*ClientError)
		if !ok || clientErr.Code != CodeInvalidArgument {
			t.Fatalf("%s: got %#v", testCase.name, err)
		}
	}
}

func TestAdminRoundTrip(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/users":
			_, _ = w.Write([]byte(`{"users":[{"username":"root","role":"admin","enabled":true,"createdAt":1,"updatedAt":2}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/tokens":
			_, _ = w.Write([]byte(`{"token":"plain","tokenRecord":{"tokenId":"t1","user":"root","role":"write","label":"lab","createdAt":3,"expiresAt":null,"revokedAt":null}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}, Options{})

	users, err := client.ListUsers(context.Background())
	if err != nil || len(users) != 1 || users[0].Username != "root" || !users[0].Enabled {
		t.Fatalf("ListUsers: %v %+v", err, users)
	}
	issued, err := client.IssueToken(context.Background(), IssueTokenRequest{User: "root", Role: "write", Label: "lab"})
	if err != nil {
		t.Fatalf("IssueToken failed: %v", err)
	}
	if issued.Token != "plain" || issued.TokenRecord.TokenID != "t1" || issued.TokenRecord.ExpiresAt != nil {
		t.Fatalf("IssuedTokenResult: %+v", issued)
	}
}

func TestStatusDecodesReport(t *testing.T) {
	client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"uptimeMs":1234,"databases":2,"metrics":7,` +
			`"write":{"pointsPerSec":100.5,"buffered":3,"duplicates":1},` +
			`"wal":{"pendingBytes":10,"outstandingBatches":1,"pendingPoints":5,"lastFsyncMs":2},` +
			`"disk":{"path":"/home","totalBytes":1000,"usedBytes":760,"availableBytes":240,` +
			`"usedPercent":76,"warnPercent":70,"criticalPercent":80,"state":"warning"}}`))
	}, Options{})

	report, err := client.Status(context.Background())
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if report.UptimeMs != 1234 || report.Databases != 2 || report.Metrics != 7 {
		t.Fatalf("report head: %+v", report)
	}
	if report.Write.PointsPerSec != 100.5 || report.Write.Buffered != 3 {
		t.Fatalf("write section: %+v", report.Write)
	}
	if report.Wal.PendingBytes != 10 || report.Wal.OutstandingBatches != 1 {
		t.Fatalf("wal section: %+v", report.Wal)
	}
	if report.Disk == nil {
		t.Fatal("disk section must decode when present")
	}
	disk := report.Disk
	if disk.Path != "/home" || disk.TotalBytes != 1000 || disk.UsedBytes != 760 || disk.AvailableBytes != 240 {
		t.Fatalf("disk sizes: %+v", disk)
	}
	if disk.UsedPercent != 76 || disk.WarnPercent != 70 || disk.CriticalPercent != 80 || disk.State != "warning" {
		t.Fatalf("disk thresholds/state: %+v", disk)
	}
}

func TestStatusMissingOrNullDiskDecodesNil(t *testing.T) {
	for _, body := range []string{
		`{"uptimeMs":1,"databases":0,"metrics":0}`,
		`{"uptimeMs":1,"databases":0,"metrics":0,"disk":null}`,
	} {
		client, _ := stubServer(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		}, Options{})
		report, err := client.Status(context.Background())
		if err != nil {
			t.Fatalf("Status failed for %s: %v", body, err)
		}
		if report.Disk != nil {
			t.Fatalf("disk must decode to nil for %s: %+v", body, report.Disk)
		}
	}
}
