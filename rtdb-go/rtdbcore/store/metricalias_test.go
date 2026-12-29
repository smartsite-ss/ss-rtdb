// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package store

import (
	"os"
	"strings"
	"testing"
)

func TestEncodeMetricAliasesFileCanonical(t *testing.T) {
	encoded := string(EncodeMetricAliasesFile(MetricAliasRecord{
		Version:  MetricAliasesVersion,
		Database: "plant",
		Aliases:  map[string]string{"b.metric": "target.b", "a.metric": "target.a"},
	}))
	want := `{"version":1,"database":"plant","aliases":{"a.metric":"target.a","b.metric":"target.b"}}` + "\n"
	if encoded != want {
		t.Fatalf("encoded = %q, want %q", encoded, want)
	}
}

func TestValidateMetricAliasesRecord(t *testing.T) {
	valid := map[string]any{
		"version":  float64(1),
		"database": "plant",
		"aliases":  map[string]any{"old.metric": "new.metric"},
	}
	record, ok := ValidateMetricAliasesRecord(valid, "plant")
	if !ok || record.Aliases["old.metric"] != "new.metric" {
		t.Fatalf("valid record rejected: %+v ok=%v", record, ok)
	}
	if _, ok := ValidateMetricAliasesRecord(valid, "other"); ok {
		t.Fatal("database mismatch must be rejected")
	}
	cases := []map[string]any{
		{"version": float64(2), "database": "plant", "aliases": map[string]any{}},
		{"version": float64(1), "database": "plant", "aliases": map[string]any{"same": "same"}},
		{"version": float64(1), "database": "plant", "aliases": map[string]any{"old": ""}},
		{"version": float64(1), "database": "plant", "aliases": map[string]any{strings.Repeat("x", 513): "t"}},
		{"version": float64(1), "database": "plant", "aliases": []any{}},
	}
	for _, candidate := range cases {
		if _, ok := ValidateMetricAliasesRecord(candidate, "plant"); ok {
			t.Fatalf("invalid record accepted: %v", candidate)
		}
	}
}

func TestMetricAliasesRoundTripAndResolution(t *testing.T) {
	directory := t.TempDir()
	record := MetricAliasRecord{
		Version:  MetricAliasesVersion,
		Database: "plant",
		Aliases:  map[string]string{"a": "b", "b": "c"},
	}
	if !WriteMetricAliases(directory, record) {
		t.Fatal("write metric aliases failed")
	}
	loaded, ok := ReadMetricAliases(directory, "plant")
	if !ok || len(loaded.Aliases) != 2 || loaded.Aliases["b"] != "c" {
		t.Fatalf("read aliases = %+v ok=%v", loaded, ok)
	}
	if err := os.WriteFile(MetricAliasesFilePath(directory), []byte(`{"version":1,"database":"plant","aliases":{"a":"a"}}`), 0o644); err != nil {
		t.Fatalf("write invalid file: %v", err)
	}
	if _, ok := ReadMetricAliases(directory, "plant"); ok {
		t.Fatal("self mapping must fail validation")
	}

	if got := ResolveMetricAlias(loaded.Aliases, "a"); got != "c" {
		t.Fatalf("resolve a = %q, want c", got)
	}
	if got := ResolveMetricAlias(loaded.Aliases, "b"); got != "c" {
		t.Fatalf("resolve b = %q, want c", got)
	}
	if got := ResolveMetricAlias(loaded.Aliases, "x"); got != "x" {
		t.Fatalf("resolve unknown = %q", got)
	}
	cyclic := map[string]string{"a": "b", "b": "a"}
	if got := ResolveMetricAlias(cyclic, "a"); got != "a" {
		t.Fatalf("resolve cycle = %q, want a", got)
	}
	if !HasMetricAliasCycle(cyclic) {
		t.Fatal("cycle must be detected")
	}
	if HasMetricAliasCycle(loaded.Aliases) {
		t.Fatal("acyclic chain reported as cycle")
	}

	longChain := map[string]string{}
	for index := 0; index < 20; index++ {
		longChain["m"+string(rune('0'+index/10))+string(rune('0'+index%10))] = "m" + string(rune('0'+(index+1)/10)) + string(rune('0'+(index+1)%10))
	}
	if got := ResolveMetricAlias(longChain, "m00"); got != "m00" {
		t.Fatalf("over-long chain = %q, want original", got)
	}
	if got := ResolveMetricAlias(longChain, "m10"); got != "m20" {
		t.Fatalf("10-hop chain = %q, want m20", got)
	}
}
