// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteMinFreeBytesConfig(t *testing.T) {
	clearEnv(t)
	directory := t.TempDir()
	writeConfig := func(name string, body string) string {
		t.Helper()
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write config: %v", err)
		}
		return path
	}

	loaded, _, err := Load(writeConfig("minfree.json", `{"write":{"minFreeBytes":123456789}}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.WriteMinFreeBytes != 123456789 {
		t.Fatalf("WriteMinFreeBytes = %d, want 123456789", loaded.WriteMinFreeBytes)
	}

	clamped, _, err := Load(writeConfig("minfree-negative.json", `{"write":{"minFreeBytes":-10}}`))
	if err != nil {
		t.Fatalf("Load negative: %v", err)
	}
	if clamped.WriteMinFreeBytes != 0 {
		t.Fatalf("negative WriteMinFreeBytes = %d, want 0", clamped.WriteMinFreeBytes)
	}
}
