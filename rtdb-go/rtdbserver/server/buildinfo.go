// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Build identity of the running server (`GET /api/v1/status` → `build`, `GET /health` → `version`).
// The release pipeline injects BuildVersion / BuildDate with -ldflags -X (bin/publish-rtdb.bat), so a
// package reports its tag and build timestamp while a plain `go run` reports the product version.
// RTDB_BUILD_VERSION / RTDB_BUILD_DATE override both, mirroring the Node runtime.

package server

import (
	"os"
	"strings"
)

// BuildVersion is the release tag injected at link time (for example "v0.2.3"); empty for a source build.
var BuildVersion = ""

// BuildDate is the ISO-8601 build timestamp injected at link time; empty for a source build.
var BuildDate = ""

const runtimeBackend = "go"

// releaseVersion returns the release tag when known, otherwise the product version.
func releaseVersion() string {
	if value := strings.TrimSpace(os.Getenv("RTDB_BUILD_VERSION")); value != "" {
		return value
	}
	if value := strings.TrimSpace(BuildVersion); value != "" {
		return value
	}
	return serverVersion
}

// displayVersion drops the tag's leading "v" for /health, the API reference and X-Rtdb-Version, which
// have always reported a bare version number.
func displayVersion() string {
	return strings.TrimPrefix(releaseVersion(), "v")
}

// releaseDate returns the build timestamp, or "" when the binary carries none.
func releaseDate() string {
	if value := strings.TrimSpace(os.Getenv("RTDB_BUILD_DATE")); value != "" {
		return value
	}
	return strings.TrimSpace(BuildDate)
}

// buildStatusBody renders build of GET /api/v1/status (spec/http/status.schema.json).
func buildStatusBody() map[string]any {
	body := map[string]any{
		"backend": runtimeBackend,
		"version": releaseVersion(),
		"builtAt": nil,
	}
	if date := releaseDate(); date != "" {
		body["builtAt"] = date
	}
	return body
}
