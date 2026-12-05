// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Text rendering helpers of `rtdbctl` (spec/cli/commands.md §6): key/value records, tables with a
// trailing count summary, byte/time/number formatting. Layout details are not part of the contract.

package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// formatBytes renders a byte count in B/KiB/MiB/GiB (binary units, one decimal when fractional).
func formatBytes(bytes int64) string {
	value := float64(bytes)
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	index := 0
	for value >= 1024 && index < len(units)-1 {
		value /= 1024
		index++
	}
	if index == 0 {
		return fmt.Sprintf("%d B", bytes)
	}
	return fmt.Sprintf("%.1f %s", value, units[index])
}

// formatNumber renders an integer with thousands separators.
func formatNumber(value int64) string {
	sign := ""
	if value < 0 {
		sign = "-"
		value = -value
	}
	digits := strconv.FormatInt(value, 10)
	var parts []string
	for len(digits) > 3 {
		parts = append([]string{digits[len(digits)-3:]}, parts...)
		digits = digits[:len(digits)-3]
	}
	parts = append([]string{digits}, parts...)
	return sign + strings.Join(parts, ",")
}

// formatTimestamp renders a millisecond epoch as local `yyyy-MM-dd HH:mm:ss` (plus `.SSS` when the
// millisecond fraction is non-zero); 0 renders as `-`.
func formatTimestamp(timestampMs int64) string {
	if timestampMs == 0 {
		return "-"
	}
	moment := time.UnixMilli(timestampMs)
	base := moment.Format("2006-01-02 15:04:05")
	if fraction := int(moment.Nanosecond() / 1e6); fraction != 0 {
		base += fmt.Sprintf(".%03d", fraction)
	}
	return base
}

// renderTable renders an aligned table (header + rows); every cell is padded to the column width.
func renderTable(headers []string, rows [][]string) []string {
	widths := make([]int, len(headers))
	for index, header := range headers {
		widths[index] = len(header)
	}
	for _, row := range rows {
		for index, cell := range row {
			if index < len(widths) && len(cell) > widths[index] {
				widths[index] = len(cell)
			}
		}
	}
	lines := make([]string, 0, len(rows)+2)
	lines = append(lines, renderTableRow(headers, widths))
	separator := make([]string, len(widths))
	for index, width := range widths {
		separator[index] = strings.Repeat("-", width)
	}
	lines = append(lines, renderTableRow(separator, widths))
	for _, row := range rows {
		lines = append(lines, renderTableRow(row, widths))
	}
	return lines
}

func renderTableRow(cells []string, widths []int) string {
	parts := make([]string, 0, len(widths))
	for index, width := range widths {
		cell := ""
		if index < len(cells) {
			cell = cells[index]
		}
		parts = append(parts, fmt.Sprintf("%-*s", width, cell))
	}
	return strings.TrimRight(strings.Join(parts, "  "), " ")
}

// printRecord emits one record: JSON (2-space indent) or `key: value` lines.
func printRecord(out func(string), jsonMode bool, lines [][2]string, jsonValue any) {
	if jsonMode {
		emitJSON(out, jsonValue)
		return
	}
	for _, line := range lines {
		out(fmt.Sprintf("%s: %s", line[0], line[1]))
	}
}

// emitJSON renders one payload as 2-space-indent JSON followed by a newline.
func emitJSON(out func(string), value any) {
	rendered, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		out(fmt.Sprintf("json serialization failed: %v", err))
		return
	}
	out(string(rendered))
}

// notSetLabel is the text-mode rendering of an unset optional value.
const notSetLabel = "(not set; the global default applies)"
