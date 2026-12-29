// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Package server is the HTTP shell of the Go runtime (form B): native REST endpoints, authentication,
// static console hosting and observability. It is the Go counterpart of rtdb-node packages/server
// and must follow spec/http/openapi.yaml. The engine stays free of HTTP concepts.
package server

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbcore"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/auth"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/compat"
	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/config"
)

// serverVersion matches the product version reported by /health and /api/v1/status.
const serverVersion = "0.1.0"

// Server wires the engine, the credential stores and the configuration into one HTTP handler.
type Server struct {
	config config.Config
	engine *rtdbcore.Engine
	users  *auth.UserStore
	tokens *auth.TokenStore
	compat *compat.Router

	staticRoot string

	startedAtMs int64
	cpu         *processCPUSampler

	mu          sync.Mutex
	tagsIgnored int64
	usage       map[string]*tokenUsage
}

// New binds a server to an already-open engine and credential stores.
func New(cfg config.Config, engine *rtdbcore.Engine, users *auth.UserStore, tokens *auth.TokenStore, staticRoot string) *Server {
	server := &Server{
		config:      cfg,
		engine:      engine,
		users:       users,
		tokens:      tokens,
		staticRoot:  staticRoot,
		startedAtMs: time.Now().UnixMilli(),
		cpu:         newProcessCPUSampler(),
		usage:       map[string]*tokenUsage{},
	}
	if cfg.CompatInfluxEnabled {
		server.compat = &compat.Router{
			Config: cfg,
			Engine: engine,
			Tokens: tokens,
			Users:  users,
			RecordUsage: func(tokenID string, points int64, bytes int64, database string) {
				server.recordUsage(tokenID, points, bytes, database)
			},
		}
	}
	return server
}

// Handler returns the root http.Handler (router + CORS + authentication).
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.route)
}

// route dispatches one request: CORS preflight first, then the route table.
func (s *Server) route(writer http.ResponseWriter, request *http.Request) {
	if handled := s.applyCors(writer, request); handled {
		return
	}

	path := request.URL.Path
	method := request.Method

	// Observability endpoints, static hosting and /api/docs are exempt from authentication.
	// /ping belongs to the Influx compat surface (version headers); it is claimed there.
	switch {
	case path == "/healthz":
		s.handleHealthz(writer, request)
		return
	case path == "/health":
		s.handleHealth(writer, request)
		return
	case path == "/metrics":
		s.handleMetrics(writer, request)
		return
	case path == "/api/v1/status" && method == http.MethodGet:
		s.handleStatus(writer, request)
		return
	case path == "/api/docs" || path == "/api/docs/":
		s.handleDocs(writer, request)
		return
	case path == "/api/docs/openapi.json":
		s.handleOpenAPIJSON(writer, request)
		return
	case path == "/" || path == "/admin" || strings.HasPrefix(path, "/admin/"):
		s.handleStatic(writer, request)
		return
	}

	// Native REST surface under /api/v1.
	if strings.HasPrefix(path, "/api/v1/") {
		s.routeNative(writer, request, path, method)
		return
	}
	if s.compat != nil && isCompatPath(path) {
		if s.compat.Handle(writer, request) {
			return
		}
	}
	notFound(writer, method, path)
}

// routeNative handles /api/v1/* (authentication happens per route).
func (s *Server) routeNative(writer http.ResponseWriter, request *http.Request, path string, method string) {
	segments := splitPath(strings.TrimPrefix(path, "/api/v1/"))
	switch {
	case segments[0] == "auth":
		s.routeAuth(writer, request, method, segments)
	case segments[0] == "write" && len(segments) == 1 && method == http.MethodPost:
		s.require(writer, request, scopeWrite, s.handleWrite)
	case segments[0] == "databases" && len(segments) == 1 && method == http.MethodGet:
		s.require(writer, request, scopeQuery, s.handleListDatabases)
	case segments[0] == "databases" && len(segments) == 2 && method == http.MethodGet:
		s.require(writer, request, scopeQuery, func(w http.ResponseWriter, r *http.Request) {
			s.handleDatabaseInfo(w, r, segments[1])
		})
	case segments[0] == "databases" && len(segments) == 4 && segments[2] == "metadata" && method == http.MethodGet:
		s.require(writer, request, scopeQuery, func(w http.ResponseWriter, r *http.Request) {
			s.handleDatabaseMetadataFile(w, r, segments[1], segments[3])
		})
	case segments[0] == "metrics" && len(segments) == 2 && method == http.MethodGet:
		s.require(writer, request, scopeQuery, func(w http.ResponseWriter, r *http.Request) {
			s.handleListMetrics(w, r, segments[1])
		})
	case segments[0] == "metrics" && len(segments) == 3 && segments[2] == "metadata" && method == http.MethodGet:
		s.require(writer, request, scopeQuery, func(w http.ResponseWriter, r *http.Request) {
			s.handleListMetricMetadata(w, r, segments[1])
		})
	case segments[0] == "metrics" && len(segments) == 3 && segments[2] == "metadata" && method == http.MethodPut:
		s.require(writer, request, scopeWrite, func(w http.ResponseWriter, r *http.Request) {
			s.handleUpdateMetricMetadata(w, r, segments[1])
		})
	case segments[0] == "query" && len(segments) == 2 && method == http.MethodPost:
		s.routeQuery(writer, request, segments[1])
	case segments[0] == "retention" && len(segments) == 2 && method == http.MethodPut:
		s.require(writer, request, scopeWrite, func(w http.ResponseWriter, r *http.Request) {
			s.handleSetRetention(w, r, segments[1])
		})
	case segments[0] == "backup" && len(segments) == 2 && method == http.MethodPost:
		s.require(writer, request, scopeWrite, func(w http.ResponseWriter, r *http.Request) {
			s.handleBackup(w, r, segments[1])
		})
	case segments[0] == "admin" && len(segments) >= 2:
		s.routeAdmin(writer, request, method, segments)
	default:
		notFound(writer, method, path)
	}
}

// routeAuth handles the credential exchange endpoints (login is unauthenticated).
func (s *Server) routeAuth(writer http.ResponseWriter, request *http.Request, method string, segments []string) {
	if len(segments) != 2 {
		notFound(writer, method, request.URL.Path)
		return
	}
	switch segments[1] {
	case "login":
		if method != http.MethodPost {
			methodNotAllowed(writer, "POST")
			return
		}
		s.handleLogin(writer, request)
	case "session":
		if method != http.MethodGet {
			methodNotAllowed(writer, "GET")
			return
		}
		s.require(writer, request, scopeNone, s.handleSession)
	case "logout":
		if method != http.MethodPost {
			methodNotAllowed(writer, "POST")
			return
		}
		s.require(writer, request, scopeNone, s.handleLogout)
	default:
		notFound(writer, method, request.URL.Path)
	}
}

// routeQuery dispatches the four query primitives plus queryAt (query scope).
func (s *Server) routeQuery(writer http.ResponseWriter, request *http.Request, action string) {
	switch action {
	case "range":
		s.require(writer, request, scopeQuery, s.handleQueryRange)
	case "last":
		s.require(writer, request, scopeQuery, s.handleQueryLast)
	case "last-batch":
		s.require(writer, request, scopeQuery, s.handleQueryLastBatch)
	case "batch":
		s.require(writer, request, scopeQuery, s.handleQueryBatch)
	case "count":
		s.require(writer, request, scopeQuery, s.handleQueryCount)
	case "aggregate":
		s.require(writer, request, scopeQuery, s.handleQueryAggregate)
	case "at":
		s.require(writer, request, scopeQuery, s.handleQueryAt)
	default:
		notFound(writer, request.Method, request.URL.Path)
	}
}

// routeAdmin dispatches the user/token administration endpoints (admin scope).
func (s *Server) routeAdmin(writer http.ResponseWriter, request *http.Request, method string, segments []string) {
	switch {
	case segments[1] == "users" && len(segments) == 2:
		switch method {
		case http.MethodGet:
			s.require(writer, request, scopeAdmin, s.handleListUsers)
		case http.MethodPost:
			s.require(writer, request, scopeAdmin, s.handleCreateUser)
		default:
			methodNotAllowed(writer, "GET, POST")
		}
	case segments[1] == "users" && len(segments) == 3:
		switch method {
		case http.MethodPut:
			s.require(writer, request, scopeAdmin, func(w http.ResponseWriter, r *http.Request) {
				s.handleUpdateUser(w, r, segments[2])
			})
		case http.MethodDelete:
			s.require(writer, request, scopeAdmin, func(w http.ResponseWriter, r *http.Request) {
				s.handleDeleteUser(w, r, segments[2])
			})
		default:
			methodNotAllowed(writer, "PUT, DELETE")
		}
	case segments[1] == "tokens" && len(segments) == 2:
		switch method {
		case http.MethodGet:
			s.require(writer, request, scopeAdmin, s.handleListTokens)
		case http.MethodPost:
			s.require(writer, request, scopeAdmin, s.handleIssueToken)
		default:
			methodNotAllowed(writer, "GET, POST")
		}
	case segments[1] == "tokens" && len(segments) == 3 && method == http.MethodDelete:
		s.require(writer, request, scopeAdmin, func(w http.ResponseWriter, r *http.Request) {
			s.handleRevokeToken(w, r, segments[2])
		})
	default:
		notFound(writer, method, request.URL.Path)
	}
}

// splitPath splits /api/v1/... into segments (the caller strips the "/api/v1/" prefix).
func splitPath(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return []string{}
	}
	return strings.Split(trimmed, "/")
}

// isCompatPath reports whether the path belongs to the Influx compatibility surface (the adapter
// answers even 404/501 on these paths).
func isCompatPath(path string) bool {
	switch path {
	case "/ping", "/write", "/query":
		return true
	}
	return strings.HasPrefix(path, "/api/v2/") || strings.HasPrefix(path, "/api/v3/")
}
