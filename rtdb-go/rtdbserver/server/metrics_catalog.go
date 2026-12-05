// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package server: shared Prometheus metric catalog.
//
// metrics.json is the canonical catalog maintained in spec/api/metrics.json and copied here verbatim by
// `npm run sync:api-contracts`. The Go `/metrics` handler takes metric names, HELP text and TYPE from
// this document; entries whose `runtimes` does not contain "go" are never emitted.
// `npm run check:api-contracts` fails when the copies drift apart.

package server

import (
	_ "embed"
	"encoding/json"
)

// metricCatalogEntry mirrors one element of `metrics[]` in metrics.json.
type metricCatalogEntry struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Help     string   `json:"help"`
	Labels   []string `json:"labels"`
	Runtimes []string `json:"runtimes"`
	GoHelp   string   `json:"goHelp"`
	GoType   string   `json:"goType"`
	GoNote   string   `json:"goNote"`
}

// collectsGo reports whether the Go runtime emits this metric.
func (entry metricCatalogEntry) collectsGo() bool {
	for _, runtime := range entry.Runtimes {
		if runtime == "go" {
			return true
		}
	}
	return false
}

// goHelpText returns the Go HELP text (Go-specific override, then the shared text).
func (entry metricCatalogEntry) goHelpText() string {
	if entry.GoHelp != "" {
		return entry.GoHelp
	}
	return entry.Help
}

// goTypeText returns the Go TYPE (Go-specific override, then the shared type).
func (entry metricCatalogEntry) goTypeText() string {
	if entry.GoType != "" {
		return entry.GoType
	}
	return entry.Type
}

// metricCatalogDocument mirrors the top-level metrics.json shape.
type metricCatalogDocument struct {
	SpecVersion string               `json:"specVersion"`
	Metrics     []metricCatalogEntry `json:"metrics"`
}

//go:embed metrics.json
var metricsJSON []byte

// metricCatalog is the decoded document, read once at package initialization.
var metricCatalog = decodeMetricCatalog()

// metricCatalogByName indexes the catalog by metric name.
var metricCatalogByName = indexMetricCatalog()

// decodeMetricCatalog decodes the embedded catalog; malformed content is a build defect.
func decodeMetricCatalog() metricCatalogDocument {
	var document metricCatalogDocument
	if err := json.Unmarshal(metricsJSON, &document); err != nil {
		panic("server: cannot decode embedded metrics.json: " + err.Error())
	}
	return document
}

// indexMetricCatalog builds the name -> entry lookup.
func indexMetricCatalog() map[string]metricCatalogEntry {
	index := make(map[string]metricCatalogEntry, len(metricCatalog.Metrics))
	for _, entry := range metricCatalog.Metrics {
		index[entry.Name] = entry
	}
	return index
}

// goMetricEntry returns the catalog entry for a metric the Go runtime emits. A missing entry or an
// entry not flagged for Go is a programming error and panics, so a typo cannot silently ship.
func goMetricEntry(name string) metricCatalogEntry {
	entry, ok := metricCatalogByName[name]
	if !ok {
		panic("server: metric " + name + " is missing from metrics.json")
	}
	if !entry.collectsGo() {
		panic("server: metric " + name + " is not collected by the Go runtime")
	}
	return entry
}
