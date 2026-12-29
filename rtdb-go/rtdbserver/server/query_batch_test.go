// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"testing"
)

func TestQueryBatchFiltersGroupsAndToleratesMissing(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "admin", "admin-password")
	writeBody := `[
		{"metricName":"station.a.kwh","timestamp":1797984000000,"value":1.5},
		{"metricName":"station.a.kwh","timestamp":1797984001000,"value":2.5},
		{"metricName":"station.b.kwh","timestamp":1797984000000,"value":10},
		{"metricName":"station.c.temp","timestamp":1797984000000,"value":20}
	]`
	if status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant", token, writeBody); status != 200 {
		t.Fatalf("write status = %d body = %v", status, payload)
	}
	metadataBody := `{"metrics":[
		{"name":"station.a.kwh","tags":{"site":"A"}},
		{"name":"station.b.kwh","tags":{"site":"B"}},
		{"name":"station.c.temp","tags":{"site":"A"}}
	]}`
	if status, payload := doJSON(t, "PUT", server.URL+"/api/v1/metrics/plant/metadata", token, metadataBody); status != 200 {
		t.Fatalf("metadata status = %d body = %v", status, payload)
	}

	status, filtered := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"range","tagFilter":{"site":"A"},"start":1797984000000,"end":1797984005000}`)
	if status != 200 {
		t.Fatalf("filtered status = %d body = %v", status, filtered)
	}
	if filtered["op"] != "range" {
		t.Fatalf("op = %v", filtered["op"])
	}
	groups, ok := filtered["groups"].([]any)
	if !ok || len(groups) != 1 {
		t.Fatalf("groups = %v", filtered["groups"])
	}
	firstGroup := groups[0].(map[string]any)
	results := firstGroup["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("results = %v", results)
	}
	if results[0].(map[string]any)["metricName"] != "station.a.kwh" ||
		results[1].(map[string]any)["metricName"] != "station.c.temp" {
		t.Fatalf("metric order = %v", results)
	}
	if missing := filtered["missing"].([]any); len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}

	status, grouped := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"count","metricNames":["station.a.kwh","station.b.kwh","station.c.temp","missing.metric"],`+
			`"groupBy":"site","start":1797984000000,"end":1797984005000,"exact":true}`)
	if status != 200 {
		t.Fatalf("grouped status = %d body = %v", status, grouped)
	}
	if missing := grouped["missing"].([]any); len(missing) != 1 || missing[0] != "missing.metric" {
		t.Fatalf("missing = %v", grouped["missing"])
	}
	groups = grouped["groups"].([]any)
	if len(groups) != 2 {
		t.Fatalf("group count = %d", len(groups))
	}
	groupA := groups[0].(map[string]any)
	if groupA["tags"].(map[string]any)["site"] != "A" {
		t.Fatalf("group A tags = %v", groupA["tags"])
	}
	resultsA := groupA["results"].([]any)
	if len(resultsA) != 2 || resultsA[0].(map[string]any)["count"].(float64) != 2 ||
		resultsA[1].(map[string]any)["count"].(float64) != 1 {
		t.Fatalf("group A results = %v", resultsA)
	}
	groupB := groups[1].(map[string]any)
	if groupB["tags"].(map[string]any)["site"] != "B" {
		t.Fatalf("group B tags = %v", groupB["tags"])
	}

	status, aggregate := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"aggregate","metricNames":["station.a.kwh"],"start":1797984000000,"end":1797984005000,"type":"avg","windowMs":5000}`)
	if status != 200 {
		t.Fatalf("aggregate status = %d body = %v", status, aggregate)
	}
	windows := aggregate["groups"].([]any)[0].(map[string]any)["results"].([]any)[0].(map[string]any)["windows"].([]any)
	if len(windows) < 1 {
		t.Fatalf("windows = %v", windows)
	}

	status, at := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"at","metricNames":["station.a.kwh"],"timestamps":[1797984000000,1797984001000]}`)
	if status != 200 {
		t.Fatalf("at status = %d body = %v", status, at)
	}
	points := at["groups"].([]any)[0].(map[string]any)["results"].([]any)[0].(map[string]any)["points"].([]any)
	if len(points) != 2 {
		t.Fatalf("points = %v", points)
	}

	status, last := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"last","metricNames":["station.a.kwh"]}`)
	if status != 200 {
		t.Fatalf("last status = %d body = %v", status, last)
	}
	point := last["groups"].([]any)[0].(map[string]any)["results"].([]any)[0].(map[string]any)["point"].(map[string]any)
	if point["v"].(float64) != 2.5 {
		t.Fatalf("last point = %v", point)
	}
}

func TestQueryBatchValidation(t *testing.T) {
	server, _ := newTestServer(t, nil)
	token := loginToken(t, server.URL, "admin", "admin-password")
	if status, payload := doJSON(t, "POST", server.URL+"/api/v1/write?db=plant", token,
		`[{"metricName":"station.a.kwh","timestamp":1797984000000,"value":1}]`); status != 200 {
		t.Fatalf("write status = %d body = %v", status, payload)
	}
	status, payload := doJSON(t, "POST", server.URL+"/api/v1/query/batch", token, `{"db":"plant","op":"last"}`)
	if status != 400 || payload["error"] != "E_INVALID_POINT" {
		t.Fatalf("missing selector = %d %v", status, payload)
	}
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"raw","metricNames":["station.a.kwh"]}`)
	if status != 400 || payload["error"] != "E_INVALID_POINT" {
		t.Fatalf("bad op = %d %v", status, payload)
	}
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"last","tagFilter":{"site":1}}`)
	if status != 400 || payload["error"] != "E_INVALID_POINT" {
		t.Fatalf("bad tagFilter = %d %v", status, payload)
	}
	status, payload = doJSON(t, "POST", server.URL+"/api/v1/query/batch", token,
		`{"db":"plant","op":"range","metricNames":["station.a.kwh"]}`)
	if status != 400 || payload["error"] != "E_INVALID_RANGE" {
		t.Fatalf("missing range = %d %v", status, payload)
	}
}
