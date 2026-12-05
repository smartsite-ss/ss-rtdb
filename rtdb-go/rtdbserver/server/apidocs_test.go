// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/config"
)

// fetchDocs performs one GET/HEAD against a served URL and returns the status, body and headers.
func fetchDocs(t *testing.T, method string, url string) (int, string, http.Header) {
	t.Helper()
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(raw), response.Header
}

func TestAPIDocsPageListsBothFamilies(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.Config) {
		cfg.CompatInfluxEnabled = true
		cfg.AdminEnabled = true
	})
	status, body, header := fetchDocs(t, http.MethodGet, server.URL+apiDocsPath)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d", apiDocsPath, status)
	}
	if contentType := header.Get("Content-Type"); contentType != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", contentType)
	}
	for _, want := range []string{
		`id="family-native"`,
		`id="family-influx"`,
		`id="group-observability"`,
		`id="group-influx-write"`,
		`id="get-admin"`,
		`id="unsupported"`,
		"Recognized but not implemented",
		"ss-rtdb API reference",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

func TestAPIDocsPageHidesDisabledInfluxFamily(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.Config) {
		cfg.CompatInfluxEnabled = false
	})
	_, body, _ := fetchDocs(t, http.MethodGet, server.URL+apiDocsPath)
	if !strings.Contains(body, `id="family-native"`) {
		t.Error("native family missing")
	}
	for _, unwanted := range []string{
		`id="family-influx"`,
		`class="family-card influx"`,
		`id="unsupported"`,
		`<code class="path">/api/v2/write</code>`,
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("page still advertises %q with compat.influx.enabled=false", unwanted)
		}
	}
	if !strings.Contains(body, "disabled") {
		t.Error("fact table does not report the compatibility adapter as disabled")
	}
}

func TestAPIDocsPageHidesConsoleWhenAdminDisabled(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.Config) {
		cfg.AdminEnabled = false
	})
	_, body, _ := fetchDocs(t, http.MethodGet, server.URL+apiDocsPath)
	for _, unwanted := range []string{
		`id="get-admin"`,
		`href="/admin/"`,
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("page still advertises %q with admin.enabled=false", unwanted)
		}
	}
	// The reference itself remains reachable and listed.
	for _, want := range []string{`id="get-api-docs"`, `id="get-api-docs-openapi-json"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

func TestOpenAPIJSONDocument(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.Config) {
		cfg.CompatInfluxEnabled = true
	})
	status, body, header := fetchDocs(t, http.MethodGet, server.URL+apiDocsSpecPath)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d", apiDocsSpecPath, status)
	}
	if contentType := header.Get("Content-Type"); contentType != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", contentType)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(body), &document); err != nil {
		t.Fatalf("openapi.json is not valid JSON: %v", err)
	}
	if document["openapi"] != "3.1.0" {
		t.Errorf("openapi = %v", document["openapi"])
	}
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		t.Fatal("document has no paths object")
	}
	for _, path := range []string{"/api/v1/status", "/api/v1/write", "/api/v2/write", "/api/docs/openapi.json"} {
		if _, ok := paths[path]; !ok {
			t.Errorf("paths missing %q", path)
		}
	}
	// Redirects and static hosting stay out of the machine-readable document.
	for _, path := range []string{"/", "/admin/"} {
		if _, ok := paths[path]; ok {
			t.Errorf("paths unexpectedly contains %q", path)
		}
	}
}

func TestOpenAPIJSONHidesDisabledInfluxFamily(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.Config) {
		cfg.CompatInfluxEnabled = false
	})
	_, body, _ := fetchDocs(t, http.MethodGet, server.URL+apiDocsSpecPath)
	var document map[string]any
	if err := json.Unmarshal([]byte(body), &document); err != nil {
		t.Fatalf("openapi.json is not valid JSON: %v", err)
	}
	paths, _ := document["paths"].(map[string]any)
	if _, ok := paths["/api/v2/write"]; ok {
		t.Error("paths still contains /api/v2/write with compat.influx.enabled=false")
	}
	if _, ok := paths["/api/v1/status"]; !ok {
		t.Error("paths missing /api/v1/status")
	}
}

func TestAPIDocsHeadRequests(t *testing.T) {
	server, _ := newTestServer(t, nil)
	for _, path := range []string{apiDocsPath, apiDocsSpecPath} {
		status, body, _ := fetchDocs(t, http.MethodHead, server.URL+path)
		if status != http.StatusOK {
			t.Errorf("HEAD %s = %d", path, status)
		}
		if body != "" {
			t.Errorf("HEAD %s returned a body of %d bytes", path, len(body))
		}
	}
}
