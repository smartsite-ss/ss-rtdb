// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package server

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestEmbeddedAPIDocsMatchesCanonicalJSON guards the shared metadata document: the embedded copy must
// stay byte-identical to the canonical Node file at rtdb-node packages/server src/api-docs.json.
// The check is skipped when the test runs outside the repository (for example from a standalone
// checkout of the Go module), where the Node tree is absent.
func TestEmbeddedAPIDocsMatchesCanonicalJSON(t *testing.T) {
	canonicalPath := filepath.Join("..", "..", "..", "rtdb-node", "packages", "server", "src", "api-docs.json")
	canonical, err := os.ReadFile(canonicalPath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skipf("canonical %s not found; skipping the cross-runtime metadata check", canonicalPath)
		}
		t.Fatalf("read %s: %v", canonicalPath, err)
	}
	if !bytes.Equal(apiDocsJSON, canonical) {
		t.Fatalf("embedded apidocs.json differs from %s; run `npm run sync:api-docs` in rtdb-node", canonicalPath)
	}
}
