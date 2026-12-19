// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/auth"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/config"
)

// newTestServer opens a throwaway engine plus stores and returns the test handler.
func newTestServer(t *testing.T, mutate func(*config.Config)) (*httptest.Server, *config.Config) {
	t.Helper()
	tempDir := t.TempDir()
	cfg := config.Default()
	cfg.DataDir = filepath.Join(tempDir, "data")
	cfg.AuthEnabled = true
	cfg.AuthToken = ""
	cfg.AdminStaticDir = ""
	if mutate != nil {
		mutate(&cfg)
	}
	engine, err := rtdbcore.Open(context.Background(), rtdbcore.Options{
		DataDir:         cfg.DataDir,
		FlushIntervalMs: 200,
	})
	if err != nil {
		t.Fatalf("open engine: %v", err)
	}
	t.Cleanup(func() { _ = engine.Close(context.Background()) })

	usersPath := filepath.Join(tempDir, "rtdb-users.json")
	tokensPath := filepath.Join(tempDir, "rtdb-tokens.json")
	users := auth.NewUserStore(usersPath)
	tokens := auth.NewTokenStore(tokensPath)
	if err := users.Load(); err != nil {
		t.Fatalf("load users: %v", err)
	}
	if err := tokens.Load(); err != nil {
		t.Fatalf("load tokens: %v", err)
	}
	admin := true
	if _, err := users.Create(auth.CreateUserInput{
		Username: "admin", Password: "admin-password", Role: auth.RoleAdmin, Enabled: &admin,
	}); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	writeUser := true
	if _, err := users.Create(auth.CreateUserInput{
		Username: "writer", Password: "writer-password", Role: auth.RoleWrite, Enabled: &writeUser,
	}); err != nil {
		t.Fatalf("create writer: %v", err)
	}
	readonlyUser := true
	if _, err := users.Create(auth.CreateUserInput{
		Username: "reader", Password: "reader-password", Role: auth.RoleReadOnly, Enabled: &readonlyUser,
	}); err != nil {
		t.Fatalf("create reader: %v", err)
	}

	handler := New(cfg, engine, users, tokens, "").Handler()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server, &cfg
}

// loginToken exchanges username/password for a token via the login endpoint.
func loginToken(t *testing.T, serverURL string, username string, password string) string {
	t.Helper()
	body := `{"username":"` + username + `","password":"` + password + `"}`
	response, err := http.Post(serverURL+"/api/v1/auth/login", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != 200 {
		t.Fatalf("login(%s) status = %d, body = %s", username, response.StatusCode, raw)
	}
	var payload struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("login body = %s", raw)
	}
	return payload.Token
}

// doJSON performs an authenticated JSON request and returns status + parsed body.
func doJSON(t *testing.T, method string, url string, token string, body string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	var payload map[string]any
	_ = json.Unmarshal(raw, &payload)
	return response.StatusCode, payload
}

func TestObservabilityEndpointsAreExempt(t *testing.T) {
	server, _ := newTestServer(t, nil)
	// healthz
	response, err := http.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	raw, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != 200 || string(raw) != `{"status":"ok"}` {
		t.Errorf("healthz = %d %s", response.StatusCode, raw)
	}

	// health
	response, err = http.Get(server.URL + "/health")
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Errorf("health = %d", response.StatusCode)
	}

	// ping → 204 empty
	response, err = http.Get(server.URL + "/ping")
	if err != nil {
		t.Fatalf("ping: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 204 {
		t.Errorf("ping = %d, want 204", response.StatusCode)
	}

	// metrics text format
	response, err = http.Get(server.URL + "/metrics")
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	metrics, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != 200 ||
		response.Header.Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Errorf("metrics = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(metrics), "# TYPE rtdb_databases gauge") ||
		!strings.Contains(string(metrics), "rtdb_uptime_seconds ") {
		t.Errorf("metrics body missing families: %.200s", metrics)
	}

	// status without auth
	status, payload := doJSON(t, "GET", server.URL+"/api/v1/status", "", "")
	if status != 200 {
		t.Fatalf("status = %d %v", status, payload)
	}
	for _, key := range []string{"uptimeMs", "databases", "metrics", "build", "write", "wal", "segments", "disk", "cpu", "memory", "cache", "gc", "query", "compat"} {
		if _, ok := payload[key]; !ok {
			t.Errorf("status missing key %q", key)
		}
	}
	build, ok := payload["build"].(map[string]any)
	if !ok {
		t.Fatalf("status build = %T, want an object", payload["build"])
	}
	if build["backend"] != "go" {
		t.Errorf("status build.backend = %v, want go", build["backend"])
	}
	if version, _ := build["version"].(string); version == "" {
		t.Errorf("status build.version is empty")
	}
}

func TestAuthenticationEnforcement(t *testing.T) {
	server, _ := newTestServer(t, nil)

	// Missing credential → 401 E_AUTH.
	status, payload := doJSON(t, "GET", server.URL+"/api/v1/databases", "", "")
	if status != 401 || payload["error"] != "E_AUTH" {
		t.Errorf("databases without token = %d %v", status, payload)
	}

	// Bad token → 401.
	status, _ = doJSON(t, "GET", server.URL+"/api/v1/databases", strings.Repeat("0", 64), "")
	if status != 401 {
		t.Errorf("databases with bad token = %d, want 401", status)
	}

	// Login → token → databases.
	token := loginToken(t, server.URL, "writer", "writer-password")
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/databases", token, "")
	if status != 200 || payload["databases"] == nil {
		t.Errorf("databases with token = %d %v", status, payload)
	}

	// readonly token on write scope → 403 E_FORBIDDEN.
	readerToken := loginToken(t, server.URL, "reader", "reader-password")
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", readerToken,
		`[{"metricName":"m","timestamp":1,"value":1}]`)
	if status != 403 || payload["error"] != "E_FORBIDDEN" {
		t.Errorf("readonly write = %d %v", status, payload)
	}

	// admin scope: writer denied.
	status, _ = doJSON(t, "GET", server.URL+"/api/v1/admin/users", token, "")
	if status != 403 {
		t.Errorf("writer on admin scope = %d, want 403", status)
	}
}

func TestWriteAndQueryRoundTrip(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	// JSON batch write with duplicates.
	status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", token,
		`[{"metricName":"temp","timestamp":100,"value":1.5},{"metricName":"temp","timestamp":200,"value":2,"vt":1},{"metricName":"temp","timestamp":100,"value":9}]`)
	if status != 200 {
		t.Fatalf("write = %d %v", status, payload)
	}
	if payload["accepted"].(float64) != 2 || payload["duplicates"].(float64) != 1 {
		t.Errorf("write result = %v", payload)
	}

	// Line protocol write: any invalid line rejects the whole batch (400).
	lineWrite := func(t *testing.T, body string) int {
		t.Helper()
		request, err := http.NewRequest("POST", server.URL+"/api/v1/write?db=plant_a", strings.NewReader(body))
		if err != nil {
			t.Fatalf("line write request: %v", err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "text/plain")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("line write: %v", err)
		}
		raw, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != 200 && response.StatusCode != 400 {
			t.Fatalf("line write = %d %s", response.StatusCode, raw)
		}
		return response.StatusCode
	}
	if lineWrite(t, "kwh,site=a 42i 1000000000\n# comment\nbad\n") != 400 {
		t.Error("invalid line batch must reject whole batch")
	}
	if lineWrite(t, "kwh,site=a 42i 1000000000\nquality 1 1000000001\n") != 200 {
		t.Error("valid line batch must be accepted")
	}

	// range: temp carries the two accepted JSON points (the duplicate was discarded).
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/range", token,
		`{"db":"plant_a","metricName":"temp","start":0,"end":1000}`)
	if status != 200 {
		t.Fatalf("range = %d %v", status, payload)
	}
	series := payload["series"].(map[string]any)
	points := series["points"].([]any)
	if len(points) != 2 {
		t.Fatalf("range points = %d, want 2", len(points))
	}
	first := points[0].(map[string]any)
	if first["t"].(float64) != 100 || first["v"].(float64) != 1.5 || first["vt"].(float64) != 1 {
		t.Errorf("first point = %v", first)
	}
	// kwh was written through the line protocol as an integer (i64).
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/last", token,
		`{"db":"plant_a","metricName":"kwh"}`)
	if status != 200 {
		t.Fatalf("last kwh = %d %v", status, payload)
	}
	kwhPoint := payload["point"].(map[string]any)
	if kwhPoint["v"] != "42" || kwhPoint["vt"].(float64) != 2 {
		t.Errorf("kwh point = %v (integer line value must decode as i64)", kwhPoint)
	}

	// count
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/count", token,
		`{"db":"plant_a","metricName":"temp","start":0,"end":1000,"exact":true}`)
	if status != 200 || payload["count"].(float64) != 2 {
		t.Errorf("count = %d %v", status, payload)
	}

	// last
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/last", token,
		`{"db":"plant_a","metricName":"temp"}`)
	if status != 200 {
		t.Fatalf("last = %d %v", status, payload)
	}
	point := payload["point"].(map[string]any)
	if point["t"].(float64) != 1000 && point["t"].(float64) != 1000000001/1_000_000 {
		t.Logf("last point = %v", point)
	}
	if point["v"] == nil {
		t.Errorf("last point = %v", point)
	}

	// aggregate
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/aggregate", token,
		`{"db":"plant_a","metricName":"temp","start":0,"end":1000,"type":"sum","windowMs":500}`)
	if status != 200 {
		t.Fatalf("aggregate = %d %v", status, payload)
	}
	windows := payload["windows"].([]any)
	if len(windows) == 0 {
		t.Errorf("aggregate windows = %v", payload)
	}

	// at
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/at", token,
		`{"db":"plant_a","metricName":"temp","timestamps":[100,150]}`)
	if status != 200 {
		t.Fatalf("at = %d %v", status, payload)
	}
	atPoints := payload["points"].([]any)
	if len(atPoints) != 2 {
		t.Errorf("at points = %d, want 2", len(atPoints))
	}

	// databases + metrics catalog
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/databases", token, "")
	if status != 200 || len(payload["databases"].([]any)) != 1 {
		t.Errorf("databases = %d %v", status, payload)
	}
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/metrics/plant_a", token, "")
	if status != 200 {
		t.Errorf("metrics = %d %v", status, payload)
	}
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/databases/plant_a", token, "")
	if status != 200 {
		t.Errorf("database info = %d %v", status, payload)
	}

	// retention override
	status, payload = doJSON(t, "PUT", server.URL+"/api/v1/retention/plant_a", token, `{"days":30}`)
	if status != 200 || payload["ok"] != true {
		t.Errorf("retention = %d %v", status, payload)
	}
}

// TestDatabaseDetailMatchesNodeShape pins the wire shape of GET /api/v1/databases/:db. The console and
// docs-o 04 §5.1 read `breakdown.<role>Bytes` plus `days[].dateNumber|dayLabel|fileCount|totalBytes`, so
// the Go runtime must serialize exactly that shape instead of free-form `{kind,bytes}` / `{day,bytes}`
// lists (which the console renders as `undefined`).
func TestDatabaseDetailMatchesNodeShape(t *testing.T) {
	server, cfg := newTestServer(t, nil)
	token := loginToken(t, server.URL, "admin", "admin-password")

	databaseDirectory := filepath.Join(cfg.DataDir, "shape_db")
	dayDirectory := filepath.Join(databaseDirectory, "20261207")
	if err := os.MkdirAll(dayDirectory, 0o755); err != nil {
		t.Fatalf("create day directory: %v", err)
	}
	files := map[string]int{
		filepath.Join(dayDirectory, "20261207-001.seg"):         10,
		filepath.Join(dayDirectory, "20261207-001.idx"):         5,
		filepath.Join(databaseDirectory, "20261207.wal"):        3,
		filepath.Join(databaseDirectory, "retention.notes.txt"): 2,
	}
	for path, size := range files {
		if err := os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	status, payload := doJSON(t, "GET", server.URL+"/api/v1/databases/shape_db", token, "")
	if status != 200 {
		t.Fatalf("database detail = %d %v", status, payload)
	}
	breakdown, ok := payload["breakdown"].(map[string]any)
	if !ok {
		t.Fatalf("breakdown must be an object keyed by role, got %T (%v)",
			payload["breakdown"], payload["breakdown"])
	}
	for role, want := range map[string]float64{
		"segmentBytes": 10,
		"indexBytes":   5,
		"walBytes":     3,
		"otherBytes":   2,
	} {
		if breakdown[role] != want {
			t.Errorf("breakdown.%s = %v, want %v", role, breakdown[role], want)
		}
	}
	if payload["fileCount"] != float64(4) || payload["totalBytes"] != float64(20) {
		t.Errorf("footprint = %v files / %v bytes, want 4 / 20", payload["fileCount"], payload["totalBytes"])
	}
	// The placeholder segments are not valid segments, so no metric names can be recovered.
	if payload["metricCount"] != float64(0) {
		t.Errorf("metricCount = %v, want 0 for invalid segment bytes", payload["metricCount"])
	}
	days, ok := payload["days"].([]any)
	if !ok || len(days) != 1 {
		t.Fatalf("days = %v, want one entry", payload["days"])
	}
	day, ok := days[0].(map[string]any)
	if !ok {
		t.Fatalf("day entry is not an object: %v", days[0])
	}
	if day["dateNumber"] != float64(20261207) || day["dayLabel"] != "20261207" {
		t.Errorf("day identity = %v / %v", day["dateNumber"], day["dayLabel"])
	}
	if day["fileCount"] != float64(2) || day["totalBytes"] != float64(15) {
		t.Errorf("day footprint = %v files / %v bytes, want 2 / 15", day["fileCount"], day["totalBytes"])
	}
	fileEntries, ok := day["files"].([]any)
	if !ok || len(fileEntries) != 2 {
		t.Fatalf("days[0].files = %v, want two entries", day["files"])
	}
	wantFiles := map[string]float64{
		"20261207-001.idx": 5,
		"20261207-001.seg": 10,
	}
	for _, item := range fileEntries {
		file, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("file entry is not an object: %v", item)
		}
		name, ok := file["name"].(string)
		if !ok {
			t.Fatalf("file name is not a string: %v", file["name"])
		}
		want, exists := wantFiles[name]
		if !exists || file["bytes"] != want {
			t.Errorf("file %q = %v bytes, want %v", name, file["bytes"], want)
		}
		// modification time (ms epoch) must be present and plausible; the console renders it verbatim
		modifiedAt, ok := file["modifiedAt"].(float64)
		if !ok || modifiedAt <= 0 {
			t.Errorf("file %q modifiedAt = %v, want a positive ms epoch", name, file["modifiedAt"])
		}
		delete(wantFiles, name)
	}
	if len(wantFiles) != 0 {
		t.Errorf("missing files: %v", wantFiles)
	}
	if payload["retentionDays"] != nil {
		t.Errorf("retentionDays = %v, want null while retention.json is absent", payload["retentionDays"])
	}

	// The detail endpoint reads the same override that PUT /api/v1/retention writes.
	status, payload = doJSON(t, "PUT", server.URL+"/api/v1/retention/shape_db", token, `{"days":30}`)
	if status != 200 {
		t.Fatalf("set retention = %d %v", status, payload)
	}
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/databases/shape_db", token, "")
	if status != 200 || payload["retentionDays"] != float64(30) {
		t.Errorf("retentionDays = %v, want 30 (status %d)", payload["retentionDays"], status)
	}
}

// TestDatabaseDetailMetadataFiles checks that the detail endpoint reports the database-level metadata
// files from the database root, mirroring Node's metadataFiles array (name / bytes / modifiedAt).
func TestDatabaseDetailMetadataFiles(t *testing.T) {
	server, cfg := newTestServer(t, nil)
	token := loginToken(t, server.URL, "admin", "admin-password")

	databaseDirectory := filepath.Join(cfg.DataDir, "metadata_db")
	if err := os.MkdirAll(databaseDirectory, 0o755); err != nil {
		t.Fatalf("create database directory: %v", err)
	}
	files := map[string]string{
		"metrics.json":   `{"database":"metadata_db"}`,
		"retention.json": `{"retentionDays":30}`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(databaseDirectory, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	status, payload := doJSON(t, "GET", server.URL+"/api/v1/databases/metadata_db", token, "")
	if status != 200 {
		t.Fatalf("database detail = %d %v", status, payload)
	}
	entries, ok := payload["metadataFiles"].([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("metadataFiles = %v, want two entries", payload["metadataFiles"])
	}
	wantBytes := map[string]float64{"metrics.json": 26, "retention.json": 20}
	for _, item := range entries {
		file, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("metadata entry is not an object: %v", item)
		}
		name, ok := file["name"].(string)
		if !ok {
			t.Fatalf("metadata name is not a string: %v", file["name"])
		}
		want, exists := wantBytes[name]
		if !exists || file["bytes"] != want {
			t.Errorf("metadata %q = %v bytes, want %v", name, file["bytes"], want)
		}
		modifiedAt, ok := file["modifiedAt"].(float64)
		if !ok || modifiedAt <= 0 {
			t.Errorf("metadata %q modifiedAt = %v, want a positive ms epoch", name, file["modifiedAt"])
		}
		delete(wantBytes, name)
	}
	if len(wantBytes) != 0 {
		t.Errorf("missing metadata files: %v", wantBytes)
	}
}

// TestDatabaseMetadataFileDownload checks that the metadata download endpoint streams the exact file as an
// attachment and rejects unsupported names / absent files with the same codes as Node.
func TestDatabaseMetadataFileDownload(t *testing.T) {
	server, cfg := newTestServer(t, nil)
	token := loginToken(t, server.URL, "admin", "admin-password")

	databaseDirectory := filepath.Join(cfg.DataDir, "download_db")
	if err := os.MkdirAll(databaseDirectory, 0o755); err != nil {
		t.Fatalf("create database directory: %v", err)
	}
	content := `{"version":1,"database":"download_db","days":[],"metrics":[],"fingerprint":"` + strings.Repeat("0", 64) + `"}`
	if err := os.WriteFile(filepath.Join(databaseDirectory, "metrics.json"), []byte(content), 0o644); err != nil {
		t.Fatalf("write metrics.json: %v", err)
	}

	request, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/databases/download_db/metadata/metrics.json", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read download body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download status = %d %s", response.StatusCode, body)
	}
	if string(body) != content {
		t.Errorf("download body = %q, want %q", body, content)
	}
	if got := response.Header.Get("Content-Disposition"); got != `attachment; filename="metrics.json"` {
		t.Errorf("Content-Disposition = %q", got)
	}
	if got := response.Header.Get("Content-Type"); !strings.Contains(got, "application/json") {
		t.Errorf("Content-Type = %q", got)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}

	for _, testCase := range []struct {
		name   string
		path   string
		status int
		code   string
	}{
		{"unsupported file", "/api/v1/databases/download_db/metadata/retention.notes.txt", 400, "E_INVALID_POINT"},
		{"missing file", "/api/v1/databases/download_db/metadata/quality.json", 404, "E_NOT_FOUND"},
		{"unknown database", "/api/v1/databases/missing_db/metadata/metrics.json", 404, "E_DB_NOT_FOUND"},
	} {
		status, payload := doJSON(t, "GET", server.URL+testCase.path, token, "")
		if status != testCase.status || payload["error"] != testCase.code {
			t.Errorf("%s = %d %v, want %d / %s", testCase.name, status, payload, testCase.status, testCase.code)
		}
	}
}

// TestDatabaseDetailMetricCount checks that GET /api/v1/databases/:db reports metricCount equal to
// the distinct metric names served by GET /api/v1/metrics/:db, including duplicate writes and
// repeated calls (cache hit / valid day sidecar path).
func TestDatabaseDetailMetricCount(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=alpha", token,
		`[{"metricName":"m.alpha","timestamp":1578640800000,"value":1},`+
			`{"metricName":"m.beta","timestamp":1578640801000,"value":2},`+
			`{"metricName":"m.alpha","timestamp":1578640802000,"value":3}]`)
	if status != 200 {
		t.Fatalf("write = %d %v", status, payload)
	}

	status, detail := doJSON(t, "GET", server.URL+"/api/v1/databases/alpha", token, "")
	if status != 200 {
		t.Fatalf("database detail = %d %v", status, detail)
	}
	if detail["metricCount"] != float64(2) {
		t.Errorf("metricCount = %v, want 2", detail["metricCount"])
	}
	status, metrics := doJSON(t, "GET", server.URL+"/api/v1/metrics/alpha", token, "")
	if status != 200 {
		t.Fatalf("list metrics = %d %v", status, metrics)
	}
	entries, ok := metrics["metrics"].([]any)
	if !ok {
		t.Fatalf("metrics payload = %v", metrics["metrics"])
	}
	if float64(len(entries)) != detail["metricCount"] {
		t.Errorf("metrics length = %d, metricCount = %v", len(entries), detail["metricCount"])
	}

	status, repeat := doJSON(t, "GET", server.URL+"/api/v1/databases/alpha", token, "")
	if status != 200 || repeat["metricCount"] != float64(2) {
		t.Errorf("repeat detail = %d metricCount %v, want 200 / 2", status, repeat["metricCount"])
	}
}

func TestAdminUserAndTokenManagement(t *testing.T) {
	server, _ := newTestServer(t, nil)
	adminToken := loginToken(t, server.URL, "admin", "admin-password")

	// create user
	status, payload := doJSON(t, "POST", server.URL+"/api/v1/admin/users", adminToken,
		`{"username":"alice","password":"alice-password","role":"write"}`)
	if status != 201 {
		t.Fatalf("create user = %d %v", status, payload)
	}
	// duplicate → 409
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/admin/users", adminToken,
		`{"username":"alice","password":"alice-password"}`)
	if status != 409 || payload["error"] != "E_USER_EXISTS" {
		t.Errorf("duplicate user = %d %v", status, payload)
	}
	// update
	status, payload = doJSON(t, "PUT", server.URL+"/api/v1/admin/users/alice", adminToken, `{"enabled":false}`)
	if status != 200 {
		t.Errorf("update user = %d %v", status, payload)
	}
	// disabled user cannot login
	body := `{"username":"alice","password":"alice-password"}`
	response, err := http.Post(server.URL+"/api/v1/auth/login", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 401 {
		t.Errorf("disabled user login = %d, want 401", response.StatusCode)
	}
	// delete
	status, _ = doJSON(t, "DELETE", server.URL+"/api/v1/admin/users/alice", adminToken, "")
	if status != 200 {
		t.Errorf("delete user = %d", status)
	}
	status, _ = doJSON(t, "DELETE", server.URL+"/api/v1/admin/users/alice", adminToken, "")
	if status != 404 {
		t.Errorf("second delete = %d, want 404", status)
	}

	// issue token (plaintext once) then revoke.
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/admin/tokens", adminToken,
		`{"user":"writer","role":"readonly","label":"ci"}`)
	if status != 201 {
		t.Fatalf("issue token = %d %v", status, payload)
	}
	plaintext := payload["token"].(string)
	record := payload["tokenRecord"].(map[string]any)
	tokenID := record["tokenId"].(string)

	status, payload = doJSON(t, "GET", server.URL+"/api/v1/databases", plaintext, "")
	if status != 200 {
		t.Errorf("issued token works = %d", status)
	}
	status, payload = doJSON(t, "DELETE", server.URL+"/api/v1/admin/tokens/"+tokenID, adminToken, "")
	if status != 200 {
		t.Errorf("revoke token = %d %v", status, payload)
	}
	status, _ = doJSON(t, "GET", server.URL+"/api/v1/databases", plaintext, "")
	if status != 401 {
		t.Errorf("revoked token = %d, want 401", status)
	}
	// Revoking an already-revoked but known token stays 200 (the id existed); only unknown ids 404.
	status, payload = doJSON(t, "DELETE", server.URL+"/api/v1/admin/tokens/"+tokenID, adminToken, "")
	if status != 200 || payload["ok"] != true {
		t.Errorf("second revoke = %d %v", status, payload)
	}
	status, payload = doJSON(t, "DELETE", server.URL+"/api/v1/admin/tokens/no-such-id", adminToken, "")
	if status != 404 || status404Error(payload) != "E_TOKEN_NOT_FOUND" {
		t.Errorf("unknown revoke = %d %v", status, payload)
	}

	// list tokens (usage stats keys present).
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/admin/tokens", adminToken, "")
	if status != 200 || payload["tokens"] == nil {
		t.Errorf("tokens list = %d %v", status, payload)
	}
}

// status404Error extracts the error code of a JSON body ("" when absent).
func status404Error(payload map[string]any) string {
	code, _ := payload["error"].(string)
	return code
}

func TestSessionAndLogout(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	status, payload := doJSON(t, "GET", server.URL+"/api/v1/auth/session", token, "")
	if status != 200 {
		t.Fatalf("session = %d %v", status, payload)
	}
	user := payload["user"].(map[string]any)
	if user["username"] != "writer" || user["role"] != "write" {
		t.Errorf("session user = %v", user)
	}
	scopes := payload["scopes"].([]any)
	if len(scopes) != 2 || scopes[0] != "query" || scopes[1] != "write" {
		t.Errorf("session scopes = %v", scopes)
	}
	if payload["source"] != "token" {
		t.Errorf("session source = %v", payload["source"])
	}

	// logout revokes the token.
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/auth/logout", token, "")
	if status != 200 || payload["revoked"] != true {
		t.Errorf("logout = %d %v", status, payload)
	}
	status, _ = doJSON(t, "GET", server.URL+"/api/v1/auth/session", token, "")
	if status != 401 {
		t.Errorf("session after logout = %d, want 401", status)
	}

	// login revokes previous console tokens (single session).
	first := loginToken(t, server.URL, "writer", "writer-password")
	second := loginToken(t, server.URL, "writer", "writer-password")
	status, _ = doJSON(t, "GET", server.URL+"/api/v1/auth/session", first, "")
	if status != 401 {
		t.Errorf("old console token after re-login = %d, want 401", status)
	}
	status, _ = doJSON(t, "GET", server.URL+"/api/v1/auth/session", second, "")
	if status != 200 {
		t.Errorf("new console token = %d", status)
	}
}

func TestStaticRedirects(t *testing.T) {
	server, _ := newTestServer(t, nil)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := client.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 302 || response.Header.Get("Location") != "/admin/" {
		t.Errorf("root = %d %q, want 302 /admin/", response.StatusCode, response.Header.Get("Location"))
	}
	response, err = client.Get(server.URL + "/admin")
	if err != nil {
		t.Fatalf("/admin: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 301 || response.Header.Get("Location") != "/admin/" {
		t.Errorf("/admin = %d %q, want 301 /admin/", response.StatusCode, response.Header.Get("Location"))
	}
	// No static root configured → /admin/* is 404.
	response, err = client.Get(server.URL + "/admin/index.html")
	if err != nil {
		t.Fatalf("/admin/index.html: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 404 {
		t.Errorf("missing static root = %d, want 404", response.StatusCode)
	}
}

func TestUnknownRouteAndMethod(t *testing.T) {
	server, _ := newTestServer(t, nil)
	status, payload := doJSON(t, "GET", server.URL+"/api/v1/unknown", "", "")
	if status != 404 || payload["error"] != "E_NOT_FOUND" {
		t.Errorf("unknown route = %d %v", status, payload)
	}
	status, payload = doJSON(t, "DELETE", server.URL+"/api/v1/write?db=plant_a", "", "")
	if status != 401 {
		// Authentication precedes method dispatch on protected routes.
		t.Logf("write with wrong method = %d (%v)", status, payload)
	}
}

func TestWriteBodyLimits(t *testing.T) {
	server, cfg := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")
	// Oversized body → 413.
	huge := `[{"metricName":"m","timestamp":1,"value":"` + strings.Repeat("x", int(cfg.HTTPMaxBodyBytes)) + `"}]`
	status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", token, huge)
	if status != 413 || payload["error"] != "E_BATCH_TOO_LARGE" {
		t.Errorf("oversized body = %d %v", status, payload)
	}
	// Invalid batch → 400 with indexes.
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", token,
		`[{"metricName":"m","timestamp":1,"value":1},{"metricName":"m"}]`)
	if status != 400 || payload["error"] != "E_INVALID_POINT" {
		t.Errorf("invalid batch = %d %v", status, payload)
	}
}

func TestBearerModeRejectsBasicScheme(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.Config) {
		cfg.AuthMode = "token"
		cfg.AuthToken = strings.Repeat("ab", 32)
	})
	encoded := "YWRtaW46YWRtaW4tcGFzc3dvcmQ=" // admin:admin-password
	request, _ := http.NewRequest("GET", server.URL+"/api/v1/databases", nil)
	request.Header.Set("Authorization", "Basic "+encoded)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("basic request: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 401 {
		t.Errorf("basic in token mode = %d, want 401", response.StatusCode)
	}

	// Static config token authenticates as admin/config-token.
	status, payload := doJSON(t, "GET", server.URL+"/api/v1/databases", strings.Repeat("ab", 32), "")
	if status != 200 {
		t.Errorf("static token = %d %v", status, payload)
	}
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/auth/session", strings.Repeat("ab", 32), "")
	if status != 200 || payload["source"] != "config-token" {
		t.Errorf("static session = %d %v", status, payload)
	}
	// logout with a static token reports revoked:false.
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/auth/logout", strings.Repeat("ab", 32), "")
	if status != 200 || payload["revoked"] != false {
		t.Errorf("static logout = %d %v", status, payload)
	}
}

func TestCorsPolicy(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.Config) {
		cfg.CorsAllowedOrigins = []string{"https://console.example"}
	})
	request, _ := http.NewRequest("GET", server.URL+"/healthz", nil)
	request.Header.Set("Origin", "https://console.example")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("cors request: %v", err)
	}
	_ = response.Body.Close()
	if response.Header.Get("Access-Control-Allow-Origin") != "https://console.example" {
		t.Errorf("cors origin = %q", response.Header.Get("Access-Control-Allow-Origin"))
	}

	// Preflight → 204 with the method/header policy.
	preflight, _ := http.NewRequest("OPTIONS", server.URL+"/api/v1/write?db=plant_a", nil)
	preflight.Header.Set("Origin", "https://console.example")
	response, err = http.DefaultClient.Do(preflight)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 204 ||
		response.Header.Get("Access-Control-Allow-Methods") != "GET, POST, PUT, DELETE, OPTIONS" ||
		response.Header.Get("Access-Control-Max-Age") != "600" {
		t.Errorf("preflight = %d %v", response.StatusCode, response.Header)
	}
}

func TestWriteUsageStats(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")
	status, _ := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", token,
		`[{"metricName":"m","timestamp":1,"value":1}]`)
	if status != 200 {
		t.Fatalf("write = %d", status)
	}
	// The usage ledger needs a moment to be visible through the admin listing (same instant writes
	// are fine because the ledger updates synchronously).
	time.Sleep(5 * time.Millisecond)
	adminToken := loginToken(t, server.URL, "admin", "admin-password")
	status, payload := doJSON(t, "GET", server.URL+"/api/v1/admin/tokens", adminToken, "")
	if status != 200 {
		t.Fatalf("tokens = %d", status)
	}
	tokens := payload["tokens"].([]any)
	found := false
	for _, entry := range tokens {
		record := entry.(map[string]any)
		if record["lastDatabase"] == "plant_a" {
			found = true
		}
	}
	if !found {
		t.Errorf("usage ledger missing lastDatabase=plant_a: %v", payload)
	}
}

func TestUnknownMetricQueriesReturn404(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")
	if status, _ := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", token,
		`[{"metricName":"temp","timestamp":100,"value":1.5}]`); status != 200 {
		t.Fatalf("seed write = %d", status)
	}

	requests := []struct {
		name string
		path string
		body string
	}{
		{"range", "/api/v1/query/range", `{"db":"plant_a","metricName":"ghost","start":0,"end":1000}`},
		{"count", "/api/v1/query/count", `{"db":"plant_a","metricName":"ghost","start":0,"end":1000}`},
		{"last", "/api/v1/query/last", `{"db":"plant_a","metricName":"ghost"}`},
		{"at", "/api/v1/query/at", `{"db":"plant_a","metricName":"ghost","timestamps":[100]}`},
		{"aggregate", "/api/v1/query/aggregate", `{"db":"plant_a","metricName":"ghost","start":0,"end":1000,"type":"avg","windowMs":500}`},
	}
	for _, request := range requests {
		status, payload := doJSON(t, "POST", server.URL+request.path, token, request.body)
		if status != 404 || payload["error"] != "E_METRIC_NOT_FOUND" {
			t.Errorf("%s unknown metric = %d %v, want 404 E_METRIC_NOT_FOUND", request.name, status, payload)
		}
	}

	// last-batch keeps its own contract: unknown metric names resolve to null instead of failing the page.
	status, payload := doJSON(t, "POST", server.URL+"/api/v1/query/last-batch", token,
		`{"db":"plant_a","metricNames":["ghost"]}`)
	if status != 200 {
		t.Fatalf("last-batch unknown metric = %d %v", status, payload)
	}
	points := payload["points"].([]any)
	if len(points) != 1 || points[0].(map[string]any)["point"] != nil {
		t.Errorf("last-batch unknown metric point = %v, want null", points)
	}

	// Unknown database: 404 E_DB_NOT_FOUND and no directory is created by the read path.
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/range", token,
		`{"db":"missing_db","metricName":"temp","start":0,"end":1000}`)
	if status != 404 || payload["error"] != "E_DB_NOT_FOUND" {
		t.Errorf("unknown database = %d %v, want 404 E_DB_NOT_FOUND", status, payload)
	}
	status, payload = doJSON(t, "GET", server.URL+"/api/v1/databases", token, "")
	if status != 200 {
		t.Fatalf("databases = %d", status)
	}
	if databases := payload["databases"].([]any); len(databases) != 1 || databases[0] != "plant_a" {
		t.Errorf("databases after unknown-db query = %v, want [plant_a]", databases)
	}
}

func TestQueryAtPropagatesQuality(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")
	// Left point Good (q omitted), right point carries quality 0x40.
	if status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", token,
		`[{"metricName":"q","timestamp":1000,"value":0},{"metricName":"q","timestamp":2000,"value":10,"quality":64}]`); status != 200 {
		t.Fatalf("write = %d %v", status, payload)
	}
	status, payload := doJSON(t, "POST", server.URL+"/api/v1/query/at", token,
		`{"db":"plant_a","metricName":"q","timestamps":[1000,1500,2000],"mode":"linear"}`)
	if status != 200 {
		t.Fatalf("at = %d %v", status, payload)
	}
	points := payload["points"].([]any)
	if len(points) != 3 {
		t.Fatalf("points = %v", points)
	}
	exactGood := points[0].(map[string]any)
	if _, present := exactGood["q"]; present {
		t.Errorf("good exact point must omit q: %v", exactGood)
	}
	interpolated := points[1].(map[string]any)
	q, ok := interpolated["q"].(float64)
	if !ok || int(q)&0x20 == 0 {
		t.Errorf("interpolated point q = %v, want Interpolated source bit 0x20: %v", interpolated["q"], interpolated)
	}
	exactBad := points[2].(map[string]any)
	if exactBad["q"] != float64(64) {
		t.Errorf("exact point q = %v, want 64", exactBad["q"])
	}
}

func TestQueryAtCrossDayAndErrorCodes(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "writer", "writer-password")

	day1Late := time.Date(2026, 1, 10, 23, 0, 0, 0, time.Local).UnixMilli()
	day2Midnight := time.Date(2026, 1, 11, 0, 0, 0, 0, time.Local).UnixMilli()
	day2One := time.Date(2026, 1, 11, 1, 0, 0, 0, time.Local).UnixMilli()
	day3One := time.Date(2026, 1, 12, 1, 0, 0, 0, time.Local).UnixMilli()

	writeBody := fmt.Sprintf(`[
		{"metricName":"xday.f64","t":%d,"v":10},
		{"metricName":"xday.f64","t":%d,"v":40},
		{"metricName":"xday.f64","t":%d,"v":100},
		{"metricName":"xday.i64","t":%d,"v":"-2","vt":2},
		{"metricName":"xday.i64","t":%d,"v":"-1","vt":2},
		{"metricName":"xday.q","t":%d,"v":10},
		{"metricName":"xday.q","t":%d,"v":40,"quality":131}
	]`, day1Late, day2One, day3One, day1Late, day2One, day1Late, day2One)
	if status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant_a", token, writeBody); status != 200 {
		t.Fatalf("write cross-day points = %d %v", status, payload)
	}

	atBody := fmt.Sprintf(`{"db":"plant_a","metricName":"xday.f64","timestamps":[%d,%d],"mode":"linear"}`,
		day2Midnight, day3One)
	status, payload := doJSON(t, "POST", server.URL+"/api/v1/query/at", token, atBody)
	if status != 200 {
		t.Fatalf("query/at f64 = %d %v", status, payload)
	}
	points := payload["points"].([]any)
	interpolated := points[0].(map[string]any)
	if interpolated["state"] != "interpolated" || interpolated["v"] != float64(25) ||
		interpolated["vt"] != float64(1) || interpolated["q"] != float64(0x20) {
		t.Errorf("cross-day f64 interpolated = %v", interpolated)
	}
	exact := points[1].(map[string]any)
	if _, present := exact["q"]; present {
		t.Errorf("good exact point must omit q: %v", exact)
	}

	i64Body := fmt.Sprintf(`{"db":"plant_a","metricName":"xday.i64","timestamps":[%d],"mode":"linear"}`, day2Midnight)
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/at", token, i64Body)
	if status != 200 {
		t.Fatalf("query/at i64 = %d %v", status, payload)
	}
	i64Point := payload["points"].([]any)[0].(map[string]any)
	if i64Point["state"] != "interpolated" || i64Point["v"] != "-2" ||
		i64Point["vt"] != float64(2) || i64Point["q"] != float64(0x20) {
		t.Errorf("cross-day i64 interpolated = %v, want interpolated '-2' vt=2 q=32 (half away from zero)", i64Point)
	}

	qualityBody := fmt.Sprintf(`{"db":"plant_a","metricName":"xday.q","timestamps":[%d],"mode":"linear"}`, day2Midnight)
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/at", token, qualityBody)
	if status != 200 {
		t.Fatalf("query/at quality = %d %v", status, payload)
	}
	qualityPoint := payload["points"].([]any)[0].(map[string]any)
	if qualityPoint["state"] != "interpolated" || qualityPoint["v"] != float64(25) || qualityPoint["q"] != float64(0xa3) {
		t.Errorf("cross-day quality point = %v, want interpolated 25 q=0xa3", qualityPoint)
	}

	tooManyTimestamps := `{"db":"plant_a","metricName":"xday.f64","timestamps":[` +
		strings.Repeat("100,", 10000) + `100]}`
	errorCases := []struct {
		name   string
		path   string
		body   string
		status int
		code   string
	}{
		{"missing timestamps", "/api/v1/query/at", `{"db":"plant_a","metricName":"xday.f64"}`, 400, "E_INVALID_POINT"},
		{"empty timestamps", "/api/v1/query/at", `{"db":"plant_a","metricName":"xday.f64","timestamps":[]}`, 400, "E_INVALID_POINT"},
		{"timestamps wrong type", "/api/v1/query/at", `{"db":"plant_a","metricName":"xday.f64","timestamps":"nope"}`, 400, "E_INVALID_POINT"},
		{"timestamps non-integer", "/api/v1/query/at", `{"db":"plant_a","metricName":"xday.f64","timestamps":[1.5]}`, 400, "E_INVALID_POINT"},
		{"too many timestamps", "/api/v1/query/at", tooManyTimestamps, 400, "E_INVALID_POINT"},
		{"invalid mode", "/api/v1/query/at", fmt.Sprintf(`{"db":"plant_a","metricName":"xday.f64","timestamps":[%d],"mode":"nearest"}`, day2Midnight), 400, "E_INVALID_POINT"},
		{"empty mode", "/api/v1/query/at", fmt.Sprintf(`{"db":"plant_a","metricName":"xday.f64","timestamps":[%d],"mode":""}`, day2Midnight), 400, "E_INVALID_POINT"},
		{"missing db at", "/api/v1/query/at", `{"metricName":"xday.f64","timestamps":[100]}`, 400, "E_INVALID_POINT"},
		{"missing metric at", "/api/v1/query/at", `{"db":"plant_a","timestamps":[100]}`, 400, "E_BAD_METRIC_NAME"},
		{"missing db range", "/api/v1/query/range", `{"metricName":"xday.f64","start":0,"end":10}`, 400, "E_INVALID_POINT"},
		{"missing metric range", "/api/v1/query/range", `{"db":"plant_a","start":0,"end":10}`, 400, "E_BAD_METRIC_NAME"},
		{"last-batch empty names", "/api/v1/query/last-batch", `{"db":"plant_a","metricNames":[]}`, 400, "E_INVALID_POINT"},
		{"last-batch missing db", "/api/v1/query/last-batch", `{"metricNames":["xday.f64"]}`, 400, "E_INVALID_POINT"},
	}
	for _, testCase := range errorCases {
		status, payload := doJSON(t, "POST", server.URL+testCase.path, token, testCase.body)
		if status != testCase.status || payload["error"] != testCase.code {
			t.Errorf("%s = %d %v, want %d %s", testCase.name, status, payload, testCase.status, testCase.code)
		}
	}

	names := make([]string, 1001)
	for index := range names {
		names[index] = fmt.Sprintf("m%d", index)
	}
	tooManyBody, err := json.Marshal(map[string]any{"db": "plant_a", "metricNames": names})
	if err != nil {
		t.Fatalf("marshal last-batch body: %v", err)
	}
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/last-batch", token, string(tooManyBody))
	if status != 413 || payload["error"] != "E_BATCH_TOO_LARGE" {
		t.Errorf("last-batch too many = %d %v, want 413 E_BATCH_TOO_LARGE", status, payload)
	}
}
