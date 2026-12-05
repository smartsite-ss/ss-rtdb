// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package auth

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureDirectory = "../../../spec/fixtures"

type usersFixture struct {
	Document struct {
		Users []struct {
			Username     string `json:"username"`
			Role         string `json:"role"`
			PasswordHash string `json:"passwordHash"`
			Enabled      bool   `json:"enabled"`
		} `json:"users"`
	} `json:"document"`
	Password string `json:"password"`
}

func TestScryptRFC7914Vectors(t *testing.T) {
	cases := []struct {
		name     string
		password string
		salt     string
		cost     int
		block    int
		parallel int
		expected string
	}{
		{
			name:     "empty password and salt",
			password: "",
			salt:     "",
			cost:     16,
			block:    1,
			parallel: 1,
			expected: "77d6576238657b203b19ca42c18a0497f16b4844e3074ae8dfdffa3fede21442" +
				"fcd0069ded0948f8326a753a0fc81f17e8d3e0fb2e0d3628cf35e20c38d18906",
		},
		{
			name:     "password and salt",
			password: "password",
			salt:     "NaCl",
			cost:     1024,
			block:    8,
			parallel: 16,
			expected: "fdbabe1c9d3472007856e7190d01e9fe7c6ad7cbc8237830e77376634b373162" +
				"2eaf30d92e22a3886ff109279d9830dac727afb94a83ee6d8360cbdfa2cc0640",
		},
		{
			name:     "pleaseletmein",
			password: "pleaseletmein",
			salt:     "SodiumChloride",
			cost:     16384,
			block:    8,
			parallel: 1,
			expected: "7023bdcb3afd7348461c06cd81fd38ebfda8fbba904f8e3ea9b543f6545da1f2" +
				"d5432955613f0fcf62d49705242a9af9e61e85dc0d651e40dfcf017b45575887",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			derived, err := ScryptKey([]byte(testCase.password), []byte(testCase.salt), testCase.cost, testCase.block, testCase.parallel, 64)
			if err != nil {
				t.Fatalf("scrypt: %v", err)
			}
			if actual := hex.EncodeToString(derived); actual != testCase.expected {
				t.Fatalf("key = %s, want %s", actual, testCase.expected)
			}
		})
	}
}

func TestVerifyFixtureUserPassword(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixtureDirectory, "files/users.json"))
	if err != nil {
		t.Fatalf("read users fixture: %v", err)
	}
	var fixture usersFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parse users fixture: %v", err)
	}
	if len(fixture.Document.Users) == 0 {
		t.Fatal("users fixture is empty")
	}
	for _, user := range fixture.Document.Users {
		if !VerifyPasswordHash(fixture.Password, user.PasswordHash) {
			t.Errorf("%s: the fixture password must verify", user.Username)
		}
		if VerifyPasswordHash(fixture.Password+"x", user.PasswordHash) {
			t.Errorf("%s: a wrong password must not verify", user.Username)
		}
	}
}

func TestHashPasswordRoundTrip(t *testing.T) {
	encoded, err := HashPassword("ss-rtdb")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 {
		t.Fatalf("encoded hash has %d parts, want 6: %q", len(parts), encoded)
	}
	if parts[0] != "scrypt" || parts[1] != "16384" || parts[2] != "8" || parts[3] != "1" {
		t.Fatalf("unexpected scrypt parameters: %q", encoded)
	}
	salt, err := hex.DecodeString(parts[4])
	if err != nil {
		t.Fatalf("salt is not hex: %v", err)
	}
	if len(salt) != SaltBytes {
		t.Errorf("salt = %d bytes, want %d", len(salt), SaltBytes)
	}
	key, err := hex.DecodeString(parts[5])
	if err != nil {
		t.Fatalf("hash is not hex: %v", err)
	}
	if len(key) != DefaultScryptKeyLen {
		t.Errorf("hash = %d bytes, want %d", len(key), DefaultScryptKeyLen)
	}
	if !VerifyPasswordHash("ss-rtdb", encoded) {
		t.Fatal("the freshly hashed password must verify")
	}
}

func TestHashPasswordWithFixedSaltIsDeterministic(t *testing.T) {
	salt := []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	first, err := HashPasswordWithSalt("ss-rtdb", salt)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	second, err := HashPasswordWithSalt("ss-rtdb", salt)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if first != second {
		t.Fatalf("the same salt must produce the same hash: %q != %q", first, second)
	}
	expected := "scrypt$16384$8$1$00112233445566778899aabbccddeeff$" +
		"17a9f0fefaf13d3c918f6609f7eaf74eb7a5347d1e2f656c420fe42a7eb7470d" +
		"2aa9cce0d1934ec24a3dd9f4138320c20f842e66d1a7c3e4cd43469a029acd99"
	if first != expected {
		t.Fatalf("hash = %q, want %q", first, expected)
	}
}

func TestVerifyPasswordHashRejectsMalformedInput(t *testing.T) {
	salt := "00112233445566778899aabbccddeeff"
	hash := "17a9f0fefaf13d3c918f6609f7eaf74eb7a5347d1e2f656c420fe42a7eb7470d2aa9cce0d1934ec24a3dd9f4138320c20f842e66d1a7c3e4cd43469a029acd99"
	cases := map[string]string{
		"empty":              "",
		"wrong prefix":       "bcrypt$16384$8$1$" + salt + "$" + hash,
		"missing part":       "scrypt$16384$8$1$" + salt,
		"non numeric cost":   "scrypt$abc$8$1$" + salt + "$" + hash,
		"zero cost":          "scrypt$0$8$1$" + salt + "$" + hash,
		"not a power of 2":   "scrypt$1000$8$1$" + salt + "$" + hash,
		"odd hex salt":       "scrypt$16384$8$1$0$" + hash,
		"empty hash":         "scrypt$16384$8$1$" + salt + "$",
		"too much memory":    "scrypt$1048576$64$1$" + salt + "$" + hash,
		"zero parallel":      "scrypt$16384$8$0$" + salt + "$" + hash,
		"negative block":     "scrypt$16384$-8$1$" + salt + "$" + hash,
		"seven dollar signs": "scrypt$16384$8$1$" + salt + "$" + hash + "$x",
	}
	for name, encoded := range cases {
		if VerifyPasswordHash("ss-rtdb", encoded) {
			t.Errorf("%s: expected verification to fail", name)
		}
	}
}

func TestScryptKeyRejectsInvalidParameters(t *testing.T) {
	cases := []struct {
		name   string
		n      int
		r      int
		p      int
		keyLen int
	}{
		{name: "n too small", n: 1, r: 8, p: 1, keyLen: 64},
		{name: "n not a power of two", n: 1000, r: 8, p: 1, keyLen: 64},
		{name: "zero r", n: 1024, r: 0, p: 1, keyLen: 64},
		{name: "zero p", n: 1024, r: 8, p: 0, keyLen: 64},
		{name: "zero key length", n: 1024, r: 8, p: 1, keyLen: 0},
		{name: "memory overflow", n: 1 << 20, r: 64, p: 1, keyLen: 64},
	}
	for _, testCase := range cases {
		if _, err := ScryptKey([]byte("x"), []byte("y"), testCase.n, testCase.r, testCase.p, testCase.keyLen); err == nil {
			t.Errorf("%s: expected an error", testCase.name)
		}
	}
}
