package headroom

// Gateway-level MCP tools: they let an MCP client (Cursor, Claude Desktop,
// etc.) inspect the router without opening the dashboard. The tools are
// read-only by design — an MCP client should never mutate gateway state.
//
// All tools accept a context-free JSON-RPC call and query the db.Repo that
// NewMCPServer receives. If the repo is nil (unit tests create the server
// without one), every tool returns a clear "not configured" error.

import (
	"context"
	"fmt"
	"sort"
	"time"

	"encoding/json/jsontext"
	json "encoding/json/v2"

	"9router/proxy/internal/db"
)

// gatewayToolDefs are the tool definitions added to mcpTools when a Repo is
// available. They are appended by init() so the tools/list answer stays a
// single var.
var gatewayToolDefs = []mcpTool{
	{
		Name: "gateway_list_combos",
		Description: "List all configured model combos. Returns each combo's " +
			"name, strategy, member models and active status.",
		InputSchema: jsontext.Value(`{
  "type": "object",
  "properties": {}
}`),
	},
	{
		Name: "gateway_list_providers",
		Description: "List connected providers. Returns each connected " +
			"provider as `{provider, active: true}`.",
		InputSchema: jsontext.Value(`{
  "type": "object",
  "properties": {}
}`),
	},
	{
		Name: "gateway_usage_summary",
		Description: "Usage statistics grouped by provider for a time window. " +
			"Returns requests, errors, prompt/completion tokens, cost and " +
			"last-used timestamp per provider.",
		InputSchema: jsontext.Value(`{
  "type": "object",
  "properties": {
    "since": {"type": "string", "description": "ISO-8601 date or datetime; defaults to 24 hours ago"}
  }
}`),
	},
	{
		Name: "gateway_health",
		Description: "Gateway health check. Returns status, uptime, " +
			"connected provider count, combo count and compression stats.",
		InputSchema: jsontext.Value(`{
  "type": "object",
  "properties": {}
}`),
	},
}

func init() {
	mcpTools = append(mcpTools, gatewayToolDefs...)
	mcpToolsList = struct {
		Tools []mcpTool `json:"tools"`
	}{Tools: mcpTools}
}

// toolListCombos returns every configured combo with its members.
func (s *MCPServer) toolListCombos(ctx context.Context) (any, *mcpRPCError) {
	if s.repo == nil {
		return nil, rpcError(mcpErrInternal, "gateway database not configured")
	}
	combos, err := s.repo.GetCombos()
	if err != nil {
		return nil, rpcError(mcpErrInternal, "list combos: %v", err)
	}
	type comboEntry struct {
		Name     string   `json:"name"`
		Strategy string   `json:"strategy,omitempty"`
		Members  []string `json:"members"`
	}
	out := make([]comboEntry, 0, len(combos))
	for _, c := range combos {
		// GetCombos already loaded each combo's models JSON; parse it in place
		// instead of issuing a query per row (AGENTS.md §4.A).
		members, err := db.ParseComboModels(c.Models)
		if err != nil {
			continue
		}
		ms := make([]string, len(members))
		for i, m := range members {
			ms[i] = m.Model
		}
		out = append(out, comboEntry{Name: c.Name, Strategy: c.Strategy, Members: ms})
	}
	text, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return nil, rpcError(mcpErrInternal, "encode combos: %v", err)
	}
	return mcpToolsCallResult{Content: []mcpTextContent{{Type: "text", Text: string(text)}}}, nil
}

// toolListProviders returns providers with active connection counts.
func (s *MCPServer) toolListProviders(ctx context.Context) (any, *mcpRPCError) {
	if s.repo == nil {
		return nil, rpcError(mcpErrInternal, "gateway database not configured")
	}
	connected, err := s.repo.GetConnectedProviders(ctx)
	if err != nil {
		return nil, rpcError(mcpErrInternal, "list providers: %v", err)
	}
	type provEntry struct {
		Provider string `json:"provider"`
		Active   bool   `json:"active"`
	}
	out := make([]provEntry, 0, len(connected))
	for p := range connected {
		out = append(out, provEntry{Provider: p, Active: true})
	}
	// The entries come from a map; sort so clients see stable output order.
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	text, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return nil, rpcError(mcpErrInternal, "encode providers: %v", err)
	}
	return mcpToolsCallResult{Content: []mcpTextContent{{Type: "text", Text: string(text)}}}, nil
}

// toolUsageSummary returns per-provider usage stats since a given timestamp.
func (s *MCPServer) toolUsageSummary(args jsontext.Value) (any, *mcpRPCError) {
	if s.repo == nil {
		return nil, rpcError(mcpErrInternal, "gateway database not configured")
	}
	var a struct {
		Since string `json:"since"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, rpcError(mcpErrInvalidParams, "invalid usage arguments: %v", err)
		}
	}
	if a.Since == "" {
		a.Since = time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	} else {
		normalized, err := normalizeSince(a.Since)
		if err != nil {
			return nil, rpcError(mcpErrInvalidParams, "invalid since: %v", err)
		}
		a.Since = normalized
	}
	rows, err := s.repo.GetUsageGroupByProviderSince(a.Since)
	if err != nil {
		return nil, rpcError(mcpErrInternal, "query usage: %v", err)
	}
	type usageRow struct {
		Provider         string  `json:"provider"`
		Requests         int     `json:"requests"`
		Errors           int     `json:"errors"`
		PromptTokens     int     `json:"prompt_tokens"`
		CompletionTokens int     `json:"completion_tokens"`
		Cost             float64 `json:"cost"`
		LastUsed         string  `json:"last_used"`
	}
	out := make([]usageRow, len(rows))
	for i, r := range rows {
		out[i] = usageRow{
			Provider:         r.Provider,
			Requests:         r.Requests,
			Errors:           r.Errors,
			PromptTokens:     r.PromptTokens,
			CompletionTokens: r.CompletionTokens,
			Cost:             r.Cost,
			LastUsed:         r.LastUsed,
		}
	}
	text, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return nil, rpcError(mcpErrInternal, "encode usage: %v", err)
	}
	return mcpToolsCallResult{Content: []mcpTextContent{{Type: "text", Text: string(text)}}}, nil
}

// toolGatewayHealth returns a health snapshot.
func (s *MCPServer) toolGatewayHealth(ctx context.Context) (any, *mcpRPCError) {
	connected := 0
	combos := 0
	if s.repo != nil {
		if ps, err := s.repo.GetConnectedProviders(ctx); err == nil {
			connected = len(ps)
		}
		if cs, err := s.repo.GetCombos(); err == nil {
			combos = len(cs)
		}
	}

	snap := s.snapshot()
	health := map[string]any{
		"status":              "ok",
		"connected_providers": connected,
		"combos":              combos,
		"compressions":        snap.Compressions,
		"tokens_saved":        snap.TokensSaved,
		"uptime_seconds":      int(time.Since(s.startedAt).Seconds()),
	}
	text, err := json.Marshal(health, json.Deterministic(true))
	if err != nil {
		return nil, rpcError(mcpErrInternal, "encode health: %v", err)
	}
	return mcpToolsCallResult{Content: []mcpTextContent{{Type: "text", Text: string(text)}}}, nil
}

// normalizeSince parses an ISO-8601 date or datetime and returns it as UTC
// RFC3339. usageHistory timestamps are stored as UTC RFC3339 TEXT and SQLite
// compares them lexicographically, so a local-offset cutoff like
// "2026-11-29T17:00:00+07:00" would silently compare wrong against
// "2026-11-29T10:00:00Z" and drop every row.
func normalizeSince(s string) (string, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	if d, err := time.Parse("2006-01-02", s); err == nil {
		return d.UTC().Format(time.RFC3339), nil
	}
	return "", fmt.Errorf("not an ISO-8601 date or datetime: %q", s)
}

// repoFor is a compile-time anchor that ties gateway_tools.go to the db
// package. If the import path changes, this fails to build.
var _ *db.Repo
