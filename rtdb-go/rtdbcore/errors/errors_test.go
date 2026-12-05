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

type errorCatalogue struct {
	Codes []struct {
		Code string `json:"code"`
	} `json:"codes"`
}

func TestCodesMatchSpec(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "http", "errors.json"))
	if err != nil {
		t.Fatalf("read spec/http/errors.json: %v", err)
	}
	var catalogue errorCatalogue
	if err := json.Unmarshal(raw, &catalogue); err != nil {
		t.Fatalf("parse spec/http/errors.json: %v", err)
	}
	defined := map[Code]struct{}{
		CodeInvalidPoint: {}, CodeInvalidRange: {}, CodeBadMetricName: {}, CodeTypeMismatch: {},
		CodeQualityRejected: {}, CodeAuth: {}, CodeDatabaseNotFound: {}, CodeMetricNotFound: {},
		CodeDatabaseLocked: {}, CodeBatchTooLarge: {}, CodeRateLimited: {}, CodeIO: {},
		CodeCorruptBlock: {}, CodeCorruptSegment: {}, CodeInternal: {}, CodeNotFound: {},
		CodeMethodNotAllowed: {}, CodeForbidden: {}, CodeUserExists: {}, CodeUserNotFound: {},
		CodeTokenNotFound: {},
	}
	if len(defined) != len(catalogue.Codes) {
		t.Fatalf("Go defines %d codes, spec lists %d", len(defined), len(catalogue.Codes))
	}
	for _, entry := range catalogue.Codes {
		if _, ok := defined[Code(entry.Code)]; !ok {
			t.Errorf("spec code %q is not defined in the Go package", entry.Code)
		}
	}
}

func TestErrorFormattingAndCodeLookup(t *testing.T) {
	base := New(CodeDatabaseLocked, "data root %s is busy", "/data")
	if text := base.Error(); text != "E_DB_LOCKED: data root /data is busy" {
		t.Errorf("unexpected rendering: %q", text)
	}
	wrapped := Wrap(CodeIO, base, "open the data root")
	if code, ok := CodeOf(wrapped); !ok || code != CodeIO {
		t.Errorf("outer code = %q, want E_IO", code)
	}
	if !IsCode(wrapped, CodeIO) {
		t.Error("IsCode must match the outer code")
	}
	if IsCode(wrapped, CodeDatabaseLocked) {
		t.Error("IsCode must not match a cause code")
	}
	if _, ok := CodeOf(os.ErrNotExist); ok {
		t.Error("a plain error must not report an Rtdb code")
	}
}
