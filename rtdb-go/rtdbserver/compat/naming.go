// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Bucket → database normalization and the metric-name folding of the Influx compatibility layer
// (`measurement|field[|tag=value...]`, `|` separated, tag keys sorted, per-component escaping).
// Go counterpart of rtdb-node packages/server/src/compat/influx/naming.ts.

package compat

import (
	"regexp"
	"sort"
	"strings"
)

var validDatabaseName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,62}$`)

// resolveBucketDatabase normalizes an InfluxDB bucket name into a database name: valid names pass
// through; otherwise invalid characters become `_`, a missing leading letter gains the `b_` prefix
// and the result is capped at 63 bytes. Case is never changed.
func resolveBucketDatabase(bucket string) string {
	if validDatabaseName.MatchString(bucket) {
		return bucket
	}
	normalized := invalidBucketChars.ReplaceAllString(bucket, "_")
	if !validDatabaseName.MatchString(normalized) {
		normalized = "b_" + normalized
	}
	if len(normalized) > 63 {
		normalized = normalized[:63]
	}
	if normalized == "" {
		normalized = "b_bucket"
	}
	return normalized
}

var invalidBucketChars = regexp.MustCompile(`[^a-zA-Z0-9_]`)

// escapeComponent escapes the folding metacharacters of one name component (`\` first).
func escapeComponent(component string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `|`, `\|`, `=`, `\=`)
	return replacer.Replace(component)
}

// foldMetricName builds `prefix + measurement|field[|key=value...]`. Tag keys are sorted ascending;
// tagFolding=ignore drops the tag set (the caller counts them); fieldFolding=reject must be
// rejected by the caller before reaching here.
func foldMetricName(prefix string, measurement string, field string, tags map[string]string, foldTags bool) string {
	parts := make([]string, 0, 2+len(tags))
	parts = append(parts, escapeComponent(measurement), escapeComponent(field))
	if foldTags {
		keys := make([]string, 0, len(tags))
		for key := range tags {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			parts = append(parts, escapeComponent(key)+"="+escapeComponent(tags[key]))
		}
	}
	return prefix + strings.Join(parts, "|")
}

// unfoldMetricName reverses the folding. A metric that is not a folded compat name (wrong prefix,
// too few segments, empty measurement/field, malformed tag segment) returns false — such metrics
// are invisible to InfluxQL and count as unmappedMetrics.
func unfoldMetricName(prefix string, name string) (measurement string, field string, tags map[string]string, ok bool) {
	if prefix != "" && !strings.HasPrefix(name, prefix) {
		return "", "", nil, false
	}
	body := strings.TrimPrefix(name, prefix)
	if body == "" {
		return "", "", nil, false
	}
	parts := splitUnescaped(body, '|')
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", nil, false
	}
	tags = map[string]string{}
	for _, segment := range parts[2:] {
		equals := indexUnescaped(segment, '=')
		if equals <= 0 {
			return "", "", nil, false
		}
		tags[unescapeComponent(segment[:equals])] = unescapeComponent(segment[equals+1:])
	}
	return unescapeComponent(parts[0]), unescapeComponent(parts[1]), tags, true
}

// splitUnescaped splits on separator occurrences that are not backslash-escaped.
func splitUnescaped(text string, separator byte) []string {
	parts := []string{}
	current := strings.Builder{}
	escaped := false
	for index := 0; index < len(text); index++ {
		character := text[index]
		if escaped {
			current.WriteByte(character)
			escaped = false
			continue
		}
		if character == '\\' {
			current.WriteByte(character)
			escaped = true
			continue
		}
		if character == separator {
			parts = append(parts, current.String())
			current.Reset()
			continue
		}
		current.WriteByte(character)
	}
	parts = append(parts, current.String())
	return parts
}

// indexUnescaped returns the index of the first non-escaped separator (or -1).
func indexUnescaped(text string, separator byte) int {
	escaped := false
	for index := 0; index < len(text); index++ {
		character := text[index]
		if escaped {
			escaped = false
			continue
		}
		if character == '\\' {
			escaped = true
			continue
		}
		if character == separator {
			return index
		}
	}
	return -1
}

// unescapeComponent resolves the `\X` escapes of one folded component.
func unescapeComponent(text string) string {
	var out strings.Builder
	escaped := false
	for index := 0; index < len(text); index++ {
		character := text[index]
		if escaped {
			out.WriteByte(character)
			escaped = false
			continue
		}
		if character == '\\' && index+1 < len(text) {
			escaped = true
			continue
		}
		out.WriteByte(character)
	}
	if escaped {
		out.WriteByte('\\')
	}
	return out.String()
}
