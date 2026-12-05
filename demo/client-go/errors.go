// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// SDK error model (SDKN-12 / SDKG-05): one error type for server business errors and transport
// failures. The SDK never imports rtdbcore, so the codes are strings (`E_*` from the server body
// or the client-side E_CLIENT_* constants). Go counterpart of client-node/src/errors.ts.

package client

import (
	"fmt"
	"strings"
)

// Client-side error codes (server codes are carried verbatim from the response body).
const (
	CodeTransport       = "E_CLIENT_TRANSPORT"
	CodeTimeout         = "E_CLIENT_TIMEOUT"
	CodeInvalidArgument = "E_CLIENT_INVALID_ARGUMENT"
)

// ClientError is the unified SDK error: `status` is the HTTP status (0 = transport failure with no
// response), `code` the server or client-side code, `details` the optional server details array.
type ClientError struct {
	Status  int
	Code    string
	Message string
	Details []any
}

// Error renders `<code>: <message>`.
func (e *ClientError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// newClientError builds a client-side error (status 0).
func newClientError(code string, format string, args ...any) *ClientError {
	return &ClientError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// IsClientError reports whether err is a *ClientError.
func IsClientError(err error) bool {
	_, ok := err.(*ClientError)
	return ok
}

// serverError maps a non-2xx response to a ClientError.
func serverError(status int, code string, message string, details []any) *ClientError {
	return &ClientError{Status: status, Code: code, Message: message, Details: details}
}

// transportError wraps a transport failure.
func transportError(cause error) *ClientError {
	return &ClientError{Code: CodeTransport, Message: "request failed: " + cause.Error()}
}

// timeoutError wraps a timeout.
func timeoutError(cause error) *ClientError {
	return &ClientError{Code: CodeTimeout, Message: "request timed out: " + cause.Error()}
}

// detailSummary renders details for messages (capped, matching the reference tone).
func detailSummary(details []any) string {
	if len(details) == 0 {
		return ""
	}
	parts := make([]string, 0, len(details))
	for _, item := range details {
		parts = append(parts, fmt.Sprintf("%v", item))
	}
	return strings.Join(parts, "; ")
}
