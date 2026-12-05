// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Request authentication: Authorization header only (Bearer / Basic), credential precedence
// (static config token → token store → basic passwordHash verify), role → scope mapping and the
// 401 E_AUTH vs 403 E_FORBIDDEN split. Mirrors rtdb-node packages/server/src/auth.ts.

package server

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/auth"
	protocol "github.com/smartsite-ss/ss-rtdb/rtdb-go/rtdbserver/protocol"
)

// Scope constants (order matters for /api/v1/auth/session: query, write, admin).
const (
	scopeNone  = ""
	scopeQuery = "query"
	scopeWrite = "write"
	scopeAdmin = "admin"
)

// staticTokenID labels credentials coming from auth.token / tokenFile / basic credentials.
const staticTokenID = "config-token"

// principal is the authenticated identity of one request.
type principal struct {
	Username string
	Role     string
	Source   string // "config-token" | "token" | "basic"
	TokenID  string // staticTokenID for static credentials
	Static   bool   // true when logout must report revoked:false
}

// tokenUsage is the in-memory usage ledger of one API token (memory-only, never persisted).
type tokenUsage struct {
	LastUsedAt     int64
	LastDatabase   string
	Points         int64
	Bytes          int64
	SessionStartMs int64
}

type principalKeyType struct{}

// withPrincipal attaches the authenticated identity to the request context.
func withPrincipal(ctx context.Context, who principal) context.Context {
	return context.WithValue(ctx, principalKeyType{}, who)
}

// principalFrom extracts the authenticated identity (nil-safe: a zero principal when absent).
func principalFrom(ctx context.Context) principal {
	who, _ := ctx.Value(principalKeyType{}).(principal)
	return who
}

// nowMillis is the wall clock in milliseconds (the JS Date.now() equivalent).
func nowMillis() int64 {
	return time.Now().UnixMilli()
}

// roleScopes maps a role to its granted scopes (ROLE_SCOPE_RIGHTS of the reference).
func roleScopes(role string) []string {
	switch role {
	case "admin":
		return []string{scopeQuery, scopeWrite, scopeAdmin}
	case "write":
		return []string{scopeQuery, scopeWrite}
	default:
		return []string{scopeQuery}
	}
}

// hasScope reports whether the role grants the scope (scopeNone always passes).
func hasScope(role string, scope string) bool {
	if scope == scopeNone {
		return true
	}
	for _, candidate := range roleScopes(role) {
		if candidate == scope {
			return true
		}
	}
	return false
}

// authenticate resolves the presented credential; missing/invalid credentials fail with E_AUTH.
func (s *Server) authenticate(request *http.Request) (principal, error) {
	if !s.config.AuthEnabled {
		return principal{
			Username: s.config.AuthUsername,
			Role:     "admin",
			Source:   "config-token",
			TokenID:  staticTokenID,
			Static:   true,
		}, nil
	}
	header := request.Header.Get("Authorization")
	if header == "" {
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (missing credential)")
	}
	scheme, credential := splitAuthorization(header)
	switch scheme {
	case "bearer":
		if s.config.AuthMode == "basic" {
			return principal{}, protocol.NewError("E_AUTH",
				"Authentication failed (bearer tokens are not accepted in basic mode)")
		}
		return s.authenticateBearer(credential)
	case "basic":
		if s.config.AuthMode == "token" {
			return principal{}, protocol.NewError("E_AUTH",
				"Authentication failed (basic auth is not accepted in token mode)")
		}
		return s.authenticateBasic(credential)
	default:
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (unsupported scheme)")
	}
}

// splitAuthorization splits "Scheme credentials" at the first space (scheme lowercased).
func splitAuthorization(header string) (string, string) {
	space := strings.IndexByte(header, ' ')
	if space < 0 {
		return strings.ToLower(strings.TrimSpace(header)), ""
	}
	return strings.ToLower(header[:space]), strings.TrimSpace(header[space+1:])
}

// authenticateBearer checks the static config token first, then the token store.
func (s *Server) authenticateBearer(token string) (principal, error) {
	if token == "" {
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (empty bearer token)")
	}
	if s.config.AuthToken != "" &&
		subtle.ConstantTimeCompare([]byte(token), []byte(s.config.AuthToken)) == 1 {
		s.recordUsage(staticTokenID, 0, 0, "")
		return principal{
			Username: s.config.AuthUsername,
			Role:     "admin",
			Source:   "config-token",
			TokenID:  staticTokenID,
			Static:   true,
		}, nil
	}
	record, ok := s.tokens.Resolve(token)
	if !ok {
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (invalid token)")
	}
	s.recordUsage(record.TokenID, 0, 0, "")
	return principal{Username: record.User, Role: record.Role, Source: "token", TokenID: record.TokenID}, nil
}

// authenticateBasic verifies the configured single account against auth.passwordHash (scrypt).
func (s *Server) authenticateBasic(credential string) (principal, error) {
	if s.config.AuthPasswordHash == "" {
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (basic auth is not configured)")
	}
	decoded, err := base64.StdEncoding.DecodeString(credential)
	if err != nil {
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (malformed basic credential)")
	}
	separator := strings.IndexByte(string(decoded), ':')
	if separator < 0 {
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (malformed basic credential)")
	}
	username := string(decoded[:separator])
	password := string(decoded[separator+1:])
	usernameMatch := subtle.ConstantTimeCompare([]byte(username), []byte(s.config.AuthUsername)) == 1
	if !usernameMatch || !auth.VerifyPasswordHash(password, s.config.AuthPasswordHash) {
		return principal{}, protocol.NewError("E_AUTH", "Authentication failed (invalid credential)")
	}
	return principal{Username: username, Role: "admin", Source: "basic", Static: true}, nil
}

// require authenticates the request, enforces the scope and runs the handler.
func (s *Server) require(writer http.ResponseWriter, request *http.Request, scope string, handler http.HandlerFunc) {
	who, err := s.authenticate(request)
	if err != nil {
		writeError(writer, err)
		return
	}
	if !hasScope(who.Role, scope) {
		writeError(writer, protocolError("E_FORBIDDEN",
			"Role \""+who.Role+"\" (user \""+who.Username+"\") is not allowed to access scope \""+scope+"\"", 403))
		return
	}
	handler(writer, request.WithContext(withPrincipal(request.Context(), who)))
}

// recordUsage updates the in-memory per-token usage ledger.
func (s *Server) recordUsage(tokenID string, points int64, bytes int64, database string) {
	if tokenID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.usage[tokenID]
	if !ok {
		entry = &tokenUsage{}
		s.usage[tokenID] = entry
	}
	entry.LastUsedAt = nowMillis()
	entry.Points += points
	entry.Bytes += bytes
	if database != "" {
		entry.LastDatabase = database
	}
	if entry.SessionStartMs == 0 {
		entry.SessionStartMs = entry.LastUsedAt
	}
}

// usageOf snapshots the ledger entry of one token (zero value when absent).
func (s *Server) usageOf(tokenID string) tokenUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry, ok := s.usage[tokenID]; ok {
		return *entry
	}
	return tokenUsage{}
}

// addTagsIgnored accumulates the ignored Line Protocol tag count of the native parser.
func (s *Server) addTagsIgnored(count int) {
	if count <= 0 {
		return
	}
	s.mu.Lock()
	s.tagsIgnored += int64(count)
	s.mu.Unlock()
}

// tagsIgnoredTotal snapshots the counter.
func (s *Server) tagsIgnoredTotal() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tagsIgnored
}
