// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package cli

import (
	"fmt"
	"strconv"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
)

// CompactDatabaseOffline runs the offline retention compaction under the data root lock.
func CompactDatabaseOffline(dataDir string, database string, options rtdbcore.CompactionOptions) (rtdbcore.CompactionSummary, error) {
	return rtdbcore.CompactDatabase(dataDir, database, options)
}

// compactCommand implements `rtdbctl compact <db> [<date>] [--expire]`.
func compactCommand(environment *Environment) (int, error) {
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
	summary, err := CompactDatabaseOffline(environment.DataDir, database, rtdbcore.CompactionOptions{
		Expire:               environment.Args.FlagBool("expire"),
		DateNumber:           dateNumber,
		DefaultRetentionDays: environment.Config.RetentionDays,
	})
	if err != nil {
		return 1, err
	}
	modeText := "dry-run (pass --expire to apply)"
	if !summary.DryRun {
		modeText = "expire"
	}
	dateText := "(all days)"
	if summary.DateNumber != nil {
		dateText = strconv.FormatUint(uint64(*summary.DateNumber), 10)
	}
	deletedDaysText := "(none)"
	if len(summary.DeletedDays) > 0 {
		deletedDaysText = joinUint32List(summary.DeletedDays)
	}
	skippedDaysText := "(none)"
	if len(summary.SkippedDays) > 0 {
		skippedDaysText = joinUint32List(summary.SkippedDays)
	}
	lines := [][2]string{
		{"database", summary.Database},
		{"mode", modeText},
		{"date", dateText},
		{"scannedDays", strconv.Itoa(summary.ScannedDays)},
		{"rewrittenSegments", strconv.Itoa(summary.RewrittenSegments)},
		{"deletedSegments", strconv.Itoa(summary.DeletedSegments)},
		{"droppedBlocks", formatNumber(summary.DroppedBlocks)},
		{"droppedPoints", formatNumber(summary.DroppedPoints)},
		{"deletedDays", deletedDaysText},
		{"skippedDays", skippedDaysText},
		{"freedBytes", formatBytes(summary.FreedBytes)},
	}
	printRecord(environment.Out, environment.JSON, lines, summary)
	return 0, nil
}

func joinUint32List(values []uint32) string {
	parts := ""
	for index, value := range values {
		if index > 0 {
			parts += ", "
		}
		parts += fmt.Sprintf("%d", value)
	}
	return parts
}
