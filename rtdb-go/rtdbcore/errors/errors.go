// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package errors defines the stable error codes of the Go runtime. The code strings are identical to
// spec/http/errors.json; a test keeps the two lists in sync. Only the transport-independent part lives
// here: HTTP status mapping belongs to the server layer (G2).
package errors

import (
	"errors"
	"fmt"
)

// Code is a stable, machine-readable error code (the `error.code` field of the HTTP envelope).
type Code string

// Error codes, mirroring spec/http/errors.json.
const (
	CodeInvalidPoint     Code = "E_INVALID_POINT"
	CodeInvalidRange     Code = "E_INVALID_RANGE"
	CodeBadMetricName    Code = "E_BAD_METRIC_NAME"
	CodeTypeMismatch     Code = "E_TYPE_MISMATCH"
	CodeQualityRejected  Code = "E_QUALITY_REJECTED"
	CodeAuth             Code = "E_AUTH"
	CodeDatabaseNotFound Code = "E_DB_NOT_FOUND"
	CodeMetricNotFound   Code = "E_METRIC_NOT_FOUND"
	CodeDatabaseLocked   Code = "E_DB_LOCKED"
	CodeBatchTooLarge    Code = "E_BATCH_TOO_LARGE"
	CodeRateLimited      Code = "E_RATE_LIMITED"
	CodeIO               Code = "E_IO"
	CodeCorruptBlock     Code = "E_CORRUPT_BLOCK"
	CodeCorruptSegment   Code = "E_CORRUPT_SEGMENT"
	CodeInternal         Code = "E_INTERNAL"
	CodeNotFound         Code = "E_NOT_FOUND"
	CodeMethodNotAllowed Code = "E_METHOD_NOT_ALLOWED"
	CodeForbidden        Code = "E_FORBIDDEN"
	CodeUserExists       Code = "E_USER_EXISTS"
	CodeUserNotFound     Code = "E_USER_NOT_FOUND"
	CodeTokenNotFound    Code = "E_TOKEN_NOT_FOUND"
)

// Error carries an error code, a human-readable message and an optional cause.
type Error struct {
	Code    Code
	Message string
	Cause   error
}

// Error renders `<code>: <message>` plus the cause when present.
func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap exposes the cause to errors.Is / errors.As.
func (e *Error) Unwrap() error {
	return e.Cause
}

// New builds an *Error without a cause.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap builds an *Error that keeps the underlying cause.
func Wrap(code Code, cause error, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Cause: cause}
}

// CodeOf returns the code of the first *Error in the chain and whether one was found.
func CodeOf(err error) (Code, bool) {
	var target *Error
	if errors.As(err, &target) {
		return target.Code, true
	}
	return "", false
}

// IsCode reports whether err carries the given code.
func IsCode(err error, code Code) bool {
	actual, ok := CodeOf(err)
	return ok && actual == code
}
