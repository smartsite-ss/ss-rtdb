// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package rtdbcore

// Data quality is a u8 bit field (Storage Design §3.1):
//
//	bit7-6 severity : 00 Good | 01 Uncertain | 10 Bad | 11 Reserved (read as Bad)
//	bit5-4 source   : 00 Process | 01 Substituted | 10 Interpolated | 11 Reserved
//	bit3-0 reason   : 0 None .. 15 Reserved
const (
	qualitySeverityMask = 0xC0
	qualitySourceMask   = 0x30
	qualityReasonMask   = 0x0F

	qualityGood         uint8 = 0x00
	qualityInterpolated uint8 = 0x20

	qualitySeverityGood      uint8 = 0
	qualitySeverityUncertain uint8 = 1
	qualitySeverityBad       uint8 = 2
	qualitySeverityReserved  uint8 = 3

	qualitySourceInterpolated uint8 = 2
)

// qualitySeverityOf extracts bits 7-6.
func qualitySeverityOf(quality uint8) uint8 {
	return (quality & qualitySeverityMask) >> 6
}

// qualityReasonOf extracts bits 3-0.
func qualityReasonOf(quality uint8) uint8 {
	return quality & qualityReasonMask
}

// composeQuality combines the three fields into one flag.
func composeQuality(severity uint8, source uint8, reason uint8) uint8 {
	return ((severity << 6) | ((source << 4) & qualitySourceMask) | (reason & qualityReasonMask)) & 0xFF
}

// effectiveQualitySeverity treats the reserved level (11) as Bad so it never looks better than Bad.
func effectiveQualitySeverity(quality uint8) uint8 {
	severity := qualitySeverityOf(quality)
	if severity == qualitySeverityReserved {
		return qualitySeverityBad
	}
	return severity
}
