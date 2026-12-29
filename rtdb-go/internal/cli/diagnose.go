// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package cli

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
)

// diagnoseCommand is the read-only `rtdbctl diagnose [<db>]` implementation. It mirrors the Node
// handler output (rtdb-node/packages/cli/src/commands.ts) and never takes the data root lock.
func diagnoseCommand(environment *Environment) (int, error) {
	database := ""
	if len(environment.Args.Positionals) >= 1 {
		database = environment.Args.Positionals[0]
	}
	report := rtdbcore.DiagnoseDataRoot(environment.DataDir, database)
	if environment.JSON {
		emitJSON(environment.Out, report)
		return 0, nil
	}
	totals := report.Totals
	dayCount := 0
	for _, item := range report.Databases {
		dayCount += len(item.Days)
	}
	lines := [][2]string{
		{"dataDir", report.DataDir},
		{"databases", strconv.Itoa(len(report.Databases))},
		{"days", strconv.Itoa(dayCount)},
		{"segments", fmt.Sprintf("%s (sealed %d, unsealed %d, corrupt %d)",
			formatNumber(int64(totals.Segments)), totals.SealedSegments, totals.UnsealedSegments, totals.CorruptSegments)},
		{"blocks", formatNumber(totals.Blocks)},
		{"points", formatNumber(totals.Points)},
		{"avgPointsPerBlock", strconv.FormatFloat(totals.AvgPointsPerBlock, 'f', -1, 64)},
		{"segmentBytes", fmt.Sprintf("%s (%s bytes)", formatBytes(totals.SegmentBytes), formatNumber(totals.SegmentBytes))},
		{"blockBytes", fmt.Sprintf("%s (%s bytes)", formatBytes(totals.BlockBytes), formatNumber(totals.BlockBytes))},
		{"blockHeaderBytes", fmt.Sprintf("%s (%.2f%%)", formatBytes(totals.BlockHeaderBytes), totals.BlockHeaderRatio*100)},
		{"indexRegionBytes", fmt.Sprintf("%s (%.2f%%)", formatBytes(totals.IndexRegionBytes), totals.IndexRegionRatio*100)},
		{"indexMirrorBytes", fmt.Sprintf("%s (%.2f%%)", formatBytes(totals.IndexMirrorBytes), totals.IndexMirrorRatio*100)},
		{"trailingBytes", fmt.Sprintf("%s (%s bytes)", formatBytes(totals.TrailingBytes), formatNumber(totals.TrailingBytes))},
		{"qualityBlocks", formatNumber(totals.QualityBlocks)},
		{"receivedTimeBlocks", formatNumber(totals.ReceivedTimeBlocks)},
		{"backfillBlocks", formatNumber(totals.BackfillBlocks)},
		{"timestampCodecs", codecSummary(totals.TimestampCodecs)},
		{"valueCodecs", codecSummary(totals.ValueCodecs)},
		{"valueTypes", codecSummary(totals.ValueTypes)},
	}
	for _, line := range lines {
		environment.Out(fmt.Sprintf("%s: %s", line[0], line[1]))
	}
	if len(report.Databases) > 0 {
		environment.Out("")
		rows := make([][]string, 0, len(report.Databases))
		for _, item := range report.Databases {
			rows = append(rows, []string{
				item.Database,
				strconv.Itoa(item.Totals.Segments),
				formatNumber(item.Totals.Blocks),
				formatNumber(item.Totals.Points),
				formatBytes(item.Totals.SegmentBytes),
				formatBytes(item.Totals.IndexMirrorBytes),
			})
		}
		for _, line := range renderTable([]string{"Database", "Segments", "Blocks", "Points", "Size", "Index"}, rows) {
			environment.Out(line)
		}
	}
	return 0, nil
}

// codecSummary renders a codec/value-type histogram sorted by key (e.g. `1=10, 2=5`).
func codecSummary(record map[string]int) string {
	if len(record) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(record))
	for key := range record {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", key, record[key]))
	}
	return strings.Join(parts, ", ")
}
