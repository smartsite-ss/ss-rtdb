// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package auth

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// goldenHashFileName is the auth half of the cross-runtime gate: rtdb-node must accept this hash with
// the reference verifier. Regenerate it with RTDB_GO_UPDATE_GOLDEN=1.
const goldenHashFileName = "testdata/go-hash.json"

type goldenHash struct {
	GeneratedBy string `json:"generatedBy"`
	Note        string `json:"note"`
	Password    string `json:"password"`
	Encoded     string `json:"encoded"`
}

func buildGoldenHash(t *testing.T) []byte {
	t.Helper()
	salt, err := hex.DecodeString("0f1e2d3c4b5a69788796a5b4c3d2e1f0")
	if err != nil {
		t.Fatalf("decode salt: %v", err)
	}
	encoded, err := HashPasswordWithSalt("go-gate-password", salt)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	payload := goldenHash{
		GeneratedBy: "rtdb-go/rtdbserver/auth",
		Note:        "scrypt$N$r$p$saltHex$hashHex with N=16384, r=8, p=1, 16-byte salt, 64-byte key",
		Password:    "go-gate-password",
		Encoded:     encoded,
	}
	encodedJSON, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal golden hash: %v", err)
	}
	return append(encodedJSON, '\n')
}

func TestGoldenHash(t *testing.T) {
	encoded := buildGoldenHash(t)
	if os.Getenv("RTDB_GO_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(goldenHashFileName), 0o755); err != nil {
			t.Fatalf("create testdata directory: %v", err)
		}
		if err := os.WriteFile(goldenHashFileName, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", goldenHashFileName, err)
		}
		t.Logf("wrote %s (%d bytes)", goldenHashFileName, len(encoded))
		return
	}
	existing, err := os.ReadFile(goldenHashFileName)
	if err != nil {
		t.Fatalf("read %s: %v (run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbserver/auth -run TestGoldenHash)", goldenHashFileName, err)
	}
	if !bytes.Equal(existing, encoded) {
		t.Fatalf("%s is stale; run RTDB_GO_UPDATE_GOLDEN=1 go test ./rtdbserver/auth -run TestGoldenHash", goldenHashFileName)
	}
}
