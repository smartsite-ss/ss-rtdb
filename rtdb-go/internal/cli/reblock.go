// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package cli

import (
	"strconv"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
)

// ReblockDatabaseOffline runs the offline day reblock under the data root lock.
func ReblockDatabaseOffline(dataDir string, database string, options rtdbcore.ReblockOptions) (rtdbcore.ReblockSummary, error) {
	return rtdbcore.ReblockDatabase(dataDir, database, options)
}

// reblockCommand implements `rtdbctl reblock <db> [<date>] [--apply] [--target-points <n>] [--format-version <1|2>]`.
func reblockCommand(environment *Environment) (int, error) {
	database, err := environment.Args.RequirePositional(0, "database")
	if err != nil {
		return 0, err
	}
	var dateNumber *uint32
	if len(environment.Args.Positionals) >= 2 {
		parsed, err := requireDate(environment.Args.Positionals[1], "date")
		if err != nil {
			return 0, err
		}
		dateNumber = &parsed
	}
	targetPoints := 0
	if value := environment.Args.FlagString("target-points"); value != "" {
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil || parsed <= 0 {
			return 0, usageError("--target-points must be a positive integer: %s", value)
		}
		targetPoints = parsed
	}
	formatVersion := uint16(0)
	if value := environment.Args.FlagString("format-version"); value != "" {
		switch value {
		case "1":
			formatVersion = 1
		case "2":
			formatVersion = 2
		default:
			return 0, usageError("--format-version must be 1 or 2: %s", value)
		}
	}
	summary, err := ReblockDatabaseOffline(environment.DataDir, database, rtdbcore.ReblockOptions{
		Apply:         environment.Args.FlagBool("apply"),
		DateNumber:    dateNumber,
		TargetPoints:  targetPoints,
		FormatVersion: formatVersion,
	})
	if err != nil {
		return 1, err
	}
	modeText := "dry-run (pass --apply to rewrite)"
	if !summary.DryRun {
		modeText = "apply"
	}
	dateText := "(all days)"
	if summary.DateNumber != nil {
		dateText = strconv.FormatUint(uint64(*summary.DateNumber), 10)
	}
	rewrittenDaysText := "(none)"
	if len(summary.RewrittenDays) > 0 {
		rewrittenDaysText = joinUint32List(summary.RewrittenDays)
	}
	skippedDaysText := "(none)"
	if len(summary.SkippedDays) > 0 {
		skippedDaysText = joinUint32List(summary.SkippedDays)
	}
	lines := [][2]string{
		{"database", summary.Database},
		{"mode", modeText},
		{"date", dateText},
		{"targetPoints", strconv.Itoa(summary.TargetPoints)},
		{"scannedDays", strconv.Itoa(summary.ScannedDays)},
		{"rewrittenDays", rewrittenDaysText},
		{"skippedDays", skippedDaysText},
		{"scannedSegments", strconv.Itoa(summary.ScannedSegments)},
		{"scannedBlocks", formatNumber(int64(summary.ScannedBlocks))},
		{"scannedPoints", formatNumber(summary.ScannedPoints)},
		{"writtenSegments", strconv.Itoa(summary.WrittenSegments)},
		{"writtenBlocks", formatNumber(int64(summary.WrittenBlocks))},
		{"beforeBytes", formatBytes(summary.BeforeBytes)},
		{"afterBytes", formatBytes(summary.AfterBytes)},
		{"savedBytes", formatBytes(summary.SavedBytes)},
	}
	printRecord(environment.Out, environment.JSON, lines, summary)
	return 0, nil
}
