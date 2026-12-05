// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package errors

// httpStatusByCode mirrors `codes[].httpStatus` of spec/http/errors.json (LIB-24). A test keeps the
// table identical to the spec so the server layer never invents a status.
var httpStatusByCode = map[Code]int{
	CodeInvalidPoint:     400,
	CodeInvalidRange:     400,
	CodeBadMetricName:    400,
	CodeTypeMismatch:     400,
	CodeQualityRejected:  400,
	CodeAuth:             401,
	CodeDatabaseNotFound: 404,
	CodeMetricNotFound:   404,
	CodeDatabaseLocked:   409,
	CodeBatchTooLarge:    413,
	CodeRateLimited:      429,
	CodeIO:               500,
	CodeCorruptBlock:     500,
	CodeCorruptSegment:   500,
	CodeInternal:         500,
	CodeNotFound:         404,
	CodeMethodNotAllowed: 405,
	CodeForbidden:        403,
	CodeUserExists:       409,
	CodeUserNotFound:     404,
	CodeTokenNotFound:    404,
}

// HTTPStatus maps an error code to its HTTP status (spec/http/errors.json). Unknown codes map to 500
// so a missing table entry can never surface as a 2xx.
func HTTPStatus(code Code) int {
	if status, ok := httpStatusByCode[code]; ok {
		return status
	}
	return 500
}

// StatusOf returns the HTTP status of the first *Error in the chain (500 when err is not an *Error).
func StatusOf(err error) int {
	code, ok := CodeOf(err)
	if !ok {
		return 500
	}
	return HTTPStatus(code)
}
