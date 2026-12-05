// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Static console hosting: `/` 302 → `/admin/`, `/admin` 301 → `/admin/`, SPA hosting with the
// index.html fallback, path traversal rejection and the MIME table of the reference runtime.

package server

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// mimeTypeByExtension mirrors MIME_TYPE_BY_EXTENSION of the reference implementation.
var mimeTypeByExtension = map[string]string{
	".html":  "text/html; charset=utf-8",
	".htm":   "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".map":   "application/json; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".gif":   "image/gif",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8",
}

const fallbackMimeType = "application/octet-stream"

// handleStatic serves the redirects and the console assets.
func (s *Server) handleStatic(writer http.ResponseWriter, request *http.Request) {
	pathName := request.URL.Path
	if pathName == "/" {
		if !s.config.AdminEnabled {
			notFound(writer, request.Method, pathName)
			return
		}
		// 302 (not 301) so browsers do not cache the redirect.
		http.Redirect(writer, request, "/admin/", http.StatusFound)
		return
	}
	if pathName == "/admin" {
		// 301 so relative ./assets/... URLs resolve against /admin/.
		http.Redirect(writer, request, "/admin/", http.StatusMovedPermanently)
		return
	}
	if !s.config.AdminEnabled {
		notFound(writer, request.Method, pathName)
		return
	}
	if s.staticRoot == "" {
		notFound(writer, request.Method, pathName)
		return
	}

	relative := strings.TrimPrefix(strings.TrimPrefix(pathName, "/admin/"), "/admin")
	relative = strings.TrimPrefix(relative, "/")
	if relative == "" {
		relative = "index.html"
	}
	// Reject traversal attempts before touching the filesystem.
	cleaned := path.Clean("/" + relative)
	if strings.Contains(relative, "..") || !strings.HasPrefix(cleaned, "/") {
		notFound(writer, request.Method, pathName)
		return
	}
	target := filepath.Join(s.staticRoot, filepath.FromSlash(cleaned))
	root, err := filepath.Abs(s.staticRoot)
	if err != nil {
		notFound(writer, request.Method, pathName)
		return
	}
	resolved, err := filepath.Abs(target)
	if err != nil || !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
		notFound(writer, request.Method, pathName)
		return
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		// SPA fallback: unknown paths serve the single-page entry point.
		resolved = filepath.Join(s.staticRoot, "index.html")
		info, err = os.Stat(resolved)
		if err != nil {
			notFound(writer, request.Method, pathName)
			return
		}
	}
	content, err := os.ReadFile(resolved)
	if err != nil {
		notFound(writer, request.Method, pathName)
		return
	}
	extension := strings.ToLower(filepath.Ext(resolved))
	writer.Header().Set("Content-Type", mimeTypeByExtension[extension])
	if mimeTypeByExtension[extension] == "" {
		writer.Header().Set("Content-Type", fallbackMimeType)
	}
	writer.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = writer.Write(content)
	}
}
