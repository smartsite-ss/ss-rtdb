// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	rtdberrors "smartsite.top/ss-rtdb/rtdb-go/rtdbcore/errors"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/lock"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore/store"
)

// MetricAliasSummary is the `alias` payload (fields match the Node CLI).
type MetricAliasSummary struct {
	Database string            `json:"database"`
	Old      string            `json:"old,omitempty"`
	New      string            `json:"new,omitempty"`
	Removed  *bool             `json:"removed,omitempty"`
	Aliases  map[string]string `json:"aliases"`
}

// ListMetricAliases reads the database's aliases.json (read-only, no data root lock).
func ListMetricAliases(dataDir string, database string) (MetricAliasSummary, error) {
	directory, err := requireAliasDatabaseDirectory(dataDir, database)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	record, err := readAliasesOrThrow(directory, database)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	return MetricAliasSummary{Database: database, Aliases: record.Aliases}, nil
}

// SetMetricAlias records one alias `old -> target` offline under the data root lock.
func SetMetricAlias(dataDir string, database string, oldName string, targetName string) (MetricAliasSummary, error) {
	if err := validateAliasName(oldName, "source"); err != nil {
		return MetricAliasSummary{}, err
	}
	if err := validateAliasName(targetName, "target"); err != nil {
		return MetricAliasSummary{}, err
	}
	if oldName == targetName {
		return MetricAliasSummary{}, rtdberrors.New(rtdberrors.CodeInvalidPoint, "Alias source and target must differ")
	}
	directory, err := requireAliasDatabaseDirectory(dataDir, database)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	absoluteDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	dataRootLock, err := lock.New(absoluteDataDir)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	if _, err := dataRootLock.Acquire(); err != nil {
		return MetricAliasSummary{}, err
	}
	defer func() { _ = dataRootLock.Release() }()

	record, err := readAliasesOrThrow(directory, database)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	aliases := make(map[string]string, len(record.Aliases)+1)
	for key, value := range record.Aliases {
		aliases[key] = value
	}
	aliases[oldName] = targetName
	if store.HasMetricAliasCycle(aliases) {
		return MetricAliasSummary{}, rtdberrors.New(rtdberrors.CodeInvalidPoint,
			"Alias %s -> %s would create a cycle", oldName, targetName)
	}
	next := store.MetricAliasRecord{Version: store.MetricAliasesVersion, Database: database, Aliases: aliases}
	if !store.WriteMetricAliases(directory, next) {
		return MetricAliasSummary{}, rtdberrors.New(rtdberrors.CodeIO,
			"cli: failed to write the metric alias file: %s", store.MetricAliasesFilePath(directory))
	}
	return MetricAliasSummary{Database: database, Old: oldName, New: targetName, Aliases: next.Aliases}, nil
}

// RemoveMetricAlias deletes one alias offline under the data root lock.
func RemoveMetricAlias(dataDir string, database string, oldName string) (MetricAliasSummary, error) {
	if err := validateAliasName(oldName, "source"); err != nil {
		return MetricAliasSummary{}, err
	}
	directory, err := requireAliasDatabaseDirectory(dataDir, database)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	absoluteDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	dataRootLock, err := lock.New(absoluteDataDir)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	if _, err := dataRootLock.Acquire(); err != nil {
		return MetricAliasSummary{}, err
	}
	defer func() { _ = dataRootLock.Release() }()

	record, err := readAliasesOrThrow(directory, database)
	if err != nil {
		return MetricAliasSummary{}, err
	}
	_, mapped := record.Aliases[oldName]
	removed := mapped
	if mapped {
		aliases := make(map[string]string, len(record.Aliases))
		for key, value := range record.Aliases {
			if key == oldName {
				continue
			}
			aliases[key] = value
		}
		next := store.MetricAliasRecord{Version: store.MetricAliasesVersion, Database: database, Aliases: aliases}
		if !store.WriteMetricAliases(directory, next) {
			return MetricAliasSummary{}, rtdberrors.New(rtdberrors.CodeIO,
				"cli: failed to write the metric alias file: %s", store.MetricAliasesFilePath(directory))
		}
		record = next
	}
	return MetricAliasSummary{Database: database, Old: oldName, Removed: &removed, Aliases: record.Aliases}, nil
}

func requireAliasDatabaseDirectory(dataDir string, database string) (string, error) {
	directory := filepath.Join(dataDir, database)
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		return "", rtdberrors.New(rtdberrors.CodeDatabaseNotFound, "cli: database does not exist: %s", directory)
	}
	return directory, nil
}

func readAliasesOrThrow(directory string, database string) (store.MetricAliasRecord, error) {
	record, ok := store.ReadMetricAliases(directory, database)
	if ok {
		return record, nil
	}
	if _, err := os.Stat(store.MetricAliasesFilePath(directory)); err == nil {
		return store.MetricAliasRecord{}, rtdberrors.New(rtdberrors.CodeIO,
			"cli: metric alias file is invalid: %s", store.MetricAliasesFilePath(directory))
	}
	return store.MetricAliasRecord{Version: store.MetricAliasesVersion, Database: database, Aliases: map[string]string{}}, nil
}

func validateAliasName(name string, field string) error {
	if len(name) == 0 || len(name) > 512 {
		return rtdberrors.New(rtdberrors.CodeBadMetricName, "cli: invalid %s metric name: %s", field, name)
	}
	return nil
}

// aliasCommand implements `rtdbctl alias <db> [<old> <new> | --remove <old>]`.
func aliasCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 2, err
	}
	oldName := ""
	if len(environment.Args.Positionals) >= 2 {
		oldName = environment.Args.Positionals[1]
	}
	targetName := ""
	if len(environment.Args.Positionals) >= 3 {
		targetName = environment.Args.Positionals[2]
	}
	if environment.Args.FlagBool("remove") {
		if oldName == "" || targetName != "" {
			return 2, usageError("usage: rtdbctl alias <db> --remove <old>")
		}
		result, err := RemoveMetricAlias(environment.DataDir, database, oldName)
		if err != nil {
			return 1, err
		}
		removedText := "no"
		if result.Removed != nil && *result.Removed {
			removedText = "yes"
		}
		printRecord(environment.Out, environment.JSON, [][2]string{
			{"database", result.Database},
			{"old", oldName},
			{"removed", removedText},
			{"aliases", fmt.Sprintf("%d", len(result.Aliases))},
		}, result)
		return 0, nil
	}
	if oldName != "" && targetName != "" {
		if len(environment.Args.Positionals) > 3 {
			return 2, usageError("usage: rtdbctl alias <db> [<old> <new>]")
		}
		result, err := SetMetricAlias(environment.DataDir, database, oldName, targetName)
		if err != nil {
			return 1, err
		}
		printRecord(environment.Out, environment.JSON, [][2]string{
			{"database", result.Database},
			{"old", oldName},
			{"new", targetName},
			{"aliases", fmt.Sprintf("%d", len(result.Aliases))},
		}, result)
		return 0, nil
	}
	if oldName != "" || targetName != "" {
		return 2, usageError("usage: rtdbctl alias <db> [<old> <new>] [--remove <old>]")
	}
	summary, err := ListMetricAliases(environment.DataDir, database)
	if err != nil {
		return 1, err
	}
	if environment.JSON {
		printRecord(environment.Out, true, nil, summary)
		return 0, nil
	}
	keys := make([]string, 0, len(summary.Aliases))
	for key := range summary.Aliases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		environment.Out(fmt.Sprintf("no metric aliases under database %s", database))
		return 0, nil
	}
	rows := make([][]string, 0, len(keys))
	for _, key := range keys {
		rows = append(rows, []string{key, summary.Aliases[key]})
	}
	for _, line := range renderTable([]string{"Old metric", "Target metric"}, rows) {
		environment.Out(line)
	}
	environment.Out(fmt.Sprintf("%d alias(es)", len(keys)))
	return 0, nil
}
