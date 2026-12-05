// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Built-in API reference: GET /api/docs (self-contained HTML page) and GET /api/docs/openapi.json
// (OpenAPI 3.1 document), both generated from the endpoint metadata embedded below. The metadata is
// the canonical rtdb-node packages/server src/api-docs.json document, and this file ports the Node
// renderers so the Go runtime serves exactly the same contract description. Design points mirror the
// Node module:
//   - the page is one self-contained HTML document (inline CSS + a tiny filter script): no CDN, so
//     it works on an air-gapped industrial network;
//   - it is always public, like /status and /metrics: it exposes the contract shape, never data;
//   - endpoints are filtered by the running configuration (compat.influx.enabled, admin.enabled), so
//     the page never advertises a route the instance does not serve.

package server

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"smartsite.top/ss-rtdb/rtdb-go/rtdbserver/config"
)

// API reference routes and response content types (shared with the route table in server.go).
const (
	apiDocsPath            = "/api/docs"
	apiDocsSpecPath        = "/api/docs/openapi.json"
	apiDocsContentType     = "text/html; charset=utf-8"
	apiDocsSpecContentType = "application/json; charset=utf-8"
)

/* ---------- Model ---------- */

// apiDocScope is the credential an endpoint requires ("none" is always public, "any" accepts any
// valid credential).
type apiDocScope = string

// apiDocParameter is one path, query or header parameter.
type apiDocParameter struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
}

// apiDocField is one field of a JSON request body.
type apiDocField struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
}

// apiDocBody documents a request body: its accepted media types and, for JSON bodies, the fields.
// Fields is nil for raw Line Protocol bodies.
type apiDocBody struct {
	MediaTypes []string      `json:"mediaTypes"`
	Fields     []apiDocField `json:"fields"`
}

// apiDocSuccess is the success status code and its response description.
type apiDocSuccess struct {
	Status      int    `json:"status"`
	Description string `json:"description"`
}

// apiDocEndpoint is one row of the reference table.
type apiDocEndpoint struct {
	Group      string            `json:"group"`
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Summary    string            `json:"summary"`
	Scope      apiDocScope       `json:"scope"`
	Parameters []apiDocParameter `json:"parameters"`
	Body       *apiDocBody       `json:"body"`
	Success    apiDocSuccess     `json:"success"`
	Notes      []string          `json:"notes"`
	// Console marks endpoints that are only served while the static console (admin.enabled) is on.
	Console bool `json:"console"`
	// OpenAPI mirrors the optional `openApi` field: nil keeps the endpoint in the OpenAPI document,
	// while a pointer to false marks redirects and static hosting that must stay out of it.
	OpenAPI *bool `json:"openApi"`
}

// apiDocFamily is the top-level partition: the native contract versus the InfluxDB adapter.
type apiDocFamily struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Routes      string `json:"routes"`
	Description string `json:"description"`
}

// apiDocGroup is a group of endpoints inside one family.
type apiDocGroup struct {
	ID          string `json:"id"`
	Family      string `json:"family"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// apiDocUnsupported is a recognized-but-unsupported InfluxDB endpoint (answered with 501 plus a
// migration hint).
type apiDocUnsupported struct {
	Paths   []string `json:"paths"`
	Message string   `json:"message"`
	Hint    string   `json:"hint"`
}

/* ---------- Shared metadata ---------- */

// apiDocsJSON is the canonical endpoint metadata shared with the Node runtime. It is generated in
// rtdb-node packages/server src/api-docs.json and copied here verbatim by `npm run sync:api-docs`;
// `npm run check:api-docs` fails when the two copies drift apart.
//
//go:embed apidocs.json
var apiDocsJSON []byte

// apiDocData mirrors the JSON document shape.
type apiDocData struct {
	Families    []apiDocFamily      `json:"families"`
	Groups      []apiDocGroup       `json:"groups"`
	Endpoints   []apiDocEndpoint    `json:"endpoints"`
	Unsupported []apiDocUnsupported `json:"unsupported"`
}

// apiDocTables is the decoded document; the four slices below alias its arrays.
var apiDocTables = decodeAPIDocsJSON()

// The tables keep their historical names so the renderers and the OpenAPI builder stay unchanged.
var (
	apiDocFamilies           = apiDocTables.Families
	apiDocGroups             = apiDocTables.Groups
	apiDocEndpoints          = apiDocTables.Endpoints
	apiDocUnsupportedEntries = apiDocTables.Unsupported
)

// decodeAPIDocsJSON decodes the embedded document exactly once at package initialization; malformed
// content is a build defect, not a runtime condition.
func decodeAPIDocsJSON() apiDocData {
	var tables apiDocData
	if err := json.Unmarshal(apiDocsJSON, &tables); err != nil {
		panic("server: cannot decode embedded apidocs.json: " + err.Error())
	}
	return tables
}

/* ---------- Selection ---------- */

// apiDocGroupByID indexes the group table (unknown ids fall back to the native family).
func apiDocGroupByID(id string) (apiDocGroup, bool) {
	for _, group := range apiDocGroups {
		if group.ID == id {
			return group, true
		}
	}
	return apiDocGroup{}, false
}

// apiDocFamilyOf derives the API family of an endpoint from its group.
func apiDocFamilyOf(endpoint apiDocEndpoint) string {
	group, ok := apiDocGroupByID(endpoint.Group)
	if !ok {
		return "native"
	}
	return group.Family
}

// visibleEndpoints returns the endpoints this configuration actually serves, in table order.
func visibleEndpoints(cfg config.Config) []apiDocEndpoint {
	visible := make([]apiDocEndpoint, 0, len(apiDocEndpoints))
	for _, endpoint := range apiDocEndpoints {
		if apiDocFamilyOf(endpoint) == "influx" && !cfg.CompatInfluxEnabled {
			continue
		}
		if endpoint.Console && !cfg.AdminEnabled {
			continue
		}
		visible = append(visible, endpoint)
	}
	return visible
}

/* ---------- OpenAPI 3.1 ---------- */

var (
	nonAlphanumericPattern = regexp.MustCompile(`[^a-zA-Z0-9]+`)
	inlineCodePattern      = regexp.MustCompile("`([^`]+)`")
)

// operationIDOf builds the OpenAPI operationId (method plus the underscored path).
func operationIDOf(endpoint apiDocEndpoint) string {
	suffix := strings.Trim(nonAlphanumericPattern.ReplaceAllString(endpoint.Path, "_"), "_")
	return strings.ToLower(endpoint.Method) + "_" + suffix
}

// openAPITypeOf maps a documented type to its OpenAPI schema type.
func openAPITypeOf(typ string) string {
	if strings.HasSuffix(typ, "[]") {
		return "array"
	}
	switch typ {
	case "integer", "number", "boolean", "object":
		return typ
	default:
		return "string"
	}
}

// openAPIParameter renders one parameter object.
func openAPIParameter(parameter apiDocParameter) map[string]any {
	schema := map[string]any{"type": openAPITypeOf(parameter.Type)}
	if strings.HasSuffix(parameter.Type, "[]") {
		schema["items"] = map[string]any{"type": openAPITypeOf(strings.TrimSuffix(parameter.Type, "[]"))}
	}
	return map[string]any{
		"name":        parameter.Name,
		"in":          parameter.In,
		"required":    parameter.Required,
		"description": parameter.Description,
		"schema":      schema,
	}
}

// openAPIRequestBody renders the requestBody object; only JSON bodies gain a field schema.
func openAPIRequestBody(body *apiDocBody) map[string]any {
	content := map[string]any{}
	for _, mediaType := range body.MediaTypes {
		if body.Fields == nil || mediaType != "application/json" {
			content[mediaType] = map[string]any{"schema": map[string]any{"type": "string"}}
			continue
		}
		properties := map[string]any{}
		required := []any{}
		for _, field := range body.Fields {
			schema := map[string]any{"type": openAPITypeOf(field.Type), "description": field.Description}
			if strings.HasSuffix(field.Type, "[]") {
				schema["items"] = map[string]any{"type": openAPITypeOf(strings.TrimSuffix(field.Type, "[]"))}
			}
			properties[field.Name] = schema
			if field.Required {
				required = append(required, field.Name)
			}
		}
		schema := map[string]any{"type": "object", "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		content[mediaType] = map[string]any{"schema": schema}
	}
	return map[string]any{"required": true, "content": content}
}

// buildOpenAPIDocument builds the OpenAPI 3.1 document for the endpoints this configuration serves.
func buildOpenAPIDocument(cfg config.Config) map[string]any {
	paths := map[string]any{}
	tags := make([]any, 0, len(apiDocFamilies)+len(apiDocGroups))
	for _, family := range apiDocFamilies {
		tags = append(tags, map[string]any{"name": family.ID, "description": family.Description})
	}
	for _, group := range apiDocGroups {
		tags = append(tags, map[string]any{"name": group.ID, "description": group.Description})
	}

	for _, endpoint := range visibleEndpoints(cfg) {
		if endpoint.OpenAPI != nil && !*endpoint.OpenAPI {
			continue
		}
		family := apiDocFamilyOf(endpoint)
		operation := map[string]any{
			"operationId": operationIDOf(endpoint),
			"tags":        []any{family, endpoint.Group},
			"x-family":    family,
			"summary":     endpoint.Summary,
			"responses": map[string]any{
				strconv.Itoa(endpoint.Success.Status): map[string]any{
					"description": endpoint.Success.Description,
					"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}},
				},
				"4XX": map[string]any{
					"description": "Request error",
					"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}},
				},
				"5XX": map[string]any{
					"description": "Server error",
					"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}},
				},
			},
		}
		if len(endpoint.Notes) > 0 {
			operation["description"] = strings.Join(endpoint.Notes, " ")
		}
		if endpoint.Scope == "none" {
			operation["security"] = []any{}
		} else {
			operation["security"] = []any{
				map[string]any{"bearerAuth": []any{}},
				map[string]any{"basicAuth": []any{}},
			}
		}
		if len(endpoint.Parameters) > 0 {
			parameters := make([]any, 0, len(endpoint.Parameters))
			for _, parameter := range endpoint.Parameters {
				parameters = append(parameters, openAPIParameter(parameter))
			}
			operation["parameters"] = parameters
		}
		if endpoint.Body != nil {
			operation["requestBody"] = openAPIRequestBody(endpoint.Body)
		}
		methods, ok := paths[endpoint.Path].(map[string]any)
		if !ok {
			methods = map[string]any{}
			paths[endpoint.Path] = methods
		}
		methods[strings.ToLower(endpoint.Method)] = operation
	}

	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "ss-rtdb HTTP API",
			"version": serverVersion,
			"description": "Real-time / time-series database. Native API under /api/v1 plus the InfluxDB compatibility adapter. " +
				"Generated from the server route metadata; see /api/docs for the human-readable reference.",
			"license": map[string]any{"name": "Apache-2.0", "url": "https://www.apache.org/licenses/LICENSE-2.0"},
		},
		"servers": []any{map[string]any{"url": "/"}},
		"tags":    tags,
		"paths":   paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{"type": "http", "scheme": "bearer"},
				"basicAuth":  map[string]any{"type": "http", "scheme": "basic"},
			},
			"schemas": map[string]any{
				"Error": map[string]any{
					"type":     "object",
					"required": []any{"error", "message"},
					"properties": map[string]any{
						"error":   map[string]any{"type": "string", "description": "Stable machine-readable error code."},
						"message": map[string]any{"type": "string", "description": "Human-readable detail."},
						"details": map[string]any{"type": "array", "items": map[string]any{}, "description": "Optional per-line or per-window details."},
					},
				},
			},
		},
	}
}

// marshalOpenAPI serializes the document with two-space indentation (no HTML escaping, no trailing
// newline), matching the Node JSON.stringify(..., null, 2) output.
func marshalOpenAPI(document map[string]any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

/* ---------- HTML reference ---------- */

// escapeHTML escapes the five HTML metacharacters (same replacements as the Node helper).
func escapeHTML(value string) string {
	var builder strings.Builder
	builder.Grow(len(value))
	for _, char := range value {
		switch char {
		case '&':
			builder.WriteString("&amp;")
		case '<':
			builder.WriteString("&lt;")
		case '>':
			builder.WriteString("&gt;")
		case '"':
			builder.WriteString("&quot;")
		case '\'':
			builder.WriteString("&#39;")
		default:
			builder.WriteRune(char)
		}
	}
	return builder.String()
}

// formatInline escapes a documentation string and turns `code` spans into <code> elements.
func formatInline(value string) string {
	return inlineCodePattern.ReplaceAllString(escapeHTML(value), "<code>$1</code>")
}

// scopeLabel maps a scope to its human-readable badge label.
func scopeLabel(scope apiDocScope) string {
	switch scope {
	case "none":
		return "public"
	case "any":
		return "any credential"
	default:
		return scope
	}
}

// anchorOf builds the per-endpoint anchor id.
func anchorOf(endpoint apiDocEndpoint) string {
	return strings.ToLower(endpoint.Method) + "-" + strings.Trim(nonAlphanumericPattern.ReplaceAllString(endpoint.Path, "-"), "-")
}

// familyTag is the short badge text of a family.
func familyTag(familyID string) string {
	if familyID == "native" {
		return "ss-rtdb"
	}
	return "InfluxDB"
}

// renderParameterTable renders the parameter table of one endpoint.
func renderParameterTable(parameters []apiDocParameter) string {
	var rows strings.Builder
	for _, parameter := range parameters {
		required := "optional"
		if parameter.Required {
			required = "required"
		}
		rows.WriteString("<tr><td><code>" + escapeHTML(parameter.Name) + "</code></td><td>" + escapeHTML(parameter.In) + "</td>")
		rows.WriteString("<td>" + escapeHTML(parameter.Type) + "</td><td>" + required + "</td>")
		rows.WriteString("<td>" + formatInline(parameter.Description) + "</td></tr>")
	}
	return `<table class="params"><thead><tr><th>Name</th><th>In</th><th>Type</th><th>Required</th><th>Description</th></tr></thead>` +
		"<tbody>" + rows.String() + "</tbody></table>"
}

// renderFieldTable renders the JSON body field table of one endpoint.
func renderFieldTable(fields []apiDocField) string {
	var rows strings.Builder
	for _, field := range fields {
		required := "optional"
		if field.Required {
			required = "required"
		}
		rows.WriteString("<tr><td><code>" + escapeHTML(field.Name) + "</code></td><td>" + escapeHTML(field.Type) + "</td>")
		rows.WriteString("<td>" + required + "</td><td>" + formatInline(field.Description) + "</td></tr>")
	}
	return `<table class="params"><thead><tr><th>Field</th><th>Type</th><th>Required</th><th>Description</th></tr></thead>` +
		"<tbody>" + rows.String() + "</tbody></table>"
}

// renderBody renders the media types and the optional field table of a request body.
func renderBody(body *apiDocBody) string {
	mediaTypes := make([]string, 0, len(body.MediaTypes))
	for _, mediaType := range body.MediaTypes {
		mediaTypes = append(mediaTypes, "<code>"+escapeHTML(mediaType)+"</code>")
	}
	chain := []string{`<p class="hint-line">Body: ` + strings.Join(mediaTypes, ", ") + `</p>`}
	if len(body.Fields) > 0 {
		chain = append(chain, renderFieldTable(body.Fields))
	}
	return strings.Join(chain, "")
}

// renderEndpoint renders one endpoint article.
func renderEndpoint(endpoint apiDocEndpoint) string {
	family := apiDocFamilyOf(endpoint)
	groupTitle := endpoint.Group
	if group, ok := apiDocGroupByID(endpoint.Group); ok {
		groupTitle = group.Title
	}
	// The family / group names are part of the search index, so filtering by "influx" or "backup" works.
	search := strings.ToLower(strings.Join([]string{endpoint.Method, endpoint.Path, endpoint.Summary, family, groupTitle}, " "))
	parts := []string{}
	parts = append(parts, `<article class="endpoint" id="`+anchorOf(endpoint)+`" data-search="`+escapeHTML(search)+`">`)
	parts = append(parts,
		`<div class="endpoint-head">`+
			`<span class="method `+strings.ToLower(endpoint.Method)+`">`+endpoint.Method+`</span>`+
			`<code class="path">`+escapeHTML(endpoint.Path)+`</code>`+
			`<span class="scope scope-`+endpoint.Scope+`">`+escapeHTML(scopeLabel(endpoint.Scope))+`</span>`+
			`</div>`)
	parts = append(parts, `<p class="summary">`+formatInline(endpoint.Summary)+`</p>`)
	if len(endpoint.Parameters) > 0 {
		parts = append(parts, renderParameterTable(endpoint.Parameters))
	}
	if endpoint.Body != nil {
		parts = append(parts, renderBody(endpoint.Body))
	}
	parts = append(parts, `<p class="success"><span class="status">`+strconv.Itoa(endpoint.Success.Status)+`</span> `+
		formatInline(endpoint.Success.Description)+`</p>`)
	if len(endpoint.Notes) > 0 {
		items := make([]string, 0, len(endpoint.Notes))
		for _, note := range endpoint.Notes {
			items = append(items, `<li>`+formatInline(note)+`</li>`)
		}
		parts = append(parts, `<ul class="notes">`+strings.Join(items, "")+`</ul>`)
	}
	parts = append(parts, `</article>`)
	return strings.Join(parts, "\n")
}

// renderGroup renders one group section (empty string when it has no visible endpoint).
func renderGroup(group apiDocGroup, endpoints []apiDocEndpoint) string {
	if len(endpoints) == 0 {
		return ""
	}
	articles := make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		articles = append(articles, renderEndpoint(endpoint))
	}
	return `<section class="group" data-group="true" id="group-` + group.ID + `">` +
		`<h2>` + escapeHTML(group.Title) + `<span class="count">` + strconv.Itoa(len(endpoints)) + `</span></h2>` +
		`<p class="group-desc">` + formatInline(group.Description) + `</p>` +
		strings.Join(articles, "\n") +
		`</section>`
}

// renderFamily renders one top-level family block (heading plus its groups and optional extra HTML).
func renderFamily(family apiDocFamily, groups []apiDocGroupView, extraHTML string) string {
	total := 0
	groupChunks := make([]string, 0, len(groups))
	for _, entry := range groups {
		total += len(entry.endpoints)
		groupChunks = append(groupChunks, renderGroup(entry.group, entry.endpoints))
	}
	return `<section class="family" id="family-` + family.ID + `" data-family="` + family.ID + `">` +
		`<header class="family-head">` +
		`<div class="family-title"><span class="family-tag ` + family.ID + `">` + familyTag(family.ID) + `</span>` +
		`<h2>` + escapeHTML(family.Title) + `<span class="count">` + strconv.Itoa(total) + `</span></h2></div>` +
		`<code class="family-routes">` + escapeHTML(family.Routes) + `</code>` +
		`<p class="family-desc">` + formatInline(family.Description) + `</p>` +
		`</header>` +
		strings.Join(groupChunks, "\n") +
		extraHTML +
		`</section>`
}

// renderUnsupported renders the 501 table (InfluxDB family only).
func renderUnsupported(entries []apiDocUnsupported) string {
	if len(entries) == 0 {
		return ""
	}
	var rows strings.Builder
	for _, entry := range entries {
		search := strings.ToLower(strings.Join(entry.Paths, " ") + " " + entry.Message + " " + entry.Hint)
		paths := make([]string, 0, len(entry.Paths))
		for _, path := range entry.Paths {
			paths = append(paths, "<code>"+escapeHTML(path)+"</code>")
		}
		rows.WriteString(`<tr class="unsupported-row" data-search="` + escapeHTML(search) + `">`)
		rows.WriteString(`<td>` + strings.Join(paths, "<br>") + `</td>`)
		rows.WriteString(`<td>` + formatInline(entry.Message) + `</td><td>` + formatInline(entry.Hint) + `</td></tr>`)
	}
	return `<section class="group" id="unsupported">` +
		`<h2>Recognized but not implemented<span class="count">501</span></h2>` +
		`<p class="group-desc">` + formatInline("These InfluxDB endpoints answer `501` with a machine-readable `message` and a migration `hint`.") + `</p>` +
		`<table class="params"><thead><tr><th>Path</th><th>Message</th><th>Hint</th></tr></thead>` +
		`<tbody>` + rows.String() + `</tbody></table>` +
		`</section>`
}

// renderIntro renders the page intro: title, lede, family cards and the facts / auth / scope / error
// reference blocks.
func renderIntro(cfg config.Config, families []apiDocFamilyView) string {
	compat := "disabled"
	if cfg.CompatInfluxEnabled {
		compat = "enabled (InfluxQL: <code>" + escapeHTML(cfg.CompatInfluxInfluxQL) + "</code>)"
	}
	consoleState := "disabled (<code>admin.enabled=false</code>)"
	if cfg.AdminEnabled {
		consoleState = "served at <code>/admin/</code>"
	}
	var cards strings.Builder
	for _, entry := range families {
		cards.WriteString(`<a class="family-card ` + entry.family.ID + `" href="#family-` + entry.family.ID + `">`)
		cards.WriteString(`<span class="family-card-head">`)
		cards.WriteString(`<span class="family-tag ` + entry.family.ID + `">` + familyTag(entry.family.ID) + `</span>`)
		cards.WriteString(`<span class="family-card-count">` + strconv.Itoa(entry.count) + ` endpoints</span></span>`)
		cards.WriteString(`<span class="family-card-title">` + escapeHTML(entry.family.Title) + `</span>`)
		cards.WriteString(`<span class="family-card-desc">` + formatInline(entry.family.Description) + `</span>`)
		cards.WriteString(`<code class="family-card-routes">` + escapeHTML(entry.family.Routes) + `</code></a>`)
	}
	return `<section class="intro">` +
		`<h1>ss-rtdb API reference</h1>` +
		`<p class="lede">Two separate surfaces, generated from the running configuration: the native ss-rtdb ` +
		`contract and the InfluxDB compatibility adapter. Machine-readable copy: ` +
		`<a href="` + apiDocsSpecPath + `">` + apiDocsSpecPath + `</a>.</p>` +
		`<div class="family-cards">` + cards.String() + `</div>` +
		`<div class="facts">` +
		`<div><span class="fact-label">Version</span><span>` + escapeHTML(serverVersion) + `</span></div>` +
		`<div><span class="fact-label">Base path</span><code>/api/v1</code></div>` +
		`<div><span class="fact-label">InfluxDB compatibility</span><span>` + compat + `</span></div>` +
		`<div><span class="fact-label">Web console</span><span>` + consoleState + `</span></div>` +
		`</div>` +
		`<h3>Authentication</h3>` +
		`<table class="params"><thead><tr><th>Mode</th><th>Header</th></tr></thead><tbody>` +
		`<tr><td><code>token</code> (default)</td><td><code>Authorization: Bearer &lt;token&gt;</code></td></tr>` +
		`<tr><td><code>basic</code></td><td><code>Authorization: Basic base64(username:password)</code></td></tr>` +
		`<tr><td>InfluxDB 2.x clients</td><td><code>Authorization: Token &lt;token&gt;</code> (compatibility endpoints only)</td></tr>` +
		`<tr><td>Sign in</td><td><code>POST /api/v1/auth/login</code> → <code>{token}</code></td></tr>` +
		`</tbody></table>` +
		`<h3>Scopes</h3>` +
		`<p class="hint-line"><span class="scope scope-none">public</span> no credential · ` +
		`<span class="scope scope-query">query</span> read · ` +
		`<span class="scope scope-write">write</span> ingest / retention / backup · ` +
		`<span class="scope scope-admin">admin</span> users and tokens.</p>` +
		`<h3>Errors</h3>` +
		`<p class="hint-line">Non-2xx responses are JSON: <code>{"error":"E_CODE","message":"…","details":[]}</code>. ` +
		`Compatibility endpoints use the InfluxDB family shape (<code>{"code","message","hint"?}</code> for v2, ` +
		`<code>{"error","hint"?}</code> for v1/v3). <code>429</code> carries <code>Retry-After: 1</code>.</p>` +
		`</section>`
}

// apiDocGroupView binds a group to its visible endpoints.
type apiDocGroupView struct {
	group     apiDocGroup
	endpoints []apiDocEndpoint
}

// apiDocFamilyView binds a family to its visible groups and endpoint count.
type apiDocFamilyView struct {
	family apiDocFamily
	groups []apiDocGroupView
	count  int
}

// renderAPIDocsPage renders the self-contained HTML reference for this configuration.
func renderAPIDocsPage(cfg config.Config) string {
	endpoints := visibleEndpoints(cfg)
	groupViews := make([]apiDocGroupView, 0, len(apiDocGroups))
	for _, group := range apiDocGroups {
		groupEndpoints := make([]apiDocEndpoint, 0)
		for _, endpoint := range endpoints {
			if endpoint.Group == group.ID {
				groupEndpoints = append(groupEndpoints, endpoint)
			}
		}
		if len(groupEndpoints) > 0 {
			groupViews = append(groupViews, apiDocGroupView{group: group, endpoints: groupEndpoints})
		}
	}

	// Two top-level families; a family with no visible group disappears entirely (InfluxDB when disabled).
	familyViews := make([]apiDocFamilyView, 0, len(apiDocFamilies))
	for _, family := range apiDocFamilies {
		familyGroups := make([]apiDocGroupView, 0)
		for _, view := range groupViews {
			if view.group.Family == family.ID {
				familyGroups = append(familyGroups, view)
			}
		}
		count := 0
		for _, endpoint := range endpoints {
			if apiDocFamilyOf(endpoint) == family.ID {
				count++
			}
		}
		if len(familyGroups) > 0 {
			familyViews = append(familyViews, apiDocFamilyView{family: family, groups: familyGroups, count: count})
		}
	}

	var toc strings.Builder
	for _, entry := range familyViews {
		var groupLinks strings.Builder
		for _, group := range entry.groups {
			groupLinks.WriteString(`<a class="toc-link" href="#group-` + group.group.ID + `">`)
			groupLinks.WriteString(`<span>` + escapeHTML(group.group.Title) + `</span><span class="count">` + strconv.Itoa(len(group.endpoints)) + `</span></a>`)
		}
		unsupportedLink := ""
		if entry.family.ID == "influx" && len(apiDocUnsupportedEntries) > 0 {
			unsupportedLink = `<a class="toc-link" href="#unsupported"><span>501 responses</span>` +
				`<span class="count">` + strconv.Itoa(len(apiDocUnsupportedEntries)) + `</span></a>`
		}
		toc.WriteString(`<a class="toc-family ` + entry.family.ID + `" href="#family-` + entry.family.ID + `">`)
		toc.WriteString(`<span>` + escapeHTML(entry.family.Title) + `</span><span class="count">` + strconv.Itoa(entry.count) + `</span></a>`)
		toc.WriteString(groupLinks.String())
		toc.WriteString(unsupportedLink)
	}

	bodyChunks := make([]string, 0, len(familyViews))
	for _, entry := range familyViews {
		extra := ""
		if entry.family.ID == "influx" {
			extra = renderUnsupported(apiDocUnsupportedEntries)
		}
		bodyChunks = append(bodyChunks, renderFamily(entry.family, entry.groups, extra))
	}
	body := strings.Join(bodyChunks, "\n")
	consoleLink := ""
	if cfg.AdminEnabled {
		consoleLink = `<a href="/admin/">Console</a>`
	}

	var page strings.Builder
	page.WriteString(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<meta name="robots" content="noindex" />
<title>ss-rtdb API reference · `)
	page.WriteString(escapeHTML(serverVersion))
	page.WriteString(`</title>
<style>
:root {
  --bg: #f5f7fb;
  --panel: #ffffff;
  --text: #0f172a;
  --muted: #64748b;
  --line: #e2e8f0;
  --line-strong: #cbd5e1;
  --accent: #2563eb;
  --get: #0284c7;
  --post: #16a34a;
  --put: #d97706;
  --delete: #dc2626;
  --any: #7c3aed;
  --radius: 10px;
}
* { box-sizing: border-box; }
html { scroll-behavior: smooth; }
body {
  margin: 0;
  background: var(--bg);
  color: var(--text);
  font: 14px/1.6 ui-sans-serif, system-ui, -apple-system, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;
}
a { color: var(--accent); text-decoration: none; }
a:hover { text-decoration: underline; }
code, .mono {
  font-family: ui-monospace, SFMono-Regular, "Cascadia Code", Consolas, monospace;
  font-size: 12.5px;
}
.topbar {
  position: sticky;
  top: 0;
  z-index: 20;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 10px 20px;
  background: rgba(255, 255, 255, 0.94);
  backdrop-filter: blur(8px);
  border-bottom: 1px solid var(--line);
}
.brand { display: flex; align-items: center; gap: 10px; font-weight: 650; font-size: 15px; }
.dot { width: 9px; height: 9px; border-radius: 50%; background: var(--accent); box-shadow: 0 0 0 3px rgba(37, 99, 235, 0.15); }
.brand .muted { color: var(--muted); font-weight: 500; }
.ver { padding: 1px 8px; border: 1px solid var(--line-strong); border-radius: 999px; font-size: 11.5px; color: var(--muted); }
.top-links { display: flex; gap: 16px; font-size: 13px; }
.layout { display: grid; grid-template-columns: 258px minmax(0, 1fr); max-width: 1440px; margin: 0 auto; }
.sidebar {
  position: sticky;
  top: 53px;
  align-self: start;
  max-height: calc(100vh - 53px);
  overflow: auto;
  padding: 18px 14px 48px;
  background: var(--panel);
  border-right: 1px solid var(--line);
}
.filter {
  width: 100%;
  height: 34px;
  padding: 0 10px;
  margin-bottom: 14px;
  border: 1px solid var(--line-strong);
  border-radius: 8px;
  font-size: 13px;
  outline: none;
}
.filter:focus { border-color: var(--accent); box-shadow: 0 0 0 3px rgba(37, 99, 235, 0.12); }
.toc { display: flex; flex-direction: column; gap: 2px; }
.toc-link {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  border-radius: 7px;
  color: var(--text);
  font-size: 13px;
}
.toc-link:hover { background: #eef2ff; text-decoration: none; }
.toc-link .count { color: var(--muted); font-size: 11.5px; }
.content { padding: 26px 30px 80px; min-width: 0; }
.intro, .group {
  background: var(--panel);
  border: 1px solid var(--line);
  border-radius: var(--radius);
  padding: 20px 22px;
  margin-bottom: 18px;
}
h1 { margin: 0 0 6px; font-size: 22px; letter-spacing: -0.01em; }
h2 { display: flex; align-items: center; gap: 8px; margin: 0 0 4px; font-size: 17px; }
h3 { margin: 18px 0 8px; font-size: 14px; }
.lede { margin: 0 0 14px; color: var(--muted); }
.group-desc { margin: 0 0 14px; color: var(--muted); font-size: 13px; }
.facts {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 8px 18px;
  padding: 12px 14px;
  background: #f8fafc;
  border: 1px solid var(--line);
  border-radius: 8px;
  font-size: 13px;
}
.facts > div { display: flex; gap: 8px; }
.fact-label { color: var(--muted); min-width: 132px; }
.family-cards {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(280px, 1fr));
  gap: 12px;
  margin: 0 0 16px;
}
.family-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 14px 16px;
  background: var(--panel);
  border: 1px solid var(--line);
  border-left: 3px solid var(--accent);
  border-radius: 9px;
  color: var(--text);
}
.family-card.influx { border-left-color: var(--any); }
.family-card:hover { text-decoration: none; border-color: var(--line-strong); box-shadow: 0 1px 3px rgba(15, 23, 42, 0.06); }
.family-card-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.family-card-count { color: var(--muted); font-size: 12px; }
.family-card-title { font-weight: 650; font-size: 14px; }
.family-card-desc { color: var(--muted); font-size: 12.5px; }
.family-card-routes { color: var(--accent); font-size: 12px; word-break: break-all; }
.family {
  background: var(--panel);
  border: 1px solid var(--line);
  border-top: 3px solid var(--accent);
  border-radius: var(--radius);
  padding: 18px 22px 8px;
  margin-bottom: 18px;
}
.family[data-family="influx"] { border-top-color: var(--any); }
.family-head { padding-bottom: 12px; border-bottom: 1px solid var(--line); margin-bottom: 4px; }
.family-title { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.family-title h2 { margin: 0; font-size: 18px; }
.family-tag {
  padding: 1px 8px;
  border: 1px solid transparent;
  border-radius: 5px;
  font: 600 11px/1.6 ui-monospace, SFMono-Regular, Consolas, monospace;
  letter-spacing: 0.03em;
}
.family-tag.native { background: #e0f2fe; border-color: #bae6fd; color: #075985; }
.family-tag.influx { background: #ede9fe; border-color: #ddd6fe; color: #5b21b6; }
.family-routes { display: block; margin-top: 6px; color: var(--muted); font-size: 12px; }
.family-desc { margin: 6px 0 0; color: var(--muted); font-size: 13px; }
.family .group {
  background: transparent;
  border: none;
  border-radius: 0;
  padding: 14px 0 0;
  margin: 0;
}
.family .group h2 { font-size: 15px; }
.toc-family {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin: 14px 0 4px;
  padding: 6px 10px;
  border-radius: 7px;
  background: #f1f5f9;
  border-left: 3px solid var(--accent);
  color: var(--text);
  font-size: 12.5px;
  font-weight: 650;
}
.toc-family.influx { border-left-color: var(--any); }
.toc-family:hover { background: #e2e8f0; text-decoration: none; }
.toc-family:first-child { margin-top: 0; }
.toc-link { padding-left: 18px; }
.hint-line { margin: 6px 0; color: var(--muted); font-size: 12.8px; }
.endpoint {
  padding: 14px 0 12px;
  border-top: 1px solid var(--line);
}
.endpoint:first-of-type { border-top: none; }
.endpoint-head { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.method {
  min-width: 58px;
  padding: 2px 0;
  border-radius: 5px;
  color: #fff;
  font: 600 11.5px/1.5 ui-monospace, SFMono-Regular, Consolas, monospace;
  text-align: center;
  letter-spacing: 0.02em;
}
.method.get { background: var(--get); }
.method.post { background: var(--post); }
.method.put { background: var(--put); }
.method.delete { background: var(--delete); }
.path { font-size: 13.5px; font-weight: 600; word-break: break-all; }
.scope {
  padding: 1px 8px;
  border-radius: 999px;
  border: 1px solid transparent;
  font-size: 11px;
  letter-spacing: 0.02em;
  text-transform: uppercase;
}
.scope-none { color: #475569; background: #f1f5f9; border-color: #e2e8f0; }
.scope-query { color: #075985; background: #e0f2fe; border-color: #bae6fd; }
.scope-write { color: #166534; background: #dcfce7; border-color: #bbf7d0; }
.scope-admin { color: #9a3412; background: #ffedd5; border-color: #fed7aa; }
.scope-any { color: #5b21b6; background: #ede9fe; border-color: #ddd6fe; }
.summary { margin: 8px 0 10px; }
.params { width: 100%; border-collapse: collapse; margin: 6px 0 10px; font-size: 12.8px; }
.params th, .params td {
  padding: 6px 10px 6px 0;
  text-align: left;
  vertical-align: top;
  border-bottom: 1px solid var(--line);
}
.params th { color: var(--muted); font-weight: 600; font-size: 11.5px; text-transform: uppercase; letter-spacing: 0.03em; }
.params tr:last-child td { border-bottom: none; }
.success { margin: 6px 0; }
.status {
  display: inline-block;
  min-width: 34px;
  padding: 1px 7px;
  border-radius: 5px;
  background: #ecfdf5;
  border: 1px solid #a7f3d0;
  color: #047857;
  font: 600 11.5px/1.5 ui-monospace, SFMono-Regular, Consolas, monospace;
}
.notes { margin: 6px 0 0; padding-left: 20px; color: var(--muted); font-size: 12.8px; }
.notes li { margin: 2px 0; }
.count {
  margin-left: 4px;
  padding: 0 7px;
  border-radius: 999px;
  background: #eef2ff;
  color: var(--accent);
  font-size: 11.5px;
  font-weight: 600;
}
.hidden { display: none !important; }
#empty { display: none; padding: 24px; text-align: center; color: var(--muted); }
#empty.visible { display: block; }
@media (max-width: 900px) {
  .layout { grid-template-columns: 1fr; }
  .sidebar { position: static; max-height: none; border-right: none; border-bottom: 1px solid var(--line); }
  .content { padding: 18px 16px 60px; }
  .top-links { display: none; }
}
</style>
</head>
<body>
<header class="topbar">
  <div class="brand"><span class="dot"></span>ss-rtdb <span class="muted">API reference</span><span class="ver">v`)
	page.WriteString(escapeHTML(serverVersion))
	page.WriteString(`</span></div>
  <div class="top-links">
    `)
	page.WriteString(consoleLink)
	page.WriteString(`
    <a href="` + apiDocsSpecPath + `">OpenAPI 3.1</a>
    <a href="/api/v1/status">Status</a>
  </div>
</header>
<div class="layout">
  <aside class="sidebar">
    <input id="filter" class="filter" type="search" placeholder="Filter endpoints…  ( / )" autocomplete="off" spellcheck="false" />
    <nav class="toc">`)
	page.WriteString(toc.String())
	page.WriteString(`</nav>
  </aside>
  <main class="content">
    `)
	page.WriteString(renderIntro(cfg, familyViews))
	page.WriteString(`
    `)
	page.WriteString(body)
	page.WriteString(`
    <div id="empty">No endpoint matches the filter.</div>
  </main>
</div>
<script>
(function () {
  var filter = document.getElementById('filter');
  var items = Array.prototype.slice.call(document.querySelectorAll('.endpoint, .unsupported-row'));
  var groups = Array.prototype.slice.call(document.querySelectorAll('section.group[data-group]'));
  var families = Array.prototype.slice.call(document.querySelectorAll('section.family'));
  var unsupported = document.getElementById('unsupported');
  var empty = document.getElementById('empty');

  function visibleCount(scope) {
    return scope.querySelectorAll('.endpoint:not(.hidden), .unsupported-row:not(.hidden)').length;
  }

  function applyFilter() {
    var query = filter.value.trim().toLowerCase();
    var visible = 0;
    items.forEach(function (node) {
      var hit = query.length === 0 || (node.getAttribute('data-search') || '').indexOf(query) !== -1;
      node.classList.toggle('hidden', !hit);
      if (hit) visible += 1;
    });
    groups.forEach(function (node) {
      node.classList.toggle('hidden', visibleCount(node) === 0);
    });
    if (unsupported) unsupported.classList.toggle('hidden', visibleCount(unsupported) === 0);
    families.forEach(function (node) {
      node.classList.toggle('hidden', visibleCount(node) === 0);
    });
    if (empty) empty.className = visible === 0 ? 'visible' : '';
  }

  if (filter) {
    filter.addEventListener('input', applyFilter);
    document.addEventListener('keydown', function (event) {
      if (event.key === '/' && document.activeElement !== filter) {
        event.preventDefault();
        filter.focus();
      }
    });
  }
})();
</script>
</body>
</html>
`)
	return page.String()
}
