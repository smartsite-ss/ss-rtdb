// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"net/http"
	"sort"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/types"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/protocol"
)

// handleQueryBatch implements POST /api/v1/query/batch (mirrors the Node handler):
// one query primitive (`op`: range / last / count / aggregate / at) over many metrics selected
// by explicit `metricNames` and/or metadata `tagFilter`, optionally grouped by one metadata tag
// (`groupBy`). Unknown metrics are listed in `missing` instead of failing the whole batch.
func (s *Server) handleQueryBatch(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		Database    *string        `json:"db"`
		Op          *string        `json:"op"`
		MetricNames []string       `json:"metricNames"`
		TagFilter   map[string]any `json:"tagFilter"`
		GroupBy     *string        `json:"groupBy"`
		Start       *int64         `json:"start"`
		End         *int64         `json:"end"`
		Limit       *int64         `json:"limit"`
		Order       *string        `json:"order"`
		Exact       *bool          `json:"exact"`
		Type        *string        `json:"type"`
		WindowMs    *int64         `json:"windowMs"`
		Timestamps  []int64        `json:"timestamps"`
		Mode        *string        `json:"mode"`
		Before      *int64         `json:"before"`
	}
	if !s.decodeJSONBody(writer, request, &body) {
		return
	}
	database, ok := requireQueryDatabase(writer, body.Database)
	if !ok {
		return
	}

	op := ""
	if body.Op != nil {
		op = *body.Op
	}
	switch op {
	case "range", "last", "count", "aggregate", "at":
	default:
		writeError(writer, protocol.NewError("E_INVALID_POINT",
			"query/batch body.op must be one of range|last|count|aggregate|at: %s", op))
		return
	}

	var (
		rangeOptions     types.RangeOptions
		countOptions     types.CountOptions
		aggregateOptions types.AggregateOptions
		atOptions        types.AtOptions
	)
	switch op {
	case "range":
		if body.Start == nil || body.End == nil {
			writeError(writer, protocol.NewError("E_INVALID_RANGE",
				"Missing required fields: %s", requireFields(field{"start", body.Start != nil}, field{"end", body.End != nil})))
			return
		}
		rangeOptions = types.RangeOptions{Start: *body.Start, End: *body.End}
		if body.Limit != nil && *body.Limit > 0 {
			rangeOptions.Limit = int(*body.Limit)
		}
		if body.Order != nil {
			if *body.Order != "asc" && *body.Order != "desc" {
				writeError(writer, protocol.NewError("E_INVALID_RANGE",
					"Invalid order: %s (should be asc|desc)", *body.Order))
				return
			}
			rangeOptions.Order = *body.Order
		}
	case "last":
	case "count":
		if body.Start == nil || body.End == nil {
			writeError(writer, protocol.NewError("E_INVALID_RANGE",
				"Missing required fields: %s", requireFields(field{"start", body.Start != nil}, field{"end", body.End != nil})))
			return
		}
		countOptions = types.CountOptions{Start: *body.Start, End: *body.End, Exact: body.Exact != nil && *body.Exact}
	case "aggregate":
		if body.Start == nil || body.End == nil || body.Type == nil || body.WindowMs == nil {
			writeError(writer, protocol.NewError("E_INVALID_RANGE",
				"Missing required fields: %s", requireFields(
					field{"start", body.Start != nil},
					field{"end", body.End != nil},
					field{"type", body.Type != nil},
					field{"windowMs", body.WindowMs != nil},
				)))
			return
		}
		switch *body.Type {
		case "avg", "sum", "min", "max", "count", "last":
		default:
			writeError(writer, protocol.NewError("E_INVALID_RANGE",
				"Invalid aggregate type: %s (should be avg|sum|min|max|count|last)", *body.Type))
			return
		}
		aggregateOptions = types.AggregateOptions{Start: *body.Start, End: *body.End, Type: *body.Type, WindowMs: *body.WindowMs}
	case "at":
		if body.Timestamps == nil {
			writeError(writer, protocol.NewError("E_INVALID_POINT",
				"query/batch body.timestamps must be an integer array"))
			return
		}
		if body.Mode != nil {
			if *body.Mode != "step" && *body.Mode != "linear" {
				writeError(writer, protocol.NewError("E_INVALID_POINT",
					"Invalid interpolation mode: %s (should be step|linear)", *body.Mode))
				return
			}
			atOptions.Mode = *body.Mode
		}
		atOptions.Timestamps = body.Timestamps
	}

	var tagFilter [][2]string
	hasTagFilter := body.TagFilter != nil
	if hasTagFilter {
		if len(body.TagFilter) == 0 {
			writeError(writer, protocol.NewError("E_INVALID_POINT",
				"query/batch body.tagFilter must contain at least one tag"))
			return
		}
		keys := make([]string, 0, len(body.TagFilter))
		for key := range body.TagFilter {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value, isString := body.TagFilter[key].(string)
			if key == "" || !isString {
				writeError(writer, protocol.NewError("E_INVALID_POINT",
					"query/batch body.tagFilter.%s must be a string", key))
				return
			}
			tagFilter = append(tagFilter, [2]string{key, value})
		}
	}
	groupBy := ""
	hasGroupBy := body.GroupBy != nil
	if hasGroupBy {
		if *body.GroupBy == "" {
			writeError(writer, protocol.NewError("E_INVALID_POINT",
				"query/batch body.groupBy must be a non-empty string"))
			return
		}
		groupBy = *body.GroupBy
	}

	hasMetricNames := body.MetricNames != nil
	if !hasMetricNames && !hasTagFilter {
		writeError(writer, protocol.NewError("E_INVALID_POINT",
			"query/batch requires body.metricNames or body.tagFilter"))
		return
	}
	if hasMetricNames {
		if len(body.MetricNames) == 0 {
			writeError(writer, protocol.NewError("E_INVALID_POINT",
				"query/batch body.metricNames must be a non-empty string array"))
			return
		}
		if len(body.MetricNames) > types.MaxQueryLastMetrics {
			writeError(writer, protocol.NewError("E_BATCH_TOO_LARGE",
				"query/batch accepts at most %d metric names per call (got %d)",
				types.MaxQueryLastMetrics, len(body.MetricNames)))
			return
		}
		for index, name := range body.MetricNames {
			if name == "" {
				writeError(writer, protocol.NewError("E_INVALID_POINT",
					"query/batch body.metricNames[%d] must be a string", index))
				return
			}
		}
	}

	if !s.requireDatabaseExists(writer, request, database) {
		return
	}
	// Metadata (tags / groupBy) is only needed for groupBy or tag-filtering explicit names; a tag-only
	// selection is served by the persistent inverted tag index (tag-index.json, rebuilt on demand).
	needsMetadata := hasGroupBy || (hasMetricNames && hasTagFilter)
	var metadata []store.DatabaseMetricInfo
	var err error
	if needsMetadata {
		metadata, err = s.engine.ListMetricMetadata(request.Context(), database)
		if err != nil {
			writeError(writer, err)
			return
		}
	}
	metadataByName := make(map[string]store.DatabaseMetricInfo, len(metadata))
	for _, item := range metadata {
		metadataByName[item.Name] = item
	}
	resolveAlias := func(name string) string { return s.engine.ResolveMetricAlias(database, name) }
	matchesTagFilter := func(name string) bool {
		if !hasTagFilter {
			return true
		}
		tags, found := metadataByName[resolveAlias(name)]
		if !found {
			tags, found = metadataByName[name]
		}
		if !found {
			return false
		}
		for _, entry := range tagFilter {
			if tags.Tags[entry[0]] != entry[1] {
				return false
			}
		}
		return true
	}

	var metricNames []string
	if hasMetricNames {
		for _, name := range body.MetricNames {
			if hasTagFilter && !matchesTagFilter(name) {
				continue
			}
			metricNames = append(metricNames, name)
		}
	} else {
		metricNames, err = s.engine.ListMetricNamesByTags(request.Context(), database, tagFilter)
		if err != nil {
			writeError(writer, err)
			return
		}
	}
	if len(metricNames) > types.MaxQueryLastMetrics {
		writeError(writer, protocol.NewError("E_BATCH_TOO_LARGE",
			"query/batch matched %d metrics, exceeding the limit of %d; narrow tagFilter",
			len(metricNames), types.MaxQueryLastMetrics))
		return
	}

	missing := make([]string, 0)
	existingNames := make([]string, 0, len(metricNames))
	for _, metricName := range metricNames {
		exists, existsErr := s.engine.HasMetric(request.Context(), database, metricName)
		if existsErr != nil {
			writeError(writer, existsErr)
			return
		}
		if exists {
			existingNames = append(existingNames, metricName)
		} else {
			missing = append(missing, metricName)
		}
	}

	resultsByGroup := make(map[string][]map[string]any)
	groupTags := make(map[string]map[string]string)
	for _, metricName := range existingNames {
		groupValue := ""
		if hasGroupBy {
			if item, found := metadataByName[resolveAlias(metricName)]; found {
				groupValue = item.Tags[groupBy]
			} else if item, found := metadataByName[metricName]; found {
				groupValue = item.Tags[groupBy]
			}
		}
		if _, created := resultsByGroup[groupValue]; !created {
			tags := map[string]string{}
			if hasGroupBy {
				tags[groupBy] = groupValue
			}
			groupTags[groupValue] = tags
			resultsByGroup[groupValue] = make([]map[string]any, 0)
		}
		var result map[string]any
		switch op {
		case "range":
			series, queryErr := s.engine.QueryRange(request.Context(), database, metricName, rangeOptions)
			if queryErr != nil {
				writeError(writer, queryErr)
				return
			}
			result = map[string]any{"metricName": metricName, "series": protocol.EncodeSeries(series)}
		case "last":
			point, queryErr := s.engine.QueryLast(request.Context(), database, metricName, types.LastOptions{Before: body.Before})
			if queryErr != nil {
				writeError(writer, queryErr)
				return
			}
			var encodedPoint any
			if point != nil {
				encodedPoint = protocol.EncodePoint(*point)
			}
			result = map[string]any{"metricName": metricName, "point": encodedPoint}
		case "count":
			count, queryErr := s.engine.QueryCount(request.Context(), database, metricName, countOptions)
			if queryErr != nil {
				writeError(writer, queryErr)
				return
			}
			result = map[string]any{"metricName": metricName, "count": count}
		case "aggregate":
			windows, queryErr := s.engine.QueryAggregate(request.Context(), database, metricName, aggregateOptions)
			if queryErr != nil {
				writeError(writer, queryErr)
				return
			}
			result = map[string]any{"metricName": metricName, "windows": protocol.EncodeAggregateWindows(windows)}
		default:
			points, queryErr := s.engine.QueryAt(request.Context(), database, metricName, atOptions)
			if queryErr != nil {
				writeError(writer, queryErr)
				return
			}
			result = map[string]any{"metricName": metricName, "points": protocol.EncodeAtPoints(points)}
		}
		resultsByGroup[groupValue] = append(resultsByGroup[groupValue], result)
	}

	groupKeys := make([]string, 0, len(resultsByGroup))
	for key := range resultsByGroup {
		groupKeys = append(groupKeys, key)
	}
	sort.Strings(groupKeys)
	groups := make([]map[string]any, 0, len(groupKeys))
	for _, key := range groupKeys {
		groups = append(groups, map[string]any{
			"tags":    groupTags[key],
			"results": resultsByGroup[key],
		})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"op": op, "groups": groups, "missing": missing})
}
