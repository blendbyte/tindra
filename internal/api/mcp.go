package api

// MCP (Model Context Protocol) integration over the Streamable HTTP transport:
// one POST /mcp endpoint speaking JSON-RPC 2.0, authenticated like every other
// API route (session cookie or Bearer token; tokens are project-scoped and all
// queries are filtered to that project).
//
// The endpoint serves both protocol eras on the same URL:
//   - Modern clients (2026-07-28) are stateless: every request names its
//     protocol version and capabilities in params._meta and mirrors key fields
//     in MCP-Protocol-Version, Mcp-Method and Mcp-Name headers.
//   - Legacy clients (2025-03-26 to 2025-11-25) open with an initialize
//     handshake that negotiates the version.
//
// Spec: https://modelcontextprotocol.io/specification/2026-07-28

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/blendbyte/tindra/internal/alerts"
	"github.com/blendbyte/tindra/internal/storage"
)

const mcpBodyLimit = 64 * 1024 // 64 KB

// mcpModernVersion is the stateless protocol revision. The 2024-11-05 revision
// used the HTTP+SSE transport, which Tindra never implemented, so it is not
// offered to legacy clients.
const mcpModernVersion = "2026-07-28"

var mcpLegacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

const (
	mcpMetaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	mcpMetaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	mcpMetaServerInfo         = "io.modelcontextprotocol/serverInfo"

	mcpErrMethodNotFound      = -32601
	mcpErrInvalidParams       = -32602
	mcpErrHeaderMismatch      = -32020
	mcpErrUnsupportedProtocol = -32022
)

// mcpInstructions is offered to the model when a client connects.
const mcpInstructions = "Tindra is a self-hosted error tracking and performance monitoring server. " +
	"Start with get_overview, then use list_issues and get_issue to investigate errors " +
	"(get_event_detail for the event sections get_issue leaves out), " +
	"list_transactions and get_transaction for slow requests, and get_logs for log lines."

// --- JSON-RPC 2.0 wire types ---

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"` // absent on notifications
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpResponse struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      any         `json:"id"`
	Result  any         `json:"result,omitempty"`
	Error   *mcpErrBody `json:"error,omitempty"`
}

type mcpErrBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func mcpOK(id any, result any) mcpResponse {
	return mcpResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func mcpRPCError(id any, code int, msg string) mcpResponse {
	return mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpErrBody{Code: code, Message: msg}}
}

// mcpToolError is a user-visible tool error (bad params, not found, etc.)
// It becomes isError:true content in the tool result, not a JSON-RPC error.
type mcpToolError struct{ msg string }

func (e mcpToolError) Error() string { return e.msg }

// mcpContent wraps text as an MCP tool content list.
func mcpContent(text string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
}

// mcpContentError wraps an error message as an MCP tool error result.
func mcpContentError(msg string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": "Error: " + msg}},
		"isError": true,
	}
}

// rawIDToAny unmarshals a json.RawMessage ID to a Go value for response echo-back.
func rawIDToAny(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}

func mcpServerInfo() map[string]any {
	version := AppVersion
	if version == "" {
		version = "dev"
	}
	return map[string]any{"name": "tindra", "version": version}
}

func mcpSupportedVersions() []string {
	return append([]string{mcpModernVersion}, mcpLegacyVersions...)
}

func writeMCP(w http.ResponseWriter, status int, resp mcpResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(resp)
}

// handleWellKnownNotFound answers OAuth discovery with a JSON 404. Tindra issues
// MCP tokens in Settings rather than through an OAuth flow, and without this
// route the SPA fallback would answer discovery with an HTML page.
func handleWellKnownNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
}

// handleMCPMethodNotAllowed answers GET and DELETE on /mcp. Earlier transport
// revisions used them for a server stream and session teardown; Tindra keeps
// no sessions and only answers POST.
func (ro *router) handleMCPMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", "POST")
	writeMCP(w, http.StatusMethodNotAllowed, mcpRPCError(nil, -32000, "MCP requires POST with Content-Type: application/json and a Bearer token"))
}

// handleMCP is the single entry-point for the MCP Streamable HTTP transport.
func (ro *router) handleMCP(w http.ResponseWriter, r *http.Request) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, mcpBodyLimit+1))
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}
	if len(body) > mcpBodyLimit {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}

	var req mcpRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeMCP(w, http.StatusOK, mcpRPCError(nil, -32700, "parse error"))
		return
	}

	if req.JSONRPC != "2.0" {
		writeMCP(w, http.StatusOK, mcpRPCError(rawIDToAny(req.ID), -32600, "invalid request"))
		return
	}

	// Notifications carry no id field - acknowledge with 202 and no body.
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// The era follows from the request itself: modern requests name their
	// protocol version in params._meta.
	var p mcpParams
	_ = json.Unmarshal(req.Params, &p)
	if version, ok := p.protocolVersion(); ok {
		status, resp := ro.serveModernMCP(r, req, p, version)
		writeMCP(w, status, resp)
		return
	}
	status, resp := ro.serveLegacyMCP(r.Context(), r, req)
	writeMCP(w, status, resp)
}

// mcpParams holds the request fields the transport inspects before dispatch.
type mcpParams struct {
	Meta map[string]json.RawMessage `json:"_meta"`
	Name string                     `json:"name"`
}

func (p mcpParams) protocolVersion() (string, bool) {
	raw, ok := p.Meta[mcpMetaProtocolVersion]
	if !ok {
		return "", false
	}
	var v string
	_ = json.Unmarshal(raw, &v)
	return v, true
}

// serveModernMCP handles a stateless 2026-07-28 request after checking that
// the mirrored headers agree with the body, so a proxy routing on headers and
// this server acting on the body cannot disagree.
func (ro *router) serveModernMCP(r *http.Request, req mcpRequest, p mcpParams, version string) (int, mcpResponse) {
	id := rawIDToAny(req.ID)
	mismatch := func(format string, args ...any) (int, mcpResponse) {
		return http.StatusBadRequest, mcpRPCError(id, mcpErrHeaderMismatch, "Header mismatch: "+fmt.Sprintf(format, args...))
	}
	if h := r.Header.Get("MCP-Protocol-Version"); h != version {
		return mismatch("MCP-Protocol-Version header %q does not match _meta protocol version %q", h, version)
	}
	if version != mcpModernVersion {
		resp := mcpRPCError(id, mcpErrUnsupportedProtocol, "Unsupported protocol version")
		resp.Error.Data = map[string]any{"supported": mcpSupportedVersions(), "requested": version}
		return http.StatusBadRequest, resp
	}
	if h := r.Header.Get("Mcp-Method"); h != req.Method {
		return mismatch("Mcp-Method header %q does not match method %q", h, req.Method)
	}
	if req.Method == "tools/call" {
		h, err := decodeMCPHeader(r.Header.Get("Mcp-Name"))
		if err != nil || h != p.Name {
			return mismatch("Mcp-Name header does not match tool name %q", p.Name)
		}
	}
	if _, ok := p.Meta[mcpMetaClientCapabilities]; !ok {
		return http.StatusBadRequest, mcpRPCError(id, mcpErrInvalidParams, "_meta is missing "+mcpMetaClientCapabilities)
	}

	var resp mcpResponse
	switch req.Method {
	case "server/discover":
		resp = mcpOK(id, map[string]any{
			"supportedVersions": mcpSupportedVersions(),
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"instructions":      mcpInstructions,
			"ttlMs":             3_600_000,
			"cacheScope":        "public",
		})
	case "tools/list":
		// The tool list is the same for everyone, but it sits behind
		// authentication, so shared caches should not keep it.
		resp = mcpOK(id, map[string]any{"tools": mcpToolList(), "ttlMs": 3_600_000, "cacheScope": "private"})
	case "tools/call":
		resp = ro.mcpCallTool(r.Context(), id, req.Params)
	default:
		return http.StatusNotFound, mcpRPCError(id, mcpErrMethodNotFound, "method not found: "+req.Method)
	}
	if result, ok := resp.Result.(map[string]any); ok && resp.Error == nil {
		result["resultType"] = "complete"
		result["_meta"] = map[string]any{mcpMetaServerInfo: mcpServerInfo()}
	}
	status := http.StatusOK
	if resp.Error != nil && resp.Error.Code == mcpErrInvalidParams {
		status = http.StatusBadRequest
	}
	return status, resp
}

// decodeMCPHeader undoes the =?base64?...?= sentinel clients use for header
// values that are not plain ASCII.
func decodeMCPHeader(v string) (string, error) {
	inner, ok := strings.CutPrefix(v, "=?base64?")
	if !ok {
		return v, nil
	}
	inner, ok = strings.CutSuffix(inner, "?=")
	if !ok {
		return "", errors.New("unterminated base64 header value")
	}
	b, err := base64.StdEncoding.DecodeString(inner)
	return string(b), err
}

// serveLegacyMCP handles clients that negotiate a version with initialize.
func (ro *router) serveLegacyMCP(ctx context.Context, r *http.Request, req mcpRequest) (int, mcpResponse) {
	id := rawIDToAny(req.ID)
	// Since 2025-06-18, requests after initialize name the negotiated version
	// in this header; older clients omit it.
	if h := r.Header.Get("MCP-Protocol-Version"); h != "" && req.Method != "initialize" {
		if h == mcpModernVersion {
			return http.StatusBadRequest, mcpRPCError(id, mcpErrInvalidParams, "_meta is missing "+mcpMetaProtocolVersion)
		}
		if !slices.Contains(mcpLegacyVersions, h) {
			resp := mcpRPCError(id, mcpErrUnsupportedProtocol, "Unsupported protocol version")
			resp.Error.Data = map[string]any{"supported": mcpSupportedVersions(), "requested": h}
			return http.StatusBadRequest, resp
		}
	}
	switch req.Method {
	case "initialize":
		return http.StatusOK, mcpInitialize(id, req.Params)
	case "ping":
		return http.StatusOK, mcpOK(id, map[string]any{})
	case "tools/list":
		return http.StatusOK, mcpOK(id, map[string]any{"tools": mcpToolList()})
	case "tools/call":
		return http.StatusOK, ro.mcpCallTool(ctx, id, req.Params)
	default:
		return http.StatusOK, mcpRPCError(id, mcpErrMethodNotFound, "method not found: "+req.Method)
	}
}

// mcpInitialize answers with the client's version when Tindra supports it and
// otherwise with the newest legacy version, as the handshake requires.
func mcpInitialize(id any, params json.RawMessage) mcpResponse {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	version := mcpLegacyVersions[0]
	if slices.Contains(mcpLegacyVersions, p.ProtocolVersion) {
		version = p.ProtocolVersion
	}
	return mcpOK(id, map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      mcpServerInfo(),
		"instructions":    mcpInstructions,
	})
}

// --- Tool registry ---

func mcpToolList() []map[string]any {
	prop := func(typ, desc string) map[string]any {
		return map[string]any{"type": typ, "description": desc}
	}
	projProp := prop("string", "Scope to a single project ID. Omit for all projects.")

	return []map[string]any{
		{
			"name":        "get_overview",
			"description": "Returns a health summary: open issue count, transaction error rate, cron monitor states, and recently fired alerts.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": projProp},
			},
		},
		{
			"name":        "list_issues",
			"description": "Lists issues with event counts and last-seen times.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": projProp,
					"status":     prop("string", "Filter by status: unresolved, resolved, or ignored. Defaults to unresolved."),
					"level":      prop("string", "Filter by level: error, warning, info, or debug."),
					"search":     prop("string", "Search by issue title substring."),
					"limit":      prop("integer", "Max results (1–50, default 20)."),
				},
			},
		},
		{
			"name":        "get_issue",
			"description": "Returns a single issue plus a trimmed event: the exception with in-app and crashing frames (with source context), the newest 10 breadcrumbs, request URL and method, user, tags, and context names and versions. event.omitted lists the sections that were trimmed or left out; fetch them with get_event_detail. Pass offset to inspect older occurrences (0 = newest).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":     prop("string", "Issue ID or short ID, such as BACKEND-42."),
					"offset": prop("integer", "Event occurrence offset, newest first (0 = latest, default 0)."),
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "get_event_detail",
			"description": "Returns event payload sections in full that get_issue trimmed or left out (see event.omitted), such as all stack frames with variables, all breadcrumbs, request headers and body, contexts, modules, or extra.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"issue_id": prop("string", "Issue ID or short ID, such as BACKEND-42."),
					"offset":   prop("integer", "Event occurrence offset, newest first (0 = latest, default 0)."),
					"sections": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Top-level payload sections to return, e.g. [\"breadcrumbs\", \"request\"]. Omit, or pass [\"all\"], for the full payload.",
					},
				},
				"required": []string{"issue_id"},
			},
		},
		{
			"name":        "list_transactions",
			"description": "Lists transaction summaries sorted by P95 latency descending.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": projProp,
					"name":       prop("string", "Filter by transaction name substring."),
					"hours":      prop("integer", "Lookback window in hours (1–168, default 24)."),
					"limit":      prop("integer", "Max results (1–50, default 20)."),
				},
			},
		},
		{
			"name":        "list_monitors",
			"description": "Lists cron monitors with their current state (ok, error, missed, unknown, in_progress).",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": projProp},
			},
		},
		{
			"name":        "get_monitor",
			"description": "Returns a single cron monitor with its recent check-in history.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"id": prop("string", "Monitor ID.")},
				"required":   []string{"id"},
			},
		},
		{
			"name":        "list_releases",
			"description": "Lists recent releases with new/regressed issue counts and transaction error rates.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id": projProp,
					"limit":      prop("integer", "Max results (1–50, default 10)."),
				},
			},
		},
		{
			"name":        "list_alerts",
			"description": "Lists alert rules with channels, thresholds, and last-fired timestamps.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"project_id": projProp},
			},
		},
		// --- Phase 2: deeper reads ---
		{
			"name":        "get_transaction",
			"description": "Returns a single transaction with its full span waterfall for performance debugging.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"id": prop("string", "Transaction ID.")},
				"required":   []string{"id"},
			},
		},
		{
			"name":        "list_issue_events",
			"description": "Lists recent event occurrences for an issue showing timestamps, environment, and release. Use get_issue with offset for an occurrence's stack trace, and get_event_detail for its full payload.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"issue_id": prop("string", "Issue ID."),
					"limit":    prop("integer", "Max results (1–50, default 20)."),
				},
				"required": []string{"issue_id"},
			},
		},
		{
			"name":        "list_span_summaries",
			"description": "Lists aggregated span performance data grouped by operation. Use type=db for database queries (rows with connection=true are time spent opening connections), type=cache for cache ops, type=jobs for background jobs.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":       prop("string", "Span category: db, cache, or jobs."),
					"project_id": projProp,
					"hours":      prop("integer", "Lookback window in hours (1–720, default 24)."),
				},
				"required": []string{"type"},
			},
		},
		// --- Phase 2: writes (require writable token or session with manage_* permission) ---
		{
			"name":        "update_issue",
			"description": "Updates an issue's status (resolved, ignored, unresolved) or assignee.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          prop("string", "Issue ID."),
					"status":      prop("string", "New status: resolved, ignored, or unresolved."),
					"assignee_id": prop("string", "User ID to assign, or null to unassign."),
				},
				"required": []string{"id"},
			},
		},
		{
			"name":        "bulk_update_issues",
			"description": "Updates the status of multiple issues by ID in one call.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Issue IDs to update."},
					"status": prop("string", "New status: resolved, ignored, or unresolved."),
				},
				"required": []string{"ids", "status"},
			},
		},
		{
			"name":        "get_logs",
			"description": "Searches structured log entries. Useful for correlating errors with application logs.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"project_id":  projProp,
					"level":       prop("string", "Filter by level: trace, debug, info, warn, error, fatal."),
					"search":      prop("string", "Full-text search across log body and attributes."),
					"environment": prop("string", "Filter by environment."),
					"trace_id":    prop("string", "Filter by trace ID to see logs for a specific trace."),
					"limit":       prop("integer", "Max results (1–100, default 50)."),
				},
			},
		},
		{
			"name":        "create_alert_rule",
			"description": "Creates a new alert rule. Requires a writable token or manage_alerts permission.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":          prop("string", "Rule name."),
					"trigger":       prop("string", "Trigger: new_issue, regressed, new_or_regressed, event_count, log_count, cron_missed, cron_error, uptime_down, or uptime_recovered."),
					"channel":       prop("string", "Notification channel: webhook, slack, discord, teams, or email. Push rules are created in the web UI, which knows the people to notify."),
					"webhook_url":   prop("string", "Webhook/Slack/Discord/Teams URL (required for those channels)."),
					"email_to":      prop("string", "Email address (required for email channel)."),
					"threshold":     prop("integer", "Count threshold (required for event_count and log_count)."),
					"window_mins":   prop("integer", "Window in minutes for event_count and log_count (log_count max 60)."),
					"filter_level":  prop("string", "Minimum severity: fatal, error, warning, info, or debug. Required for log_count (fatal, error, or warning)."),
					"filter_search": prop("string", "Log body search (log_count). Required when min level is warning."),
					"filter_environments": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Environments the rule matches, e.g. [\"production\", \"staging\"]. Omit for all environments.",
					},
					"project_id":    prop("string", "Project to apply the rule to. Required for log_count. Defaults to token's project or all projects for session auth."),
					"cooldown_mins": prop("integer", "Minutes between repeated firings (default 60)."),
				},
				"required": []string{"name", "trigger", "channel"},
			},
		},
	}
}

// --- Tool call dispatch ---

func (ro *router) mcpCallTool(ctx context.Context, id any, params json.RawMessage) mcpResponse {
	if len(params) == 0 {
		return mcpRPCError(id, -32602, "params required for tools/call")
	}

	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return mcpRPCError(id, -32602, "invalid params")
	}
	if p.Name == "" {
		return mcpRPCError(id, -32602, "name is required")
	}
	if p.Arguments == nil {
		p.Arguments = map[string]any{}
	}

	var (
		text string
		err  error
	)
	switch p.Name {
	case "get_overview":
		text, err = ro.mcpGetOverview(ctx, p.Arguments)
	case "list_issues":
		text, err = ro.mcpListIssues(ctx, p.Arguments)
	case "get_issue":
		text, err = ro.mcpGetIssue(ctx, p.Arguments)
	case "get_event_detail":
		text, err = ro.mcpGetEventDetail(ctx, p.Arguments)
	case "list_transactions":
		text, err = ro.mcpListTransactions(ctx, p.Arguments)
	case "list_monitors":
		text, err = ro.mcpListMonitors(ctx, p.Arguments)
	case "get_monitor":
		text, err = ro.mcpGetMonitor(ctx, p.Arguments)
	case "list_releases":
		text, err = ro.mcpListReleases(ctx, p.Arguments)
	case "list_alerts":
		text, err = ro.mcpListAlerts(ctx, p.Arguments)
	case "get_transaction":
		text, err = ro.mcpGetTransaction(ctx, p.Arguments)
	case "list_issue_events":
		text, err = ro.mcpListIssueEvents(ctx, p.Arguments)
	case "list_span_summaries":
		text, err = ro.mcpListSpanSummaries(ctx, p.Arguments)
	case "get_logs":
		text, err = ro.mcpGetLogs(ctx, p.Arguments)
	case "update_issue":
		text, err = ro.mcpUpdateIssue(ctx, p.Arguments)
	case "bulk_update_issues":
		text, err = ro.mcpBulkUpdateIssues(ctx, p.Arguments)
	case "create_alert_rule":
		text, err = ro.mcpCreateAlertRule(ctx, p.Arguments)
	default:
		return mcpOK(id, mcpContentError("unknown tool: "+p.Name))
	}

	if toolErr, ok := errors.AsType[mcpToolError](err); ok {
		return mcpOK(id, mcpContentError(toolErr.msg))
	}
	if err != nil {
		slog.Error("mcp tool error", "tool", p.Name, "err", err)
		return mcpRPCError(id, -32603, "internal error")
	}
	return mcpOK(id, mcpContent(text))
}

// --- Argument helpers ---

// mcpRequestedProjectIDs returns the project the caller asked for: the token's
// own project for bearer tokens (any argument is ignored), otherwise the
// project_id argument, or nil for no preference.
func mcpRequestedProjectIDs(ctx context.Context, args map[string]any) []string {
	if tokenProjID, ok := ctx.Value(ctxTokenProjID).(string); ok && tokenProjID != "" {
		return []string{tokenProjID}
	}
	if v, _ := args["project_id"].(string); v != "" {
		return []string{v}
	}
	return nil
}

// mcpProjectIDs returns the effective project ID list for a request. Bearer
// token requests are always scoped to the token's project, ignoring any
// argument. A session user who cannot see every project is limited to the
// ones they can see, like scopedProjectIDs does for REST.
func mcpProjectIDs(ctx context.Context, args map[string]any) []string {
	return restrictProjectIDs(accessFromContext(ctx), mcpRequestedProjectIDs(ctx, args))
}

func mcpArgString(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

// mcpArgStrings reads a string array argument, skipping non-string items.
// A lone string counts as a one-item array, since models sometimes send one.
func mcpArgStrings(args map[string]any, key string) []string {
	if s, ok := args[key].(string); ok {
		return []string{s}
	}
	raw, ok := args[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func mcpArgInt(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func mcpArgLimit(args map[string]any, key string, def, max int) int {
	n := mcpArgInt(args, key, def)
	if n < 1 {
		n = 1
	}
	if n > max {
		n = max
	}
	return n
}

// --- Tool implementations ---

func (ro *router) mcpGetOverview(ctx context.Context, args map[string]any) (string, error) {
	projectIDs := mcpProjectIDs(ctx, args)

	openCount, err := storage.CountAllIssues(ctx, ro.pool, storage.IssueFilter{
		Status:     "open",
		ProjectIDs: projectIDs,
	})
	if err != nil {
		return "", fmt.Errorf("count issues: %w", err)
	}

	monitors, err := storage.ListCronMonitors(ctx, ro.pool, projectIDs)
	if err != nil {
		return "", fmt.Errorf("list monitors: %w", err)
	}
	monitorStates := map[string]int{}
	for _, m := range monitors {
		monitorStates[m.State]++
	}

	tokenProjID, _ := ctx.Value(ctxTokenProjID).(string)
	allRules, err := storage.ListAlertRules(ctx, ro.pool, tokenProjID)
	if err != nil {
		return "", fmt.Errorf("list alert rules: %w", err)
	}
	allRules = slices.DeleteFunc(allRules, func(rule *storage.AlertRule) bool { return !ruleVisible(ctx, rule) })
	cutoff := time.Now().Add(-24 * time.Hour)
	firingCount := 0
	for _, rule := range allRules {
		if rule.LastFiredAt == nil || !rule.LastFiredAt.After(cutoff) {
			continue
		}
		if len(projectIDs) > 0 && !ruleMatchesProjects(rule, projectIDs) {
			continue
		}
		firingCount++
	}

	summaries, err := storage.ListTransactionSummaries(ctx, ro.pool, projectIDs, 24, 0, "", "", "", "", "")
	if err != nil {
		return "", fmt.Errorf("list tx summaries: %w", err)
	}

	result := map[string]any{
		"open_issues":       openCount,
		"monitors":          monitorStates,
		"firing_alerts_24h": firingCount,
	}
	if len(summaries) > 0 {
		var total float64
		for _, s := range summaries {
			total += s.FailureRate
		}
		result["transaction_error_rate"] = fmt.Sprintf("%.2f%%", total/float64(len(summaries))*100)
	}

	b, _ := json.Marshal(result)
	return string(b), nil
}

func (ro *router) mcpListIssues(ctx context.Context, args map[string]any) (string, error) {
	status := mcpArgString(args, "status")
	if status == "" {
		status = "open"
	}
	filter := storage.IssueFilter{
		Status:     status,
		Level:      mcpArgString(args, "level"),
		Title:      mcpArgString(args, "search"),
		ProjectIDs: mcpProjectIDs(ctx, args),
		Limit:      mcpArgLimit(args, "limit", 20, 50),
	}
	issues, err := storage.ListAllIssues(ctx, ro.pool, filter)
	if err != nil {
		return "", fmt.Errorf("list issues: %w", err)
	}
	if issues == nil {
		issues = []*storage.Issue{}
	}
	b, _ := json.Marshal(issues)
	return string(b), nil
}

// mcpIssueEvent is the event attached to get_issue, matching GET /api/issues/{id}/events/latest.
type mcpIssueEvent struct {
	ID         string          `json:"id"`
	TraceID    *string         `json:"trace_id,omitempty"`
	ReceivedAt time.Time       `json:"received_at"`
	Payload    json.RawMessage `json:"payload"`
	// Omitted names the payload sections trimmed or dropped; get_event_detail
	// returns them in full.
	Omitted []string `json:"omitted,omitempty"`
}

func (ro *router) mcpGetIssue(ctx context.Context, args map[string]any) (string, error) {
	issue, err := ro.mcpIssueInScope(ctx, mcpArgString(args, "id"))
	if err != nil {
		return "", err
	}

	out := struct {
		*storage.Issue
		Event      *mcpIssueEvent        `json:"event,omitempty"`
		PerfEvents *[]*storage.PerfEvent `json:"perf_events,omitempty"`
	}{Issue: issue}

	ev, payload, err := ro.mcpIssueEventAt(ctx, issue, mcpArgInt(args, "offset", 0))
	if err != nil {
		return "", err
	}
	if ev != nil {
		trimmed, omitted := mcpTrimEvent(payload)
		out.Event = &mcpIssueEvent{
			ID:         ev.ID,
			TraceID:    ev.TraceID,
			ReceivedAt: ev.ReceivedAt,
			Payload:    trimmed,
			Omitted:    omitted,
		}
	}

	if issue.Kind == "n1_query" {
		perfEvents, err := storage.ListPerfEvents(ctx, ro.pool, issue.ID, 25)
		if err != nil {
			return "", fmt.Errorf("list perf events: %w", err)
		}
		if perfEvents == nil {
			perfEvents = []*storage.PerfEvent{}
		}
		out.PerfEvents = &perfEvents
	}

	b, _ := json.Marshal(out)
	return string(b), nil
}

func (ro *router) mcpListTransactions(ctx context.Context, args map[string]any) (string, error) {
	projectIDs := mcpProjectIDs(ctx, args)
	hours := min(max(mcpArgInt(args, "hours", 24), 1), 168)
	limit := mcpArgLimit(args, "limit", 20, 50)

	summaries, err := storage.ListTransactionSummaries(ctx, ro.pool, projectIDs, hours, 0, "", mcpArgString(args, "name"), "", "", "")
	if err != nil {
		return "", fmt.Errorf("list transactions: %w", err)
	}
	if len(summaries) > limit {
		summaries = summaries[:limit]
	}
	if summaries == nil {
		summaries = []*storage.TransactionSummary{}
	}
	b, _ := json.Marshal(summaries)
	return string(b), nil
}

func (ro *router) mcpListMonitors(ctx context.Context, args map[string]any) (string, error) {
	monitors, err := storage.ListCronMonitors(ctx, ro.pool, mcpProjectIDs(ctx, args))
	if err != nil {
		return "", fmt.Errorf("list monitors: %w", err)
	}
	if monitors == nil {
		monitors = []*storage.CronMonitor{}
	}
	b, _ := json.Marshal(monitors)
	return string(b), nil
}

func (ro *router) mcpGetMonitor(ctx context.Context, args map[string]any) (string, error) {
	id := mcpArgString(args, "id")
	if id == "" {
		return "", mcpToolError{"id is required"}
	}
	monitor, err := storage.GetCronMonitor(ctx, ro.pool, id)
	if err != nil {
		return "", fmt.Errorf("get monitor: %w", err)
	}
	if monitor == nil {
		return "", mcpToolError{"monitor not found"}
	}
	if !projectAllowed(ctx, monitor.ProjectID) {
		return "", mcpToolError{"monitor not found"}
	}
	b, _ := json.Marshal(monitor)
	return string(b), nil
}

func (ro *router) mcpListReleases(ctx context.Context, args map[string]any) (string, error) {
	releases, err := storage.ListReleases(ctx, ro.pool, storage.ReleaseFilter{
		ProjectIDs: mcpProjectIDs(ctx, args),
		Limit:      mcpArgLimit(args, "limit", 10, 50),
	})
	if err != nil {
		return "", fmt.Errorf("list releases: %w", err)
	}
	if releases == nil {
		releases = []*storage.Release{}
	}
	b, _ := json.Marshal(releases)
	return string(b), nil
}

func (ro *router) mcpListAlerts(ctx context.Context, args map[string]any) (string, error) {
	projID, _ := ctx.Value(ctxTokenProjID).(string)
	rules, err := storage.ListAlertRules(ctx, ro.pool, projID)
	if err != nil {
		return "", fmt.Errorf("list alert rules: %w", err)
	}
	rules = slices.DeleteFunc(rules, func(rule *storage.AlertRule) bool { return !ruleVisible(ctx, rule) })

	projectIDs := mcpProjectIDs(ctx, args)
	if len(projectIDs) > 0 {
		var filtered []*storage.AlertRule
		for _, rule := range rules {
			if ruleMatchesProjects(rule, projectIDs) {
				filtered = append(filtered, rule)
			}
		}
		rules = filtered
	}
	if rules == nil {
		rules = []*storage.AlertRule{}
	}
	// Webhook URLs are credentials and recipients are people; never hand
	// either to an LLM context.
	for _, rule := range rules {
		redactRuleWebhook(rule)
		redactRuleRecipients(rule)
	}
	b, _ := json.Marshal(rules)
	return string(b), nil
}

// ruleMatchesProjects reports whether an alert rule's project list intersects with the given IDs.
func ruleMatchesProjects(rule *storage.AlertRule, projectIDs []string) bool {
	for _, rp := range rule.ProjectIDs {
		if slices.Contains(projectIDs, rp) {
			return true
		}
	}
	return false
}

// --- Write permission check ---

// mcpCheckWrite verifies that the caller is allowed to perform a write operation.
// It mirrors the REST rules: bearer tokens carry no user permissions, so they may
// only perform the project-scoped writes REST allows them (tokenAllowed), and only
// when writable and scoped to a project. Session users must hold the named permission.
func mcpCheckWrite(ctx context.Context, perm string, tokenAllowed bool) error {
	if tokenProjID, isToken := ctx.Value(ctxTokenProjID).(string); isToken {
		// Unscoped tokens are read-only over REST too.
		if !tokenAllowed || tokenProjID == "" {
			return mcpToolError{"API tokens cannot perform this operation; sign in with a user that has " + perm}
		}
		if writable, _ := ctx.Value(ctxTokenWritable).(bool); !writable {
			return mcpToolError{"this token is read-only; create a writable token to use write operations"}
		}
		return nil
	}
	p := permsFromContext(ctx)
	if p == nil {
		return mcpToolError{"permission denied"}
	}
	switch perm {
	case "manage_issues":
		if !p.ManageIssues {
			return mcpToolError{"manage_issues permission required"}
		}
	case "manage_alerts":
		if !p.ManageAlerts {
			return mcpToolError{"manage_alerts permission required"}
		}
	}
	return nil
}

// --- Phase 2: deeper read tools ---

func (ro *router) mcpGetTransaction(ctx context.Context, args map[string]any) (string, error) {
	id := mcpArgString(args, "id")
	if id == "" {
		return "", mcpToolError{"id is required"}
	}
	tx, err := storage.GetTransaction(ctx, ro.pool, id)
	if err != nil {
		return "", fmt.Errorf("get transaction: %w", err)
	}
	if tx == nil {
		return "", mcpToolError{"transaction not found"}
	}
	if !projectAllowed(ctx, tx.ProjectID) {
		return "", mcpToolError{"transaction not found"}
	}
	spans, err := storage.GetSpansForTransaction(ctx, ro.pool, id)
	if err != nil {
		return "", fmt.Errorf("get spans: %w", err)
	}
	type spanOut struct {
		SpanID        string `json:"span_id"`
		ParentSpanID  string `json:"parent_span_id,omitempty"`
		Op            string `json:"op"`
		Description   string `json:"description,omitempty"`
		Status        string `json:"status"`
		StartOffsetMs int64  `json:"start_offset_ms"`
		DurationMs    int    `json:"duration_ms"`
	}
	spansOut := make([]spanOut, 0, len(spans))
	for _, s := range spans {
		spansOut = append(spansOut, spanOut{
			SpanID:        s.SpanID,
			ParentSpanID:  s.ParentSpanID,
			Op:            s.Op,
			Description:   s.Description,
			Status:        s.Status,
			StartOffsetMs: s.StartTimestamp.Sub(tx.StartTimestamp).Milliseconds(),
			DurationMs:    s.DurationMs,
		})
	}
	result := map[string]any{"transaction": tx, "spans": spansOut}
	b, _ := json.Marshal(result)
	return string(b), nil
}

func (ro *router) mcpListIssueEvents(ctx context.Context, args map[string]any) (string, error) {
	issueID := mcpArgString(args, "issue_id")
	if issueID == "" {
		return "", mcpToolError{"issue_id is required"}
	}
	// Verify issue exists and enforce project scope.
	issue, err := storage.GetIssueMetadata(ctx, ro.pool, issueID)
	if err != nil {
		return "", fmt.Errorf("get issue: %w", err)
	}
	if issue == nil {
		return "", mcpToolError{"issue not found"}
	}
	if !projectAllowed(ctx, issue.ProjectID) {
		return "", mcpToolError{"issue not found"}
	}
	limit := mcpArgLimit(args, "limit", 20, 50)
	events, _, err := storage.ListEventsForIssue(ctx, ro.pool, issueID, nil, nil, limit)
	if err != nil {
		return "", fmt.Errorf("list events: %w", err)
	}
	if events == nil {
		events = []storage.EventSummary{}
	}
	b, _ := json.Marshal(events)
	return string(b), nil
}

func (ro *router) mcpListSpanSummaries(ctx context.Context, args map[string]any) (string, error) {
	category := mcpArgString(args, "type")
	switch category {
	case "db", "cache":
		// valid as-is
	case "jobs":
		category = "job" // storage uses "job" internally
	default:
		return "", mcpToolError{"type must be db, cache, or jobs"}
	}
	hours := min(max(mcpArgInt(args, "hours", 24), 1), 720)
	summaries, err := storage.GetSpanSummaries(ctx, ro.pool, category, mcpProjectIDs(ctx, args), hours, "", "")
	if err != nil {
		return "", fmt.Errorf("get span summaries: %w", err)
	}
	if summaries == nil {
		summaries = []*storage.SpanSummary{}
	}
	b, _ := json.Marshal(summaries)
	return string(b), nil
}

func (ro *router) mcpGetLogs(ctx context.Context, args map[string]any) (string, error) {
	limit := mcpArgLimit(args, "limit", 50, 100)
	filter := storage.LogFilter{
		ProjectIDs:  mcpProjectIDs(ctx, args),
		Level:       mcpArgString(args, "level"),
		Search:      mcpArgString(args, "search"),
		Environment: mcpArgString(args, "environment"),
		TraceID:     mcpArgString(args, "trace_id"),
		Limit:       limit,
		// Tokens must not learn transaction IDs from other projects via trace links.
		TraceProjectIDs: projectScope(ctx),
	}
	logs, _, err := storage.ListLogs(ctx, ro.pool, filter)
	if err != nil {
		return "", fmt.Errorf("list logs: %w", err)
	}
	if logs == nil {
		logs = []*storage.Log{}
	}
	b, _ := json.Marshal(logs)
	return string(b), nil
}

// --- Phase 2: write tools ---

func (ro *router) mcpUpdateIssue(ctx context.Context, args map[string]any) (string, error) {
	// Tokens may change status (like the project-scoped REST PATCH) but not the
	// assignee, which REST only allows for sessions.
	status := mcpArgString(args, "status")
	if err := mcpCheckWrite(ctx, "manage_issues", status != ""); err != nil {
		return "", err
	}
	id := mcpArgString(args, "id")
	if id == "" {
		return "", mcpToolError{"id is required"}
	}
	id, found, err := ro.resolveIssueRef(ctx, id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", mcpToolError{"issue not found"}
	}
	issue, err := storage.GetIssueMetadata(ctx, ro.pool, id)
	if err != nil {
		return "", fmt.Errorf("get issue: %w", err)
	}
	if issue == nil {
		return "", mcpToolError{"issue not found"}
	}
	if !projectAllowed(ctx, issue.ProjectID) {
		return "", mcpToolError{"issue not found"}
	}

	actor := actorFromContext(ctx)
	var updated *storage.Issue
	if status != "" {
		updated, err = storage.UpdateIssueStatus(ctx, ro.pool, issue.ProjectID, id, status, nil)
		if err != nil {
			return "", fmt.Errorf("update issue: %w", err)
		}
		if updated == nil {
			return "", mcpToolError{"issue not found"}
		}
		storage.WriteAuditLog(ro.pool, storage.AuditEntry{
			EventType:  "issue.status_changed",
			ActorID:    actor,
			ActorToken: auditTokenFromContext(ctx),
			ProjectID:  &issue.ProjectID,
			TargetID:   &id,
			Details:    map[string]any{"status": status},
		})
		if err := storage.InsertIssueHistory(ctx, ro.pool, storage.IssueHistoryEntry{
			IssueID:   id,
			ActorID:   actor,
			EventType: "status_changed",
			Details:   map[string]any{"from": issue.Status, "to": status},
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			slog.Error("insert issue history (mcp status)", "err", err)
		}
	} else {
		// assignee update - raw value may be nil (unassign) or a string
		var assigneeID *string
		if v, ok := args["assignee_id"].(string); ok && v != "" {
			assigneeID = &v
		}
		updated, err = storage.UpdateIssueAssignee(ctx, ro.pool, id, assigneeID)
		if errors.Is(err, storage.ErrAssigneeCannotSeeProject) {
			return "", mcpToolError{err.Error()}
		}
		if err != nil {
			return "", fmt.Errorf("update issue: %w", err)
		}
		if updated == nil {
			return "", mcpToolError{"issue not found"}
		}
		details := map[string]any{"to_id": nil}
		if assigneeID != nil {
			details["to_id"] = *assigneeID
		}
		storage.WriteAuditLog(ro.pool, storage.AuditEntry{
			EventType: "issue.assignee_changed",
			ActorID:   actor,
			ProjectID: &issue.ProjectID,
			TargetID:  &id,
			Details:   details,
		})
		if err := storage.InsertIssueHistory(ctx, ro.pool, storage.IssueHistoryEntry{
			IssueID:   id,
			ActorID:   actor,
			EventType: "assigned",
			Details:   details,
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			slog.Error("insert issue history (mcp assignee)", "err", err)
		}
	}
	b, _ := json.Marshal(updated)
	return string(b), nil
}

func (ro *router) mcpBulkUpdateIssues(ctx context.Context, args map[string]any) (string, error) {
	if err := mcpCheckWrite(ctx, "manage_issues", true); err != nil {
		return "", err
	}
	rawIDs, ok := args["ids"].([]any)
	if !ok || len(rawIDs) == 0 {
		return "", mcpToolError{"ids must be a non-empty array"}
	}
	ids := make([]string, 0, len(rawIDs))
	for _, v := range rawIDs {
		if s, ok := v.(string); ok && s != "" {
			ids = append(ids, s)
		}
	}
	if len(ids) == 0 {
		return "", mcpToolError{"ids must be a non-empty array of strings"}
	}
	if len(ids) > maxIssueIDsPerRequest {
		return "", mcpToolError{fmt.Sprintf("at most %d ids per call", maxIssueIDsPerRequest)}
	}
	status := mcpArgString(args, "status")
	if status == "" {
		return "", mcpToolError{"status is required"}
	}

	// Restrict to the caller's projects (a token's own, or the ones a session
	// user can see) to prevent cross-project writes.
	updated, err := storage.BulkUpdateIssueStatus(ctx, ro.pool, ids, status, nil, projectScope(ctx))
	if err != nil {
		return "", fmt.Errorf("bulk update: %w", err)
	}
	actor := actorFromContext(ctx)
	storage.WriteAuditLog(ro.pool, storage.AuditEntry{
		EventType:  "issue.bulk_status_changed",
		ActorID:    actor,
		ActorToken: auditTokenFromContext(ctx),
		Details:    map[string]any{"status": status, "count": len(updated)},
	})
	now := time.Now().UTC()
	entries := make([]storage.IssueHistoryEntry, 0, len(updated))
	for _, issueID := range updated {
		entries = append(entries, storage.IssueHistoryEntry{
			IssueID: issueID, ActorID: actor, EventType: "status_changed", Details: map[string]any{"to": status}, CreatedAt: now,
		})
	}
	if err := storage.InsertIssueHistoryBatch(ctx, ro.pool, entries); err != nil {
		slog.Error("insert bulk issue history (mcp)", "err", err)
	}
	b, _ := json.Marshal(map[string]any{"updated": len(updated)})
	return string(b), nil
}

func (ro *router) mcpCreateAlertRule(ctx context.Context, args map[string]any) (string, error) {
	if err := mcpCheckWrite(ctx, "manage_alerts", false); err != nil {
		return "", err
	}

	name := mcpArgString(args, "name")
	trigger := mcpArgString(args, "trigger")
	channel := mcpArgString(args, "channel")
	if name == "" || trigger == "" || channel == "" {
		return "", mcpToolError{"name, trigger, and channel are required"}
	}
	if channel == "push" {
		// Recipients are people, and tokens cannot list users.
		return "", mcpToolError{"push rules are created in the web UI"}
	}

	rule := &storage.AlertRule{
		Name:         name,
		Trigger:      trigger,
		Channel:      channel,
		Enabled:      true,
		CooldownMins: mcpArgInt(args, "cooldown_mins", 60),
	}

	// Project scoping: bearer token forces its own project; session may specify one.
	// A session user who cannot see every project must name theirs, since a rule
	// with no project covers all of them.
	projectIDs := mcpRequestedProjectIDs(ctx, args)
	if !ruleProjectsAllowed(ctx, projectIDs) {
		return "", mcpToolError{errRuleProjectsForbidden}
	}
	if len(projectIDs) > 0 {
		rule.ProjectIDs = projectIDs
	}

	if v := mcpArgString(args, "webhook_url"); v != "" {
		rule.WebhookURL = &v
	}
	if v := mcpArgString(args, "email_to"); v != "" {
		rule.EmailTo = &v
	}
	if v := mcpArgInt(args, "threshold", 0); v > 0 {
		rule.Threshold = &v
	}
	if v := mcpArgInt(args, "window_mins", 0); v > 0 {
		rule.WindowMins = &v
	}
	if v := mcpArgString(args, "filter_level"); v != "" {
		rule.FilterLevel = &v
	}
	if v := mcpArgString(args, "filter_search"); v != "" {
		rule.FilterSearch = &v
	}
	rule.FilterEnvironments = mcpArgStrings(args, "filter_environments")
	if rule.FilterEnvironments == nil {
		// The single-environment argument this tool took before.
		if v := mcpArgString(args, "filter_environment"); v != "" {
			rule.FilterEnvironments = []string{v}
		}
	}

	if msg := validateAlertRule(rule); msg != "" {
		return "", mcpToolError{msg}
	}
	if (channel == "webhook" || channel == "slack" || channel == "discord" || channel == "teams") && rule.WebhookURL != nil {
		if err := alerts.ValidateWebhookURL(ctx, *rule.WebhookURL, ro.webhookAllowPrivateIPs); err != nil {
			return "", mcpToolError{err.Error()}
		}
	}
	created, err := storage.CreateAlertRule(ctx, ro.pool, rule)
	if err != nil {
		return "", fmt.Errorf("create alert rule: %w", err)
	}
	storage.WriteAuditLog(ro.pool, storage.AuditEntry{
		EventType: "alert_rule.created",
		ActorID:   actorFromContext(ctx),
		TargetID:  &created.ID,
		Details:   map[string]any{"name": created.Name, "trigger": created.Trigger},
	})
	b, _ := json.Marshal(created)
	return string(b), nil
}
