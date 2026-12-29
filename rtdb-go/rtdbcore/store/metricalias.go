// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// Metric alias mapping: `{database}/aliases.json` (read-side type-migration helper, mirrors the
// Node core/src/metric-alias.ts module). Aliases redirect queries issued with an old metric name to
// the new metric; stored segment bytes are never rewritten.
const (
	// MetricAliasesFileName is the alias file name under the database directory.
	MetricAliasesFileName = "aliases.json"
	// MetricAliasesVersion is the alias file format version written by this implementation.
	MetricAliasesVersion = 1
	// MetricAliasesMaxBytes bounds the alias file size accepted on read.
	MetricAliasesMaxBytes int64 = 4 * 1024 * 1024
	// MetricAliasMaxHops is the maximum alias chain length followed while resolving a name.
	MetricAliasMaxHops = 16
)

// MetricAliasRecord is the parsed alias document.
type MetricAliasRecord struct {
	Version  int
	Database string
	Aliases  map[string]string
}

// MetricAliasesFilePath returns `{databaseDirectory}/aliases.json`.
func MetricAliasesFilePath(databaseDirectory string) string {
	return filepath.Join(databaseDirectory, MetricAliasesFileName)
}

// EncodeMetricAliasesFile serializes the alias document canonically (sorted keys, trailing newline;
// byte-identical with the Node encoder).
func EncodeMetricAliasesFile(record MetricAliasRecord) []byte {
	keys := make([]string, 0, len(record.Aliases))
	for key := range record.Aliases {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(left, right int) bool { return keys[left] < keys[right] })
	buffer := make([]byte, 0, 64+len(keys)*32)
	buffer = append(buffer, `{"version":`...)
	buffer = strconv.AppendInt(buffer, int64(record.Version), 10)
	buffer = append(buffer, `,"database":`...)
	buffer = appendCanonicalJSONString(buffer, record.Database)
	buffer = append(buffer, `,"aliases":{`...)
	for index, key := range keys {
		if index > 0 {
			buffer = append(buffer, ',')
		}
		buffer = appendCanonicalJSONString(buffer, key)
		buffer = append(buffer, ':')
		buffer = appendCanonicalJSONString(buffer, record.Aliases[key])
	}
	buffer = append(buffer, "}}\n"...)
	return buffer
}

// normalizeAliases returns a sorted copy of the alias map.
func normalizeAliases(aliases map[string]string) map[string]string {
	keys := make([]string, 0, len(aliases))
	for key := range aliases {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(left, right int) bool { return keys[left] < keys[right] })
	ordered := make(map[string]string, len(aliases))
	for _, key := range keys {
		ordered[key] = aliases[key]
	}
	return ordered
}

// ReadMetricAliases reads and validates `{databaseDirectory}/aliases.json`; ok=false when missing,
// unreadable or invalid.
func ReadMetricAliases(databaseDirectory string, database string) (MetricAliasRecord, bool) {
	filePath := filepath.Join(databaseDirectory, MetricAliasesFileName)
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MetricAliasesMaxBytes {
		return MetricAliasRecord{}, false
	}
	content, err := os.ReadFile(filePath)
	if err != nil {
		return MetricAliasRecord{}, false
	}
	var parsed map[string]any
	if err := json.Unmarshal(content, &parsed); err != nil || parsed == nil {
		return MetricAliasRecord{}, false
	}
	return ValidateMetricAliasesRecord(parsed, database)
}

// ValidateMetricAliasesRecord validates a parsed JSON object as an alias record for database.
func ValidateMetricAliasesRecord(parsed map[string]any, database string) (MetricAliasRecord, bool) {
	if parsed == nil {
		return MetricAliasRecord{}, false
	}
	rawVersion, isNumber := parsed["version"].(float64)
	if !isNumber || int(rawVersion) != MetricAliasesVersion || rawVersion != float64(int(rawVersion)) {
		return MetricAliasRecord{}, false
	}
	recordDatabase, isString := parsed["database"].(string)
	if !isString || recordDatabase != database {
		return MetricAliasRecord{}, false
	}
	rawAliases, isObject := parsed["aliases"].(map[string]any)
	if !isObject {
		return MetricAliasRecord{}, false
	}
	aliases := make(map[string]string, len(rawAliases))
	for key, value := range rawAliases {
		if len(key) == 0 || len(key) > 512 {
			return MetricAliasRecord{}, false
		}
		target, isStringValue := value.(string)
		if !isStringValue || len(target) == 0 || len(target) > 512 || key == target {
			return MetricAliasRecord{}, false
		}
		aliases[key] = target
	}
	return MetricAliasRecord{Version: MetricAliasesVersion, Database: database, Aliases: normalizeAliases(aliases)}, true
}

// WriteMetricAliases writes `aliases.json` atomically; returns true on success.
func WriteMetricAliases(databaseDirectory string, record MetricAliasRecord) bool {
	filePath := MetricAliasesFilePath(databaseDirectory)
	content := EncodeMetricAliasesFile(record)
	if existing, err := os.ReadFile(filePath); err == nil && bytes.Equal(existing, content) {
		return true
	}
	if err := atomicWriteFile(filePath, content); err != nil {
		return false
	}
	return true
}

// ResolveMetricAlias follows `name -> target -> ...` up to MetricAliasMaxHops. Unknown names, cycles
// and over-long chains return the requested name unchanged.
func ResolveMetricAlias(aliases map[string]string, metricName string) string {
	if len(aliases) == 0 {
		return metricName
	}
	current := metricName
	visited := map[string]struct{}{}
	for hop := 0; hop < MetricAliasMaxHops; hop++ {
		next, mapped := aliases[current]
		if !mapped {
			return current
		}
		if _, seen := visited[current]; seen || next == metricName {
			return metricName
		}
		visited[current] = struct{}{}
		current = next
	}
	return metricName
}

// HasMetricAliasCycle reports whether the alias map contains a cycle.
func HasMetricAliasCycle(aliases map[string]string) bool {
	for start := range aliases {
		seen := map[string]struct{}{start: {}}
		current := start
		for hop := 0; hop < MetricAliasMaxHops+1; hop++ {
			next, mapped := aliases[current]
			if !mapped {
				break
			}
			if _, repeated := seen[next]; repeated {
				return true
			}
			seen[next] = struct{}{}
			current = next
		}
	}
	return false
}

// atomicWriteFile writes bytes through the same tmp + fsync + rename convention as the other small
// metadata files.
func atomicWriteFile(filePath string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		return err
	}
	temporary := filePath + ".tmp"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(content)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(temporary)
		if writeErr != nil {
			return writeErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	if err := os.Rename(temporary, filePath); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}
