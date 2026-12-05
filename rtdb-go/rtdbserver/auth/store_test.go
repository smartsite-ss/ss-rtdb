// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

package auth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// fixtureDir points at the cross-runtime golden documents (spec/fixtures/files).
const fixtureDir = "../../../spec/fixtures/files"

func loadFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtureDir, name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
	return document
}

func writeStoreDocument(t *testing.T, dir string, fileName string, document any) string {
	t.Helper()
	path := filepath.Join(dir, fileName)
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatalf("marshal document: %v", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write document: %v", err)
	}
	return path
}

func TestUserStoreGoldenFixture(t *testing.T) {
	fixture := loadFixture(t, "users.json")
	document := fixture["document"].(map[string]any)
	password, _ := fixture["password"].(string)
	path := writeStoreDocument(t, t.TempDir(), "rtdb-users.json", document)

	store := NewUserStore(path)
	if err := store.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if store.Count() != 2 {
		t.Fatalf("Count() = %d, want 2", store.Count())
	}
	// The fixture password must verify for every user in the document (cross-runtime contract).
	for _, record := range store.List() {
		verified, ok := store.Verify(record.Username, password)
		if !ok {
			t.Errorf("Verify(%q, fixture password) failed", record.Username)
			continue
		}
		if verified.Role != record.Role {
			t.Errorf("Verify(%q) role = %q, want %q", record.Username, verified.Role, record.Role)
		}
	}
	if _, ok := store.Verify("admin", "wrong-password"); ok {
		t.Error("wrong password must not verify")
	}
	if _, ok := store.Verify("missing", password); ok {
		t.Error("unknown user must not verify")
	}
	// Sorted ascending by user name.
	list := store.List()
	if list[0].Username != "admin" || list[1].Username != "collector" {
		t.Errorf("List() order = [%q, %q], want [admin, collector]", list[0].Username, list[1].Username)
	}
}

func TestTokenStoreGoldenFixture(t *testing.T) {
	fixture := loadFixture(t, "tokens.json")
	document := fixture["document"].(map[string]any)
	plaintext, _ := fixture["plaintextToken"].(string)
	path := writeStoreDocument(t, t.TempDir(), "rtdb-tokens.json", document)

	store := NewTokenStore(path)
	if err := store.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	record, ok := store.Resolve(plaintext)
	if !ok {
		t.Fatal("Resolve(fixture plaintext) failed")
	}
	if record.User != "collector" || record.Role != RoleWrite || record.Label != "fixture" {
		t.Errorf("resolved record = %+v", record)
	}
	if record.ExpiresAt != nil || record.RevokedAt != nil {
		t.Errorf("resolved record must be unexpired and unrevoked: %+v", record)
	}
	if _, ok := store.Resolve(strings.Repeat("0", 64)); ok {
		t.Error("unknown token must not resolve")
	}
	if _, ok := store.Resolve(""); ok {
		t.Error("empty token must not resolve")
	}
	// tokenHash is the lowercase SHA-256 hex of the plaintext.
	list := store.List()
	if len(list) != 1 || list[0].TokenHash != HashToken(plaintext) {
		t.Errorf("token hash mismatch: %+v vs %s", list, HashToken(plaintext))
	}
}

func TestUserStoreLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rtdb-users.json")
	store := NewUserStore(path)
	// A missing file starts empty.
	if err := store.Load(); err != nil {
		t.Fatalf("Load() on missing file error = %v", err)
	}
	if store.Count() != 0 {
		t.Fatalf("empty store Count() = %d, want 0", store.Count())
	}

	enabled := true
	disabled := false
	created, err := store.Create(CreateUserInput{Username: "alice", Password: "pw-alice", Role: RoleAdmin, Enabled: &enabled})
	if err != nil {
		t.Fatalf("Create(alice) error = %v", err)
	}
	if created.CreatedAt == 0 || created.UpdatedAt != created.CreatedAt {
		t.Errorf("Create timestamps = %d/%d", created.CreatedAt, created.UpdatedAt)
	}
	if !strings.HasPrefix(created.PasswordHash, "scrypt$") {
		t.Errorf("password hash = %q, want scrypt$ prefix", created.PasswordHash)
	}
	if _, err := store.Create(CreateUserInput{Username: "alice", Password: "x", Role: RoleWrite}); err == nil {
		t.Fatal("duplicate Create must fail")
	} else if code, ok := rtdberrors.CodeOf(err); !ok || code != rtdberrors.CodeUserExists {
		t.Errorf("duplicate Create code = %v, want E_USER_EXISTS", code)
	}

	if _, err := store.Create(CreateUserInput{Username: "bob", Password: "pw-bob", Role: RoleReadOnly, Enabled: &disabled}); err != nil {
		t.Fatalf("Create(bob) error = %v", err)
	}
	if _, ok := store.Verify("bob", "pw-bob"); ok {
		t.Error("disabled user must not verify")
	}

	// Reload from disk and check persistence.
	reloaded := NewUserStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("re-Load() error = %v", err)
	}
	if reloaded.Count() != 2 {
		t.Fatalf("reloaded Count() = %d, want 2", reloaded.Count())
	}
	if verified, ok := reloaded.Verify("alice", "pw-alice"); !ok || verified.Role != RoleAdmin {
		t.Errorf("reloaded Verify(alice) = %+v ok=%t", verified, ok)
	}

	// Partial update: password + role, enabled untouched.
	updated, err := reloaded.Update("alice", UpdateUserInput{Password: strPtr("pw-alice-2"), Role: strPtr(RoleWrite)})
	if err != nil {
		t.Fatalf("Update(alice) error = %v", err)
	}
	if updated.Role != RoleWrite || updated.Enabled != true {
		t.Errorf("Update(alice) = %+v", updated)
	}
	if _, ok := reloaded.Verify("alice", "pw-alice-2"); !ok {
		t.Error("updated password must verify")
	}
	if _, ok := reloaded.Verify("alice", "pw-alice"); ok {
		t.Error("old password must stop verifying")
	}
	if _, err := reloaded.Update("ghost", UpdateUserInput{}); err == nil {
		t.Fatal("Update of a missing user must fail")
	} else if code, ok := rtdberrors.CodeOf(err); !ok || code != rtdberrors.CodeUserNotFound {
		t.Errorf("Update missing code = %v, want E_USER_NOT_FOUND", code)
	}

	// Remove persists.
	removed, err := reloaded.Remove("bob")
	if err != nil || !removed {
		t.Fatalf("Remove(bob) = %t, %v", removed, err)
	}
	if removedAgain, _ := reloaded.Remove("bob"); removedAgain {
		t.Error("second Remove must report false")
	}
	final := NewUserStore(path)
	if err := final.Load(); err != nil {
		t.Fatalf("final Load() error = %v", err)
	}
	if final.Count() != 1 || final.Has("bob") {
		t.Errorf("final store = %d users, bob present=%t", final.Count(), final.Has("bob"))
	}
}

func TestTokenStoreLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rtdb-tokens.json")
	store := NewTokenStore(path)
	if err := store.Load(); err != nil {
		t.Fatalf("Load() on missing file error = %v", err)
	}

	ttl := int64(50)
	issued, err := store.Issue(IssueTokenInput{User: "alice", Role: RoleWrite, Label: "cli", TTLMs: &ttl})
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	if len(issued.Token) != 64 {
		t.Errorf("token length = %d, want 64", len(issued.Token))
	}
	if issued.Record.ExpiresAt == nil {
		t.Error("issued record must carry an expiry")
	}
	resolved, ok := store.Resolve(issued.Token)
	if !ok || resolved.User != "alice" || resolved.Label != "cli" {
		t.Errorf("Resolve() = %+v ok=%t", resolved, ok)
	}

	// Persistence round-trip: plaintext never on disk, hash resolves after reload.
	reloaded := NewTokenStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("re-Load() error = %v", err)
	}
	disk, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if strings.Contains(string(disk), issued.Token) {
		t.Error("plaintext token must never be written to disk")
	}
	if strings.Contains(string(disk), "lastUsedAt") {
		t.Error("lastUsedAt is memory-only and must not appear on disk")
	}
	if _, ok := reloaded.Resolve(issued.Token); !ok {
		t.Error("reloaded store must resolve the issued token")
	}

	// Expiry.
	if _, ok := reloaded.Resolve(""); ok {
		t.Error("empty token must not resolve")
	}

	// Revoke semantics: first timestamp kept, resolution rejected.
	revoked, err := reloaded.Revoke(issued.Record.TokenID)
	if err != nil || !revoked {
		t.Fatalf("Revoke() = %t, %v", revoked, err)
	}
	firstRevocation := reloaded.records[issued.Record.TokenID].RevokedAt
	if firstRevocation == nil {
		t.Fatal("revokedAt must be set")
	}
	if again, _ := reloaded.Revoke(issued.Record.TokenID); !again {
		t.Error("revoking an existing token again must report true")
	}
	if reloaded.records[issued.Record.TokenID].RevokedAt != firstRevocation {
		t.Error("already-revoked token must keep its first timestamp")
	}
	if _, ok := reloaded.Resolve(issued.Token); ok {
		t.Error("revoked token must not resolve")
	}

	// TTL expiry: issue with a tiny TTL and force the clock forward via expiry comparison.
	tiny := int64(1)
	expiring, err := reloaded.Issue(IssueTokenInput{User: "bob", Role: RoleReadOnly, TTLMs: &tiny})
	if err != nil {
		t.Fatalf("Issue(expiring) error = %v", err)
	}
	// Simulate expiry by rewinding the record's expiresAt into the past.
	past := expiring.Record.CreatedAt - 10
	expiringRecord := reloaded.records[expiring.Record.TokenID]
	expiringRecord.ExpiresAt = &past
	reloaded.records[expiring.Record.TokenID] = expiringRecord
	if _, ok := reloaded.Resolve(expiring.Token); ok {
		t.Error("expired token must not resolve")
	}

	// No-expiry token serializes explicit nulls.
	never, err := reloaded.Issue(IssueTokenInput{User: "carol", Role: RoleAdmin})
	if err != nil {
		t.Fatalf("Issue(no ttl) error = %v", err)
	}
	if never.Record.ExpiresAt != nil || never.Record.RevokedAt != nil {
		t.Errorf("no-ttl record = %+v, want nil expiry/revocation", never.Record)
	}
}

func TestStoresLenientLoad(t *testing.T) {
	dir := t.TempDir()
	usersPath := writeStoreDocument(t, dir, "rtdb-users.json", map[string]any{
		"users": []any{
			map[string]any{"username": "good", "role": "admin", "passwordHash": "scrypt$16384$8$1$aa$bb", "enabled": true},
			map[string]any{"no-role": true},
			map[string]any{"username": "", "role": "admin", "passwordHash": "x"},
			map[string]any{"username": "badrole", "role": "superuser", "passwordHash": "x"},
			map[string]any{"username": "nohash", "role": "write"},
			"not-an-object",
		},
	})
	users := NewUserStore(usersPath)
	if err := users.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if users.Count() != 1 || !users.Has("good") {
		t.Errorf("lenient user load kept %d records, want only 'good'", users.Count())
	}

	tokensPath := writeStoreDocument(t, dir, "rtdb-tokens.json", map[string]any{
		"tokens": []any{
			map[string]any{"tokenId": "t1", "role": "write", "tokenHash": strings.Repeat("a", 64)},
			map[string]any{"tokenId": "", "role": "write", "tokenHash": "x"},
			map[string]any{"tokenId": "t2", "role": "nope", "tokenHash": "x"},
			map[string]any{"role": "write", "tokenHash": "x"},
			42,
		},
	})
	tokens := NewTokenStore(tokensPath)
	if err := tokens.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if tokens.Count() != 1 {
		t.Errorf("lenient token load kept %d records, want 1", tokens.Count())
	}
}

func TestRevokeActiveByLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rtdb-tokens.json")
	store := NewTokenStore(path)
	if err := store.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	first, err := store.Issue(IssueTokenInput{User: "alice", Role: RoleWrite, Label: "console login"})
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	second, err := store.Issue(IssueTokenInput{User: "alice", Role: RoleWrite, Label: "console login"})
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	other, err := store.Issue(IssueTokenInput{User: "alice", Role: RoleWrite, Label: "cli"})
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	otherUser, err := store.Issue(IssueTokenInput{User: "bob", Role: RoleWrite, Label: "console login"})
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}

	revokedCount, err := store.RevokeActiveByLabel("alice", "console login")
	if err != nil || revokedCount != 2 {
		t.Fatalf("RevokeActiveByLabel() = %d, %v", revokedCount, err)
	}
	if _, ok := store.Resolve(first.Token); ok {
		t.Error("first console token must be revoked")
	}
	if _, ok := store.Resolve(second.Token); ok {
		t.Error("second console token must be revoked")
	}
	if _, ok := store.Resolve(other.Token); !ok {
		t.Error("cli token must stay active")
	}
	if _, ok := store.Resolve(otherUser.Token); !ok {
		t.Error("bob's token must stay active")
	}
	// Re-running revokes nothing further.
	if again, err := store.RevokeActiveByLabel("alice", "console login"); again != 0 || err != nil {
		t.Errorf("second RevokeActiveByLabel() = %d, %v", again, err)
	}
}

func TestGenerateAuthTokenAndUUID(t *testing.T) {
	first, err := GenerateAuthToken()
	if err != nil {
		t.Fatalf("GenerateAuthToken() error = %v", err)
	}
	second, _ := GenerateAuthToken()
	if first == second {
		t.Error("tokens must be random")
	}
	if len(first) != 64 {
		t.Errorf("token length = %d, want 64", len(first))
	}
	uuid := newUUIDv4()
	if len(uuid) != 36 || strings.Count(uuid, "-") != 4 {
		t.Errorf("uuid format = %q", uuid)
	}
	if uuid[14] != '4' {
		t.Errorf("uuid version nibble = %q, want '4'", uuid[14])
	}
	variant := uuid[19]
	if variant != '8' && variant != '9' && variant != 'a' && variant != 'b' {
		t.Errorf("uuid variant nibble = %q", variant)
	}
	if HashToken("abc") != HashToken("abc") {
		t.Error("HashToken must be deterministic")
	}
}

func strPtr(value string) *string {
	return &value
}
