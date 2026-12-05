// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package protocol implements the wire formats of the HTTP shell: JSON point encoding/decoding
// (i64 as decimal string + vt marker, short-key aliases), the Line Protocol parser and the error
// body shape `{error, message, details?}`. It is the Go counterpart of rtdb-node packages/server
// json-codec.ts / line-protocol.ts / http-error.ts and must stay byte-compatible with them.
package protocol

import (
	"errors"
	"fmt"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// Error carries an error code, a message and optional per-line / per-index details. It is the Go
// counterpart of a core RtdbError with details (Go keeps details in this server-layer type so the
// engine error shape stays untouched).
type Error struct {
	Code    rtdberrors.Code
	Message string
	Details []any
}

// Error renders `<code>: <message>`.
func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// NewError builds a protocol error without details.
func NewError(code rtdberrors.Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// NewErrorWithDetails builds a protocol error carrying per-line / per-index details.
func NewErrorWithDetails(code rtdberrors.Code, details []any, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Details: details}
}

// WireError is the non-2xx response body (`{"error":"E_CODE","message":"…","details":[]}`).
type WireError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Details []any  `json:"details,omitempty"`
}

// ErrorBody maps any error to the wire body: a *Error keeps its details, a core *errors.Error maps
// directly, anything else degrades to E_INTERNAL.
func ErrorBody(err error) WireError {
	var protocolErr *Error
	if errors.As(err, &protocolErr) {
		body := WireError{Error: string(protocolErr.Code), Message: protocolErr.Message}
		if len(protocolErr.Details) > 0 {
			body.Details = protocolErr.Details
		}
		return body
	}
	var coreErr *rtdberrors.Error
	if errors.As(err, &coreErr) {
		return WireError{Error: string(coreErr.Code), Message: coreErr.Message}
	}
	return WireError{Error: string(rtdberrors.CodeInternal), Message: err.Error()}
}

// HTTPStatusOf maps an error to its HTTP status via the core code table (500 fallback).
func HTTPStatusOf(err error) int {
	var protocolErr *Error
	if errors.As(err, &protocolErr) {
		return rtdberrors.HTTPStatus(protocolErr.Code)
	}
	return rtdberrors.StatusOf(err)
}
