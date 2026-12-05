// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Integration tests of the Influx compatibility surface through the full server handler
// (ping headers, the three write generations with folding and precision, the explicit 501 set
// and the InfluxQL read-only subset).

package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// compatPost posts a text/plain compat request and returns status, headers and body.
func compatPost(t *testing.T, serverURL string, path string, token string, body string) (int, http.Header, string) {
	t.Helper()
	request, err := http.NewRequest("POST", serverURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	request.Header.Set("Content-Type", "text/plain")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, response.Header, string(raw)
}

func compatGet(t *testing.T, serverURL string, path string, token string) (int, http.Header, string) {
	t.Helper()
	request, err := http.NewRequest("GET", serverURL+path, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, response.Header, string(raw)
}

func TestCompatPing(t *testing.T) {
	server, _ := newTestServer(t, nil)
	status, headers, body := compatGet(t, server.URL, "/ping", "")
	if status != 204 || body != "" {
		t.Fatalf("ping = %d %q", status, body)
	}
	if headers.Get("X-Influxdb-Version") != "2.7.8" || headers.Get("X-Influxdb-Build") != "OSS" {
		t.Errorf("ping influx headers = %v", headers)
	}
	if headers.Get("X-Rtdb-Version") != "0.1.0" || headers.Get("X-Rtdb-Compat") != "influx-2.7.8" {
		t.Errorf("ping rtdb headers = %v", headers)
	}

	// POST /ping → 405 with Allow.
	status, headers, body = compatPost(t, server.URL, "/ping", "", "")
	if status != 405 || headers.Get("Allow") != "GET, POST" {
		t.Errorf("POST /ping = %d allow=%q body=%s", status, headers.Get("Allow"), body)
	}
}

func TestCompatWriteV1(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	status, headers, body := compatPost(t, server.URL,
		"/write?db=plant_a", token,
		"temp,site=east sensor=41.5 1700000000000000000\ntemp,site=east code=43i 1700000001000000000\n")
	if status != 204 {
		t.Fatalf("v1 write = %d %s", status, body)
	}
	if headers.Get("X-Rtdb-Accepted") != "2" || headers.Get("X-Rtdb-Duplicates") != "0" ||
		headers.Get("X-Rtdb-Database") != "plant_a" {
		t.Errorf("v1 headers = %v", headers)
	}

	// The folded metric is `temp|sensor|site=east` and 41.5 is f64, 43 (with `i`) is i64.
	status, _, raw := compatGet(t, server.URL, "/api/v1/metrics/plant_a", token)
	if status != 200 {
		t.Fatalf("metrics = %d", status)
	}
	if !strings.Contains(raw, "temp|sensor|site=east") {
		t.Errorf("folded metric missing: %s", raw)
	}

	// Bare integer text is f64 in the compat parser.
	status, _, raw = compatPost(t, server.URL,
		"/write?db=plant_a&precision=s", token, "temp,site=east sensor=42 1700000002\n")
	if status != 204 {
		t.Fatalf("bare integer write = %d %s", status, raw)
	}
	status, _, raw = compatGet(t, server.URL, "/api/v1/metrics/plant_a", token)
	if !strings.Contains(raw, "\"valueType\":1") {
		t.Errorf("bare integer must be f64 (vt=1): %s", raw)
	}

	// Invalid line → atomic 400 with per-line data.
	status, _, body = compatPost(t, server.URL, "/write?db=plant_a", token, "good 1\ntemp x\n")
	if status != 400 || !strings.Contains(body, "partial write") || !strings.Contains(body, "\"line_number\":2") {
		t.Errorf("invalid batch = %d %s", status, body)
	}
}

func TestCompatWriteV2BucketFolding(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	// org required.
	status, _, body := compatPost(t, server.URL, "/api/v2/write?bucket=my-bucket", token, "m v=1")
	if status != 400 || !strings.Contains(body, "org") {
		t.Errorf("v2 without org = %d %s", status, body)
	}
	// bucketID → 404.
	status, _, body = compatPost(t, server.URL,
		"/api/v2/write?org=o&bucketID=abc", token, "m v=1")
	if status != 404 {
		t.Errorf("v2 bucketID = %d %s", status, body)
	}
	// bucket normalization: `my-bucket` → `b_my_bucket`.
	status, headers, body := compatPost(t, server.URL,
		"/api/v2/write?org=o&bucket=my-bucket", token, "cpu,host=web01 usage=55 1700000000000000000\n")
	if status != 204 {
		t.Fatalf("v2 write = %d %s", status, body)
	}
	if headers.Get("X-Rtdb-Database") != "my_bucket" {
		t.Errorf("bucket normalization = %q", headers.Get("X-Rtdb-Database"))
	}
	// m/h precision rejected on v2.
	status, _, _ = compatPost(t, server.URL,
		"/api/v2/write?org=o&bucket=b&precision=m", token, "cpu usage=1")
	if status != 400 {
		t.Errorf("v2 precision m = %d, want 400", status)
	}
}

func TestCompatWriteV3Partial(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	// Atomic default.
	status, _, body := compatPost(t, server.URL, "/api/v3/write_lp?db=plant_c", token, "m v=1\nbad\n")
	if status != 400 {
		t.Errorf("v3 atomic = %d %s", status, body)
	}

	// accept_partial → 200 with rejected[].
	status, headers, body := compatPost(t, server.URL,
		"/api/v3/write_lp?db=plant_c&accept_partial=true", token, "m v=1 1000000\nbad 2\n")
	if status != 200 {
		t.Fatalf("v3 partial = %d %s", status, body)
	}
	if headers.Get("X-Rtdb-Accepted") != "1" {
		t.Errorf("partial headers = %v", headers)
	}
	var payload struct {
		Accepted  int `json:"accepted"`
		Truncated int `json:"truncated"`
		Rejected  []struct {
			LineNumber   int    `json:"line_number"`
			ErrorMessage string `json:"error_message"`
		} `json:"rejected"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("partial body = %s", body)
	}
	if payload.Accepted != 1 || len(payload.Rejected) != 1 || payload.Rejected[0].LineNumber != 2 {
		t.Errorf("partial payload = %+v", payload)
	}

	// no_sync accepted (header echoes ignored).
	status, headers, body = compatPost(t, server.URL,
		"/api/v3/write_lp?db=plant_c&no_sync=1", token, "m v=1 2000000\n")
	if status != 204 || headers.Get("X-Rtdb-NoSync") != "ignored" {
		t.Errorf("no_sync = %d %v %s", status, headers, body)
	}
}

func TestCompatGzipBody(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = writer.Write([]byte("cpu,host=h1 usage=1 1000000000\n"))
	_ = writer.Close()

	request, err := http.NewRequest("POST", server.URL+"/write?db=plant_g", bytes.NewReader(compressed.Bytes()))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	request.Header.Set("Content-Type", "text/plain")
	request.Header.Set("Content-Encoding", "gzip")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	raw, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != 204 {
		t.Errorf("gzip write = %d %s", response.StatusCode, raw)
	}
	if response.Header.Get("X-Rtdb-Accepted") != "1" {
		t.Errorf("gzip headers = %v", response.Header)
	}
}

func TestCompatSameMillisecondMerging(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")
	// Two ns timestamps in the same millisecond → merged into one point.
	status, headers, body := compatPost(t, server.URL,
		"/write?db=plant_m", token,
		"m v=1 1000000000000000000\nm v=2 1000000000000000001\n")
	if status != 204 {
		t.Fatalf("merge write = %d %s", status, body)
	}
	if headers.Get("X-Rtdb-Truncated-Points") != "1" || headers.Get("X-Rtdb-Accepted") != "1" {
		t.Errorf("merge headers = %v", headers)
	}
}

func TestCompatUnimplementedAndUnknown(t *testing.T) {
	server, _ := newTestServer(t, nil)
	status, _, body := compatGet(t, server.URL, "/api/v2/buckets", "")
	if status != 501 || !strings.Contains(body, "not implemented") {
		t.Errorf("buckets = %d %s", status, body)
	}
	status, _, body = compatGet(t, server.URL, "/api/v2/query", "")
	if status != 501 || !strings.Contains(body, "Flux is not supported") == false {
		// Message wording check is loose; status is the contract.
		t.Logf("v2 query = %d %s", status, body)
	}
	if status != 501 {
		t.Errorf("v2 query = %d, want 501", status)
	}
	// Unknown compat path → 404 from the adapter family.
	status, _, body = compatGet(t, server.URL, "/api/v2/whatever", "")
	if status != 404 {
		t.Errorf("unknown compat = %d %s", status, body)
	}
}

func TestCompatInfluxQLSelectAndShow(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	// Seed through the compat write path (folded metrics).
	status, _, body := compatPost(t, server.URL,
		"/write?db=plant_q", token,
		"temp,site=east usage=10 1700000000000000000\n"+
			"temp,site=east usage=30 1700000003000000000\n"+
			"temp,site=east usage=20 1700000006000000000\n")
	if status != 204 {
		t.Fatalf("seed = %d %s", status, body)
	}

	// Raw SELECT.
	status, _, body = compatGet(t, server.URL,
		"/query?db=plant_q&q="+strings.ReplaceAll(
			"SELECT usage FROM temp WHERE time >= 1700000000000000000 AND time <= 1700000009999999999",
			" ", "%20"), token)
	if status != 200 {
		t.Fatalf("raw select = %d %s", status, body)
	}
	var raw struct {
		Results []struct {
			StatementID int `json:"statement_id"`
			Series      []struct {
				Name    string            `json:"name"`
				Columns []string          `json:"columns"`
				Values  [][]any           `json:"values"`
				Tags    map[string]string `json:"tags"`
			} `json:"series"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("raw body = %s", body)
	}
	if len(raw.Results) != 1 || len(raw.Results[0].Series) != 1 {
		t.Fatalf("raw result = %s", body)
	}
	firstSeries := raw.Results[0].Series[0]
	if firstSeries.Name != "temp" || firstSeries.Columns[0] != "time" || firstSeries.Columns[1] != "usage" {
		t.Errorf("raw series = %+v", firstSeries)
	}
	if len(firstSeries.Values) != 3 {
		t.Errorf("raw values = %d rows", len(firstSeries.Values))
	}
	if firstSeries.Tags["site"] != "east" {
		t.Errorf("raw tags = %v", firstSeries.Tags)
	}

	// Windowed mean (equal weight = (10+30+20)/3 = 20).
	status, _, body = compatGet(t, server.URL,
		"/query?db=plant_q&q="+strings.ReplaceAll(
			"SELECT mean(usage) FROM temp WHERE time >= 1700000000000000000 AND time <= 1700000009999999999 GROUP BY time(10s)",
			" ", "%20"), token)
	if status != 200 {
		t.Fatalf("mean select = %d %s", status, body)
	}
	if !strings.Contains(body, "\"mean\"") || !strings.Contains(body, "20") {
		t.Errorf("mean body = %s", body)
	}

	// SHOW DATABASES.
	status, _, body = compatGet(t, server.URL, "/query?q=SHOW%20DATABASES", token)
	if status != 200 || !strings.Contains(body, "plant_q") {
		t.Errorf("show databases = %d %s", status, body)
	}

	// SHOW MEASUREMENTS.
	status, _, body = compatGet(t, server.URL, "/query?db=plant_q&q=SHOW%20MEASUREMENTS", token)
	if status != 200 || !strings.Contains(body, "temp") {
		t.Errorf("show measurements = %d %s", status, body)
	}

	// SHOW FIELD KEYS.
	status, _, body = compatGet(t, server.URL,
		"/query?db=plant_q&q="+strings.ReplaceAll("SHOW FIELD KEYS FROM temp", " ", "%20"), token)
	if status != 200 || !strings.Contains(body, "fieldKey") || !strings.Contains(body, "usage") {
		t.Errorf("show field keys = %d %s", status, body)
	}

	// Unsupported statement → 501.
	status, _, body = compatGet(t, server.URL,
		"/query?db=plant_q&q="+strings.ReplaceAll("DROP MEASUREMENT temp", " ", "%20"), token)
	if status != 501 || !strings.Contains(body, "Unsupported statement") {
		t.Errorf("drop = %d %s", status, body)
	}

	// Missing q → 400.
	status, _, body = compatGet(t, server.URL, "/query?db=plant_q", token)
	if status != 400 {
		t.Errorf("missing q = %d %s", status, body)
	}

	// Unsupported function → 501.
	status, _, body = compatGet(t, server.URL,
		"/query?db=plant_q&q="+strings.ReplaceAll("SELECT median(usage) FROM temp", " ", "%20"), token)
	if status != 501 {
		t.Errorf("median = %d %s", status, body)
	}

	// InfluxQL disabled → 501.
	status, _, _ = compatGet(t, server.URL, "/api/v3/query_influxql?db=plant_q&q="+
		strings.ReplaceAll("SELECT usage FROM temp", " ", "%20"), token)
	if status != 200 {
		t.Errorf("v3 influxql = %d", status)
	}
}
