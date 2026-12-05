// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package errors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestHTTPStatusMatchesSpec keeps the code -> status table identical to spec/http/errors.json
// (LIB-24). Any divergence fails the build instead of surfacing as a wrong HTTP status in G2.
func TestHTTPStatusMatchesSpec(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "http", "errors.json"))
	if err != nil {
		t.Fatalf("read spec/http/errors.json: %v", err)
	}
	var catalogue struct {
		Codes []struct {
			Code       string `json:"code"`
			HTTPStatus int    `json:"httpStatus"`
		} `json:"codes"`
	}
	if err := json.Unmarshal(raw, &catalogue); err != nil {
		t.Fatalf("parse spec/http/errors.json: %v", err)
	}
	if len(catalogue.Codes) != len(httpStatusByCode) {
		t.Fatalf("HTTP status table has %d entries, spec lists %d", len(httpStatusByCode), len(catalogue.Codes))
	}
	for _, entry := range catalogue.Codes {
		actual := HTTPStatus(Code(entry.Code))
		if actual != entry.HTTPStatus {
			t.Errorf("HTTPStatus(%q) = %d, spec says %d", entry.Code, actual, entry.HTTPStatus)
		}
		// StatusOf must reach the same status through an emitted *Error, wrapped or not.
		if status := StatusOf(New(Code(entry.Code), "check")); status != entry.HTTPStatus {
			t.Errorf("StatusOf(New(%q)) = %d, spec says %d", entry.Code, status, entry.HTTPStatus)
		}
		if status := StatusOf(Wrap(Code(entry.Code), os.ErrClosed, "check")); status != entry.HTTPStatus {
			t.Errorf("StatusOf(Wrap(%q)) = %d, spec says %d", entry.Code, status, entry.HTTPStatus)
		}
	}
}

func TestStatusOfWrappedError(t *testing.T) {
	wrapped := Wrap(CodeRateLimited, os.ErrClosed, "too many writes")
	if status := StatusOf(wrapped); status != 429 {
		t.Fatalf("StatusOf(wrapped E_RATE_LIMITED) = %d, want 429", status)
	}
	if status := StatusOf(os.ErrNotExist); status != 500 {
		t.Fatalf("StatusOf(non-RtdbError) = %d, want 500", status)
	}
}

func TestHTTPStatusUnknownCode(t *testing.T) {
	if status := HTTPStatus(Code("E_NOT_IN_SPEC")); status != 500 {
		t.Fatalf("HTTPStatus(unknown) = %d, want 500", status)
	}
}
