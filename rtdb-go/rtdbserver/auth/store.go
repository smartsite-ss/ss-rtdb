// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Multi-user and API-token stores (FMT-07/08; Go counterpart of rtdb-node packages/server/src
// users.ts / tokens.ts). A user is `{username, role, passwordHash, enabled, createdAt, updatedAt}`
// with the password kept only as a scrypt hash; a token is issued once as plaintext and persisted
// only as a SHA-256 hash. Both directories live in one JSON file each, written atomically.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	internalatomicfile "github.com/smartsite-ss/ss-rtdb/rtdb-go/internal/atomicfile"
	rtdberrors "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbcore/errors"
)

// Role constants (mirrors users.ts USER_ROLE; no enum).
const (
	RoleAdmin    = "admin"
	RoleWrite    = "write"
	RoleReadOnly = "readonly"
)

// IsValidUserRole reports whether value is one of the three defined roles.
func IsValidUserRole(value string) bool {
	return value == RoleAdmin || value == RoleWrite || value == RoleReadOnly
}

// UserRecord is one stored user (the password hash is never exposed through the API).
type UserRecord struct {
	Username     string `json:"username"`
	Role         string `json:"role"`
	PasswordHash string `json:"passwordHash"`
	Enabled      bool   `json:"enabled"`
	CreatedAt    int64  `json:"createdAt"`
	UpdatedAt    int64  `json:"updatedAt"`
}

// CreateUserInput carries the fields of a new user (the password is hashed, never retained).
type CreateUserInput struct {
	Username string
	Password string
	Role     string
	// Enabled defaults to true when nil (a newly created user is active).
	Enabled *bool
}

// UpdateUserInput is a partial patch; nil fields keep the current value.
type UpdateUserInput struct {
	Role     *string
	Password *string
	Enabled  *bool
}

// UserStore is an in-memory user directory persisted to one JSON file.
type UserStore struct {
	FilePath string
	records  map[string]UserRecord
}

// NewUserStore binds a store to the JSON backing file path (call Load afterwards).
func NewUserStore(filePath string) *UserStore {
	return &UserStore{FilePath: filePath, records: map[string]UserRecord{}}
}

// Load reads the backing file into memory. A missing file starts an empty directory; structurally
// invalid entries are skipped, not fatal; any other IO or parse failure is surfaced as E_IO.
func (s *UserStore) Load() error {
	s.records = map[string]UserRecord{}
	raw, err := readStoreJSON(s.FilePath)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	var document struct {
		Users []json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return rtdberrors.New(rtdberrors.CodeIO, "auth: failed to parse the user file %s: %v", s.FilePath, err)
	}
	for _, item := range document.Users {
		record, ok := decodeUserRecord(item)
		if ok {
			s.records[record.Username] = record
		}
	}
	return nil
}

// List returns all users sorted ascending by user name.
func (s *UserStore) List() []UserRecord {
	records := make([]UserRecord, 0, len(s.records))
	for _, record := range s.records {
		records = append(records, record)
	}
	sort.Slice(records, func(left, right int) bool {
		return records[left].Username < records[right].Username
	})
	return records
}

// Get returns the user record and whether it exists.
func (s *UserStore) Get(username string) (UserRecord, bool) {
	record, ok := s.records[username]
	return record, ok
}

// Has reports whether the user name exists.
func (s *UserStore) Has(username string) bool {
	_, ok := s.records[username]
	return ok
}

// Count returns the number of stored users.
func (s *UserStore) Count() int {
	return len(s.records)
}

// Create adds a user (the caller must reject duplicates first); the password is hashed here.
func (s *UserStore) Create(input CreateUserInput) (UserRecord, error) {
	if _, exists := s.records[input.Username]; exists {
		return UserRecord{}, rtdberrors.New(rtdberrors.CodeUserExists,
			"auth: user %q already exists", input.Username)
	}
	hash, err := HashPassword(input.Password)
	if err != nil {
		return UserRecord{}, err
	}
	now := time.Now().UnixMilli()
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	record := UserRecord{
		Username:     input.Username,
		Role:         input.Role,
		PasswordHash: hash,
		Enabled:      enabled,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	s.records[record.Username] = record
	if err := s.Save(); err != nil {
		return UserRecord{}, err
	}
	return record, nil
}

// Update applies a partial patch; returns E_USER_NOT_FOUND when the user does not exist.
func (s *UserStore) Update(username string, patch UpdateUserInput) (UserRecord, error) {
	existing, ok := s.records[username]
	if !ok {
		return UserRecord{}, rtdberrors.New(rtdberrors.CodeUserNotFound,
			"auth: user %q does not exist", username)
	}
	updated := existing
	if patch.Role != nil {
		updated.Role = *patch.Role
	}
	if patch.Password != nil {
		hash, err := HashPassword(*patch.Password)
		if err != nil {
			return UserRecord{}, err
		}
		updated.PasswordHash = hash
	}
	if patch.Enabled != nil {
		updated.Enabled = *patch.Enabled
	}
	updated.UpdatedAt = time.Now().UnixMilli()
	s.records[username] = updated
	if err := s.Save(); err != nil {
		return UserRecord{}, err
	}
	return updated, nil
}

// Remove deletes a user; returns whether a record existed.
func (s *UserStore) Remove(username string) (bool, error) {
	if _, ok := s.records[username]; !ok {
		return false, nil
	}
	delete(s.records, username)
	if err := s.Save(); err != nil {
		return false, err
	}
	return true, nil
}

// Verify checks a user name + plaintext password: only an enabled user with a matching scrypt hash
// passes. Returns the record on success.
func (s *UserStore) Verify(username string, password string) (UserRecord, bool) {
	record, ok := s.records[username]
	if !ok || !record.Enabled {
		return UserRecord{}, false
	}
	if !VerifyPasswordHash(password, record.PasswordHash) {
		return UserRecord{}, false
	}
	return record, true
}

// Save persists the whole directory atomically (indent 2 + trailing newline, like the reference).
func (s *UserStore) Save() error {
	return writeStoreJSON(s.FilePath, struct {
		Users []UserRecord `json:"users"`
	}{Users: s.List()})
}

// decodeUserRecord is the lenient single-record reader: structurally invalid entries are dropped.
func decodeUserRecord(raw json.RawMessage) (UserRecord, bool) {
	var parsed struct {
		Username     *string `json:"username"`
		Role         *string `json:"role"`
		PasswordHash *string `json:"passwordHash"`
		Enabled      *bool   `json:"enabled"`
		CreatedAt    *int64  `json:"createdAt"`
		UpdatedAt    *int64  `json:"updatedAt"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return UserRecord{}, false
	}
	if parsed.Username == nil || *parsed.Username == "" {
		return UserRecord{}, false
	}
	if parsed.Role == nil || !IsValidUserRole(*parsed.Role) {
		return UserRecord{}, false
	}
	if parsed.PasswordHash == nil || *parsed.PasswordHash == "" {
		return UserRecord{}, false
	}
	record := UserRecord{
		Username:     *parsed.Username,
		Role:         *parsed.Role,
		PasswordHash: *parsed.PasswordHash,
		Enabled:      true,
	}
	if parsed.Enabled != nil {
		record.Enabled = *parsed.Enabled
	}
	if parsed.CreatedAt != nil {
		record.CreatedAt = *parsed.CreatedAt
	}
	if parsed.UpdatedAt != nil {
		record.UpdatedAt = *parsed.UpdatedAt
	}
	return record, true
}

// TokenRecord is one stored token (the hash is never exposed through the API; lastUsedAt is
// memory-only and never written to disk).
type TokenRecord struct {
	TokenID   string `json:"tokenId"`
	User      string `json:"user"`
	Role      string `json:"role"`
	TokenHash string `json:"tokenHash"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"createdAt"`
	// Nil means no expiry / still valid (serialized as explicit null, like the reference).
	ExpiresAt *int64 `json:"expiresAt"`
	RevokedAt *int64 `json:"revokedAt"`
}

// IssueTokenInput carries the fields of a new token.
type IssueTokenInput struct {
	User  string
	Role  string
	Label string
	// TTL in ms; nil or non-positive means the token never expires.
	TTLMs *int64
}

// IssuedToken is the result of issuing: the plaintext (returned once) plus the persisted record.
type IssuedToken struct {
	Token  string
	Record TokenRecord
}

// TokenStore is an in-memory token directory persisted to one JSON file.
type TokenStore struct {
	FilePath string
	records  map[string]TokenRecord
	// hash -> tokenId index for O(1) Resolve.
	tokenIDByHash map[string]string
}

// NewTokenStore binds a store to the JSON backing file path (call Load afterwards).
func NewTokenStore(filePath string) *TokenStore {
	return &TokenStore{
		FilePath:      filePath,
		records:       map[string]TokenRecord{},
		tokenIDByHash: map[string]string{},
	}
}

// Load reads the backing file into memory (same leniency contract as UserStore.Load).
func (s *TokenStore) Load() error {
	s.records = map[string]TokenRecord{}
	s.tokenIDByHash = map[string]string{}
	raw, err := readStoreJSON(s.FilePath)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	var document struct {
		Tokens []json.RawMessage `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return rtdberrors.New(rtdberrors.CodeIO, "auth: failed to parse the token file %s: %v", s.FilePath, err)
	}
	for _, item := range document.Tokens {
		record, ok := decodeTokenRecord(item)
		if !ok {
			continue
		}
		s.records[record.TokenID] = record
		s.tokenIDByHash[record.TokenHash] = record.TokenID
	}
	return nil
}

// Issue generates a random plaintext, persists only its hash, and returns the plaintext once.
func (s *TokenStore) Issue(input IssueTokenInput) (IssuedToken, error) {
	token, err := GenerateAuthToken()
	if err != nil {
		return IssuedToken{}, err
	}
	now := time.Now().UnixMilli()
	record := TokenRecord{
		TokenID:   newUUIDv4(),
		User:      input.User,
		Role:      input.Role,
		TokenHash: HashToken(token),
		Label:     input.Label,
		CreatedAt: now,
	}
	if input.TTLMs != nil && *input.TTLMs > 0 {
		expiry := now + *input.TTLMs
		record.ExpiresAt = &expiry
	}
	s.records[record.TokenID] = record
	s.tokenIDByHash[record.TokenHash] = record.TokenID
	if err := s.Save(); err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{Token: token, Record: record}, nil
}

// Revoke a token by id; returns whether the id existed (already-revoked tokens keep their first
// timestamp).
func (s *TokenStore) Revoke(tokenID string) (bool, error) {
	record, ok := s.records[tokenID]
	if !ok {
		return false, nil
	}
	if record.RevokedAt == nil {
		now := time.Now().UnixMilli()
		record.RevokedAt = &now
		s.records[tokenID] = record
		if err := s.Save(); err != nil {
			return false, err
		}
	}
	return true, nil
}

// RevokeActiveByLabel revokes every still-active token of one user carrying the given label
// (single-session semantics for console sign-in). Returns the number revoked now.
func (s *TokenStore) RevokeActiveByLabel(user string, label string) (int, error) {
	now := time.Now().UnixMilli()
	revokedCount := 0
	for id, record := range s.records {
		if record.User != user || record.Label != label || record.RevokedAt != nil {
			continue
		}
		record.RevokedAt = &now
		s.records[id] = record
		revokedCount++
	}
	if revokedCount > 0 {
		if err := s.Save(); err != nil {
			return revokedCount, err
		}
	}
	return revokedCount, nil
}

// Resolve a presented plaintext token to its record; unknown, revoked or expired tokens fail.
// This is the authentication hot path: one SHA-256 digest plus two map lookups.
func (s *TokenStore) Resolve(plaintext string) (TokenRecord, bool) {
	if plaintext == "" {
		return TokenRecord{}, false
	}
	tokenID, ok := s.tokenIDByHash[HashToken(plaintext)]
	if !ok {
		return TokenRecord{}, false
	}
	record, ok := s.records[tokenID]
	if !ok || record.RevokedAt != nil {
		return TokenRecord{}, false
	}
	if record.ExpiresAt != nil && *record.ExpiresAt <= time.Now().UnixMilli() {
		return TokenRecord{}, false
	}
	return record, true
}

// Get returns the token record and whether the id exists.
func (s *TokenStore) Get(tokenID string) (TokenRecord, bool) {
	record, ok := s.records[tokenID]
	return record, ok
}

// List returns all tokens sorted ascending by creation time.
func (s *TokenStore) List() []TokenRecord {
	records := make([]TokenRecord, 0, len(s.records))
	for _, record := range s.records {
		records = append(records, record)
	}
	sort.Slice(records, func(left, right int) bool {
		return records[left].CreatedAt < records[right].CreatedAt
	})
	return records
}

// Count returns the number of stored tokens.
func (s *TokenStore) Count() int {
	return len(s.records)
}

// Save persists the whole directory atomically (token hashes only — plaintext is never written).
func (s *TokenStore) Save() error {
	return writeStoreJSON(s.FilePath, struct {
		Tokens []TokenRecord `json:"tokens"`
	}{Tokens: s.List()})
}

// decodeTokenRecord is the lenient single-record reader for the token file.
func decodeTokenRecord(raw json.RawMessage) (TokenRecord, bool) {
	var parsed struct {
		TokenID   *string `json:"tokenId"`
		User      *string `json:"user"`
		Role      *string `json:"role"`
		TokenHash *string `json:"tokenHash"`
		Label     *string `json:"label"`
		CreatedAt *int64  `json:"createdAt"`
		ExpiresAt *int64  `json:"expiresAt"`
		RevokedAt *int64  `json:"revokedAt"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return TokenRecord{}, false
	}
	if parsed.TokenID == nil || *parsed.TokenID == "" {
		return TokenRecord{}, false
	}
	if parsed.TokenHash == nil || *parsed.TokenHash == "" {
		return TokenRecord{}, false
	}
	if parsed.Role == nil || !IsValidUserRole(*parsed.Role) {
		return TokenRecord{}, false
	}
	record := TokenRecord{
		TokenID:   *parsed.TokenID,
		Role:      *parsed.Role,
		TokenHash: *parsed.TokenHash,
	}
	if parsed.User != nil {
		record.User = *parsed.User
	}
	if parsed.Label != nil {
		record.Label = *parsed.Label
	}
	if parsed.CreatedAt != nil {
		record.CreatedAt = *parsed.CreatedAt
	}
	record.ExpiresAt = parsed.ExpiresAt
	record.RevokedAt = parsed.RevokedAt
	return record, true
}

// HashToken is the lowercase SHA-256 hex of a plaintext token (the only persisted representation).
func HashToken(plaintext string) string {
	digest := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(digest[:])
}

// GenerateAuthToken returns a 64-character hex token from 32 random bytes (mirrors auth.ts).
func GenerateAuthToken() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("auth: generate token: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

// newUUIDv4 builds a random RFC 4122 version-4 UUID (no third-party dependency).
func newUUIDv4() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		// Crypto randomness failure is unrecoverable for a security-sensitive identifier.
		panic(fmt.Sprintf("auth: generate uuid: %v", err))
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16])
}

// readStoreJSON reads a store document; a missing file returns nil (a not-yet-created store).
func readStoreJSON(filePath string) ([]byte, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, rtdberrors.Wrap(rtdberrors.CodeIO, err, "auth: failed to read the JSON file %s", filePath)
	}
	return raw, nil
}

// writeStoreJSON serializes and persists a store document atomically (indent 2 + trailing newline).
// Mode 0600: the files hold password hashes and token hashes.
func writeStoreJSON(filePath string, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return rtdberrors.New(rtdberrors.CodeIO, "auth: failed to serialize the JSON store: %v", err)
	}
	encoded = append(encoded, '\n')
	if err := internalatomicfile.Write(filePath, encoded, 0o600); err != nil {
		return rtdberrors.Wrap(rtdberrors.CodeIO, err, "auth: failed to write the JSON file %s", filePath)
	}
	return nil
}
