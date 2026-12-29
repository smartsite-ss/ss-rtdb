// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package retention

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNormalizeRetentionPrefixes(t *testing.T) {
	normalized := NormalizeRetentionPrefixes([]PrefixRule{
		{Prefix: "a", RetentionDays: 5},
		{Prefix: "ab", RetentionDays: 2},
		{Prefix: "b", RetentionDays: 1},
		{Prefix: "a", RetentionDays: 9},
		{Prefix: "", RetentionDays: 1},
		{Prefix: "y", RetentionDays: -3},
		{Prefix: "z", RetentionDays: 99999},
	})
	want := []PrefixRule{
		{Prefix: "ab", RetentionDays: 2},
		{Prefix: "a", RetentionDays: 9},
		{Prefix: "b", RetentionDays: 1},
		{Prefix: "y", RetentionDays: 0},
		{Prefix: "z", RetentionDays: 3650},
	}
	if !reflect.DeepEqual(normalized, want) {
		t.Fatalf("normalized = %+v, want %+v", normalized, want)
	}
}

func TestEncodeReadWriteRetentionPolicy(t *testing.T) {
	if got := string(EncodeRetentionPolicy(7, nil)); got != "{\"retentionDays\":7}\n" {
		t.Fatalf("no-prefix encoding = %q", got)
	}
	encoded := string(EncodeRetentionPolicy(7, []PrefixRule{
		{Prefix: "m.", RetentionDays: 3},
		{Prefix: "a.", RetentionDays: 1},
	}))
	want := "{\"retentionDays\":7,\"prefixes\":[{\"prefix\":\"a.\",\"retentionDays\":1},{\"prefix\":\"m.\",\"retentionDays\":3}]}\n"
	if encoded != want {
		t.Fatalf("encoded = %q, want %q", encoded, want)
	}

	directory := t.TempDir()
	if err := WriteRetentionPolicyFile(directory, 7, []PrefixRule{
		{Prefix: "m.", RetentionDays: 3},
		{Prefix: "a.", RetentionDays: 1},
	}); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(directory, RetentionFileName))
	if err != nil {
		t.Fatalf("read policy file: %v", err)
	}
	if string(raw) != want {
		t.Fatalf("file content = %q, want %q", raw, want)
	}
	policy, ok, err := ReadRetentionPolicy(directory)
	if err != nil || !ok || policy.RetentionDays == nil || *policy.RetentionDays != 7 {
		t.Fatalf("read policy = %+v ok=%v err=%v", policy, ok, err)
	}
	if !reflect.DeepEqual(policy.Prefixes, []PrefixRule{
		{Prefix: "a.", RetentionDays: 1},
		{Prefix: "m.", RetentionDays: 3},
	}) {
		t.Fatalf("prefixes = %+v", policy.Prefixes)
	}

	if err := os.WriteFile(filepath.Join(directory, RetentionFileName),
		[]byte(`{"retentionDays":"bad","prefixes":[{"prefix":"m.","retentionDays":2},{"prefix":"","retentionDays":1}]}`), 0o644); err != nil {
		t.Fatalf("write bad policy: %v", err)
	}
	policy, ok, err = ReadRetentionPolicy(directory)
	if err != nil || !ok || policy.RetentionDays != nil {
		t.Fatalf("invalid retentionDays policy = %+v ok=%v err=%v", policy, ok, err)
	}
	if !reflect.DeepEqual(policy.Prefixes, []PrefixRule{{Prefix: "m.", RetentionDays: 2}}) {
		t.Fatalf("prefixes with invalid retentionDays = %+v", policy.Prefixes)
	}
	days, hasDays, err := ReadRetentionDays(filepath.Dir(directory), filepath.Base(directory))
	if err != nil || hasDays || days != 0 {
		t.Fatalf("ReadRetentionDays = %d ok=%v err=%v", days, hasDays, err)
	}

	if err := os.WriteFile(filepath.Join(directory, RetentionFileName), []byte("not-json"), 0o644); err != nil {
		t.Fatalf("write corrupt policy: %v", err)
	}
	if _, ok, err := ReadRetentionPolicy(directory); err != nil || ok {
		t.Fatalf("corrupt policy ok=%v err=%v", ok, err)
	}
}

func TestWriteRetentionDaysPreservesPrefixes(t *testing.T) {
	directory := t.TempDir()
	if err := WriteRetentionPolicyFile(directory, 30, []PrefixRule{{Prefix: "temp.", RetentionDays: 2}}); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	if err := WriteRetentionDays(filepath.Dir(directory), filepath.Base(directory), 45); err != nil {
		t.Fatalf("write retention days: %v", err)
	}
	policy, ok, err := ReadRetentionPolicy(directory)
	if err != nil || !ok || policy.RetentionDays == nil || *policy.RetentionDays != 45 {
		t.Fatalf("policy after WriteRetentionDays = %+v ok=%v err=%v", policy, ok, err)
	}
	if !reflect.DeepEqual(policy.Prefixes, []PrefixRule{{Prefix: "temp.", RetentionDays: 2}}) {
		t.Fatalf("prefixes lost: %+v", policy.Prefixes)
	}
}

func TestEffectiveRetentionDays(t *testing.T) {
	base := RetentionPolicy{
		RetentionDays: intPointer(30),
		Prefixes: []PrefixRule{
			{Prefix: "plant.", RetentionDays: 10},
			{Prefix: "plant.temp.", RetentionDays: 2},
			{Prefix: "raw.", RetentionDays: 0},
		},
	}
	cases := []struct {
		metric   string
		expected int
	}{
		{"plant.temp.a", 2},
		{"plant.power", 10},
		{"raw.a", 0},
		{"other.metric", 30},
	}
	for _, testCase := range cases {
		if got := EffectiveRetentionDays(base, testCase.metric, 99); got != testCase.expected {
			t.Fatalf("effective(%s) = %d, want %d", testCase.metric, got, testCase.expected)
		}
	}
	noDays := RetentionPolicy{Prefixes: base.Prefixes}
	if got := EffectiveRetentionDays(noDays, "other.metric", 99); got != 99 {
		t.Fatalf("fallback = %d, want 99", got)
	}
	if got := EffectiveRetentionDays(RetentionPolicy{}, "other.metric", 99); got != 99 {
		t.Fatalf("empty policy fallback = %d, want 99", got)
	}
}

func intPointer(value int) *int { return &value }
