// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEmbeddedMetricsMatchesCanonicalJSON guards the shared metric catalog: the embedded copy must stay
// byte-identical to the canonical shared file at spec/api/metrics.json. The check is skipped when the
// test runs outside the repository, where the spec tree is absent.
func TestEmbeddedMetricsMatchesCanonicalJSON(t *testing.T) {
	canonicalPath := filepath.Join("..", "..", "..", "spec", "api", "metrics.json")
	canonical, err := os.ReadFile(canonicalPath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skipf("canonical %s not found; skipping the cross-runtime catalog check", canonicalPath)
		}
		t.Fatalf("read %s: %v", canonicalPath, err)
	}
	if !bytes.Equal(metricsJSON, canonical) {
		t.Fatalf("embedded metrics.json differs from %s; run `npm run sync:api-contracts` in rtdb-node", canonicalPath)
	}
}

// TestMetricsOutputMatchesCatalog renders /metrics and asserts the emitted families are exactly the
// catalog entries flagged for Go, using their Go HELP / TYPE metadata.
func TestMetricsOutputMatchesCatalog(t *testing.T) {
	server, _ := newTestServer(t, nil)
	response, err := http.Get(server.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read /metrics: %v", err)
	}

	helps := map[string]string{}
	types := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "# HELP ") {
			if name, help, ok := strings.Cut(strings.TrimPrefix(line, "# HELP "), " "); ok {
				helps[name] = help
			}
			continue
		}
		if strings.HasPrefix(line, "# TYPE ") {
			if name, kind, ok := strings.Cut(strings.TrimPrefix(line, "# TYPE "), " "); ok {
				types[name] = kind
			}
		}
	}

	for name, help := range helps {
		entry, ok := metricCatalogByName[name]
		if !ok {
			t.Errorf("emitted metric %q is missing from metrics.json", name)
			continue
		}
		if !entry.collectsGo() {
			t.Errorf("emitted metric %q is not flagged for the Go runtime", name)
		}
		if help != entry.goHelpText() {
			t.Errorf("HELP drifted for %q: got %q, want %q", name, help, entry.goHelpText())
		}
		if types[name] != entry.goTypeText() {
			t.Errorf("TYPE drifted for %q: got %q, want %q", name, types[name], entry.goTypeText())
		}
	}

	for _, entry := range metricCatalog.Metrics {
		if entry.collectsGo() {
			if _, ok := helps[entry.Name]; !ok {
				t.Errorf("catalog entry %q is flagged for Go but not emitted", entry.Name)
			}
		} else if _, ok := helps[entry.Name]; ok {
			t.Errorf("catalog entry %q is Node-only but was emitted by Go", entry.Name)
		}
	}
}
