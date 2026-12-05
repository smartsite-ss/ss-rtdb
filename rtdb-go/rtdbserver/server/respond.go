// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// HTTP response helpers: compact JSON with exact Content-Length, the error body mapping
// (`{error, message, details?}`), 404/405 helpers and the opt-in CORS policy.

package server

import (
	"encoding/json"
	"fmt"
	"net/http"

	protocol "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/protocol"
)

// maxAgeSeconds is the CORS preflight cache (§3.3).
const corsMaxAgeSeconds = "600"

// writeJSON renders a compact JSON body (the reference uses plain JSON.stringify, no pretty print).
func writeJSON(writer http.ResponseWriter, status int, value any) {
	encoded, err := json.Marshal(value)
	if err != nil {
		http.Error(writer, `{"error":"E_INTERNAL","message":"response serialization failed"}`, 500)
		return
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	// Exact byte length (UTF-8), matching the reference Content-Length behavior.
	writer.Header().Set("Content-Length", fmt.Sprintf("%d", len(encoded)))
	_, _ = writer.Write(encoded)
}

// writeError maps an error to its HTTP response: the code table decides the status; route-level
// failures carry their own status; a rate-limited response additionally carries Retry-After: 1.
func writeError(writer http.ResponseWriter, err error) {
	if failure, ok := err.(*routeFailure); ok {
		writeJSON(writer, failure.status, WireErrorBody{Error: failure.code, Message: failure.message})
		return
	}
	body := protocol.ErrorBody(err)
	status := protocol.HTTPStatusOf(err)
	if body.Error == "E_RATE_LIMITED" {
		writer.Header().Set("Retry-After", "1")
	}
	writeJSON(writer, status, body)
}

// notFound renders the unknown-route body.
func notFound(writer http.ResponseWriter, method string, path string) {
	writeError(writer, protocol.NewError("E_NOT_FOUND",
		"Unregistered route: %s (%s)", path, method))
}

// routeFailure carries the off-table status of route-level errors.
type routeFailure struct {
	status  int
	code    string
	message string
}

func (e *routeFailure) Error() string { return fmt.Sprintf("%s: %s", e.code, e.message) }

// WireErrorBody is the route-level error body shape (same keys as the protocol one).
type WireErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// protocolError builds a route-level failure with an explicit HTTP status.
func protocolError(code string, message string, status int) error {
	return &routeFailure{status: status, code: code, message: message}
}

// notAllowed renders the 405 body with the Allow header.
func methodNotAllowed(writer http.ResponseWriter, allow string) {
	writer.Header().Set("Allow", allow)
	writeError(writer, protocol.NewError("E_METHOD_NOT_ALLOWED",
		"Method not allowed; expected %s", allow))
}

// applyCors implements the opt-in CORS policy; the return value reports a fully handled request
// (the OPTIONS preflight, answered with 204).
func (s *Server) applyCors(writer http.ResponseWriter, request *http.Request) bool {
	allowed := s.config.CorsAllowedOrigins
	if len(allowed) == 0 {
		return false
	}
	origin := request.Header.Get("Origin")
	if origin == "" {
		return false
	}
	matched := false
	wildcard := false
	for _, candidate := range allowed {
		if candidate == "*" {
			wildcard = true
			matched = true
			break
		}
		if candidate == origin {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	if wildcard {
		writer.Header().Set("Access-Control-Allow-Origin", "*")
	} else {
		writer.Header().Set("Access-Control-Allow-Origin", origin)
		writer.Header().Add("Vary", "Origin")
	}
	if request.Method == http.MethodOptions {
		writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		writer.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		writer.Header().Set("Access-Control-Max-Age", corsMaxAgeSeconds)
		writer.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}
