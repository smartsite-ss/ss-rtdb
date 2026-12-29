// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package client

import (
	"context"
	"sort"
)

// BatchQueryRequest selects the metrics and primitive of QueryBatch.
type BatchQueryRequest struct {
	Op          string
	MetricNames []string
	TagFilter   map[string]string
	GroupBy     string
	Start       *int64
	End         *int64
	Limit       *int64
	Order       string
	Exact       bool
	Before      *int64
	Type        string
	WindowMs    *int64
	Timestamps  []int64
	Mode        string
}

// BatchQueryMetricResult is one metric result inside a QueryBatch group. Only the field matching
// the request Op is populated.
type BatchQueryMetricResult struct {
	MetricName string
	Series     *Series
	Point      *Point
	Count      int
	Windows    []AggregateWindowResult
	Points     []AtPoint
}

// BatchQueryGroup is one QueryBatch group (Tags is empty when GroupBy was not requested).
type BatchQueryGroup struct {
	Tags    map[string]string
	Results []BatchQueryMetricResult
}

// BatchQueryResponse is the decoded POST /api/v1/query/batch response.
type BatchQueryResponse struct {
	Op      string
	Groups  []BatchQueryGroup
	Missing []string
}

// WriteSnapshot writes one snapshot: many metrics sharing a single timestamp in one request. The
// batch is accepted or rejected as a whole (no partial success), keeping the fields aligned in time.
func (c *Client) WriteSnapshot(ctx context.Context, database string, timestamp int64, fields map[string]any) (WriteBatchResult, error) {
	if len(fields) == 0 {
		return WriteBatchResult{}, newClientError(CodeInvalidArgument, "WriteSnapshot.fields must contain at least one metric")
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	points := make([]WritePoint, 0, len(names))
	for _, name := range names {
		points = append(points, WritePoint{Metric: name, Timestamp: timestamp, Value: fields[name]})
	}
	return c.WriteBatch(ctx, database, points)
}

// QueryBatch runs one query primitive over many metrics selected by MetricNames and/or metadata
// TagFilter, optionally grouped by a metadata tag (GroupBy). Unknown metrics are reported in
// Missing instead of failing the whole request.
func (c *Client) QueryBatch(ctx context.Context, database string, request BatchQueryRequest) (BatchQueryResponse, error) {
	dbName, err := requireDatabase(database)
	if err != nil {
		return BatchQueryResponse{}, err
	}
	body := map[string]any{"db": dbName, "op": request.Op}
	if request.MetricNames != nil {
		names := make([]string, 0, len(request.MetricNames))
		for _, name := range request.MetricNames {
			metric, metricErr := requireMetric(name)
			if metricErr != nil {
				return BatchQueryResponse{}, metricErr
			}
			names = append(names, metric)
		}
		body["metricNames"] = names
	}
	if request.TagFilter != nil {
		body["tagFilter"] = request.TagFilter
	}
	if request.GroupBy != "" {
		body["groupBy"] = request.GroupBy
	}
	if request.Start != nil {
		body["start"] = *request.Start
	}
	if request.End != nil {
		body["end"] = *request.End
	}
	if request.Limit != nil {
		body["limit"] = *request.Limit
	}
	if request.Order != "" {
		body["order"] = request.Order
	}
	if request.Exact {
		body["exact"] = true
	}
	if request.Before != nil {
		body["before"] = *request.Before
	}
	if request.Type != "" {
		body["type"] = request.Type
	}
	if request.WindowMs != nil {
		body["windowMs"] = *request.WindowMs
	}
	if request.Timestamps != nil {
		body["timestamps"] = request.Timestamps
	}
	if request.Mode != "" {
		body["mode"] = request.Mode
	}
	response, err := c.request(ctx, "POST", "/api/v1/query/batch", body)
	if err != nil {
		return BatchQueryResponse{}, err
	}
	record, ok := response.(map[string]any)
	if !ok {
		return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch response body must be an object")
	}
	op, _ := record["op"].(string)
	switch op {
	case "range", "last", "count", "aggregate", "at":
	default:
		return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch response op is invalid: %v", record["op"])
	}
	rawGroups, ok := record["groups"].([]any)
	if !ok {
		return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch response body.groups must be an array")
	}
	groups := make([]BatchQueryGroup, 0, len(rawGroups))
	for _, rawGroup := range rawGroups {
		groupMap, ok := rawGroup.(map[string]any)
		if !ok {
			return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch group must be an object")
		}
		tags := map[string]string{}
		if rawTags, present := groupMap["tags"]; present && rawTags != nil {
			tagMap, ok := rawTags.(map[string]any)
			if !ok {
				return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch group.tags must be an object")
			}
			for key, value := range tagMap {
				text, isString := value.(string)
				if !isString {
					return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch group tag values must be strings")
				}
				tags[key] = text
			}
		}
		rawResults, ok := groupMap["results"].([]any)
		if !ok {
			return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch group.results must be an array")
		}
		results := make([]BatchQueryMetricResult, 0, len(rawResults))
		for _, rawResult := range rawResults {
			item, ok := rawResult.(map[string]any)
			if !ok {
				return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch result must be an object")
			}
			metricName, _ := item["metricName"].(string)
			if metricName == "" {
				return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch result.metricName must be a string")
			}
			result := BatchQueryMetricResult{MetricName: metricName}
			switch op {
			case "range":
				seriesMap, ok := item["series"].(map[string]any)
				if !ok {
					return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch result.series must be an object")
				}
				decoded, decodeErr := decodeSeries(seriesMap)
				if decodeErr != nil {
					return BatchQueryResponse{}, decodeErr
				}
				result.Series = &decoded
			case "last":
				if item["point"] != nil {
					pointMap, ok := item["point"].(map[string]any)
					if !ok {
						return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch result.point must be an object")
					}
					decoded, decodeErr := decodePoint(pointMap)
					if decodeErr != nil {
						return BatchQueryResponse{}, decodeErr
					}
					result.Point = &decoded
				}
			case "count":
				count, countErr := numberToInt64(item["count"], "query/batch result.count")
				if countErr != nil {
					return BatchQueryResponse{}, countErr
				}
				result.Count = int(count)
			case "aggregate":
				windows, ok := item["windows"].([]any)
				if !ok {
					return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch result.windows must be an array")
				}
				decoded, decodeErr := decodeAggregateWindows(windows)
				if decodeErr != nil {
					return BatchQueryResponse{}, decodeErr
				}
				result.Windows = decoded
			case "at":
				points, ok := item["points"].([]any)
				if !ok {
					return BatchQueryResponse{}, newClientError(CodeTransport, "query/batch result.points must be an array")
				}
				decoded, decodeErr := decodeAtPoints(points)
				if decodeErr != nil {
					return BatchQueryResponse{}, decodeErr
				}
				result.Points = decoded
			}
			results = append(results, result)
		}
		groups = append(groups, BatchQueryGroup{Tags: tags, Results: results})
	}
	missing := make([]string, 0)
	if rawMissing, ok := record["missing"].([]any); ok {
		for _, value := range rawMissing {
			if text, isString := value.(string); isString {
				missing = append(missing, text)
			}
		}
	}
	return BatchQueryResponse{Op: op, Groups: groups, Missing: missing}, nil
}
