// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"os"
	"path/filepath"
	"testing"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
)

func TestQueryBatchTagIndexAndAliasAwareFiltering(t *testing.T) {
	server, cfg := newTestServer(t, nil)
	token := loginToken(t, server.URL, "admin", "admin-password")
	writeBody := `[
		{"metricName":"station.kwh.new","timestamp":1797984000000,"value":5},
		{"metricName":"station.temp.new","timestamp":1797984000000,"value":20}
	]`
	if status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant", token, writeBody); status != 200 {
		t.Fatalf("write status = %d body = %v", status, payload)
	}
	metadataBody := `{"metrics":[
		{"name":"station.kwh.new","tags":{"site":"A","kind":"kwh"}},
		{"name":"station.temp.new","tags":{"site":"B"}}
	]}`
	if status, payload := doJSON(t, "PUT", server.URL+"/api/v1/metrics/plant/metadata", token, metadataBody); status != 200 {
		t.Fatalf("metadata status = %d body = %v", status, payload)
	}
	directory := filepath.Join(cfg.DataDir, "plant")
	if _, err := os.Stat(store.TagIndexFilePath(directory)); err != nil {
		t.Fatalf("tag-index.json not written by metadata update: %v", err)
	}
	if err := os.Remove(store.TagIndexFilePath(directory)); err != nil {
		t.Fatalf("remove tag index: %v", err)
	}
	if !store.WriteMetricAliases(directory, store.MetricAliasRecord{
		Version:  store.MetricAliasesVersion,
		Database: "plant",
		Aliases:  map[string]string{"station.kwh.old": "station.kwh.new"},
	}) {
		t.Fatal("write aliases failed")
	}

	status, tagOnly := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"last","tagFilter":{"site":"A"}}`)
	if status != 200 {
		t.Fatalf("tag-only status = %d body = %v", status, tagOnly)
	}
	groups := tagOnly["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("tag-only groups = %v", tagOnly["groups"])
	}
	results := groups[0].(map[string]any)["results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["metricName"] != "station.kwh.new" {
		t.Fatalf("tag-only results = %v", results)
	}
	if _, err := os.Stat(store.TagIndexFilePath(directory)); err != nil {
		t.Fatalf("tag-index.json not rebuilt by tag-only query: %v", err)
	}

	status, aliasFiltered := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"count","metricNames":["station.kwh.old","station.temp.new"],`+
			`"tagFilter":{"kind":"kwh"},"start":1797984000000,"end":1797984000000,"exact":true}`)
	if status != 200 {
		t.Fatalf("alias filtered status = %d body = %v", status, aliasFiltered)
	}
	if missing, ok := aliasFiltered["missing"].([]any); !ok || len(missing) != 0 {
		t.Fatalf("alias filtered missing = %v", aliasFiltered["missing"])
	}
	aliasResults := aliasFiltered["groups"].([]any)[0].(map[string]any)["results"].([]any)
	if len(aliasResults) != 1 {
		t.Fatalf("alias filtered results = %v", aliasResults)
	}
	aliasEntry := aliasResults[0].(map[string]any)
	if aliasEntry["metricName"] != "station.kwh.old" || aliasEntry["count"].(float64) != 1 {
		t.Fatalf("alias filtered entry = %v", aliasEntry)
	}

	metadataUpdate := `{"metrics":[{"name":"station.temp.new","tags":{"site":"A"}}]}`
	if status, payload := doJSON(t, "PUT", server.URL+"/api/v1/metrics/plant/metadata", token, metadataUpdate); status != 200 {
		t.Fatalf("metadata update status = %d body = %v", status, payload)
	}
	status, refreshed := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"last","tagFilter":{"site":"A"}}`)
	if status != 200 {
		t.Fatalf("refreshed status = %d body = %v", status, refreshed)
	}
	refreshedResults := refreshed["groups"].([]any)[0].(map[string]any)["results"].([]any)
	if len(refreshedResults) != 2 ||
		refreshedResults[0].(map[string]any)["metricName"] != "station.kwh.new" ||
		refreshedResults[1].(map[string]any)["metricName"] != "station.temp.new" {
		t.Fatalf("refreshed results = %v", refreshedResults)
	}
}

// The GET/PUT metadata HTTP payload must use lowercase field names, matching the API contract and
// the Web console (Node's listMetricMetadata / updateMetricMetadata emit the same lowercase keys).
func TestMetricMetadataHTTPUsesLowercaseFields(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "admin", "admin-password")
	writeBody := `[{"metricName":"dev.tag","timestamp":1797984000000,"value":1,"name":"Device A.Power"}]`
	if status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant", token, writeBody); status != 200 {
		t.Fatalf("write status = %d body = %v", status, payload)
	}
	status, payload := doJSON(t, "GET", server.URL+"/api/v1/metrics/plant/metadata", token, "")
	if status != 200 {
		t.Fatalf("metadata status = %d body = %v", status, payload)
	}
	entry := payload["metrics"].([]any)[0].(map[string]any)
	if entry["name"] != "dev.tag" || entry["label"] != "Device A.Power" || entry["valueType"] == nil {
		t.Fatalf("lowercase metadata fields missing: %v", entry)
	}
	if _, ok := entry["Label"]; ok {
		t.Fatalf("unexpected capitalized field in metadata response: %v", entry)
	}
}
