package headroom

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/dbtest"
)

// newGatewayTestServer returns an MCP server backed by a real (temp) repo, plus
// the repo so tests can seed combos, connections and usage rows.
func newGatewayTestServer(t *testing.T) (*MCPServer, *db.Repo) {
	t.Helper()
	database, err := db.OpenDatabase(t.TempDir() + "/gateway.sqlite")
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	if err := dbtest.CreateTables(database); err != nil {
		t.Fatalf("CreateTables: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	repo := db.NewRepo(database)
	return NewMCPServer(NewBuiltinEngine(), repo), repo
}

// mcpCallTool runs one tools/call and returns the decoded response.
func mcpCallTool(t *testing.T, srv *MCPServer, name string, args map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	if err != nil {
		t.Fatalf("marshal tools/call: %v", err)
	}
	return mcpRoundTrip(t, srv, http.MethodPost, string(body))
}

// mcpCallToolText runs one tools/call and returns the parsed JSON text payload.
func mcpCallToolText(t *testing.T, srv *MCPServer, name string, args map[string]any) []byte {
	t.Helper()
	out := mcpCallTool(t, srv, name, args)
	if _, isErr := out["error"]; isErr {
		t.Fatalf("tool %s returned error: %#v", name, out["error"])
	}
	return []byte(mcpFirstText(t, out))
}

func TestGatewayListCombos(t *testing.T) {
	srv, repo := newGatewayTestServer(t)
	if err := repo.CreateCombo("c1", "my-combo", "custom", `[{"model":"m-one"},{"model":"m-two"}]`, "", ""); err != nil {
		t.Fatalf("CreateCombo: %v", err)
	}

	var entries []struct {
		Name    string   `json:"name"`
		Members []string `json:"members"`
	}
	if err := json.Unmarshal(mcpCallToolText(t, srv, "gateway_list_combos", nil), &entries); err != nil {
		t.Fatalf("unmarshal combos payload: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "my-combo" {
		t.Fatalf("entries = %#v, want one combo named my-combo", entries)
	}
	if len(entries[0].Members) != 2 || entries[0].Members[0] != "m-one" || entries[0].Members[1] != "m-two" {
		t.Fatalf("members = %#v, want [m-one m-two]", entries[0].Members)
	}
}

func TestGatewayListProvidersSorted(t *testing.T) {
	srv, repo := newGatewayTestServer(t)
	ctx := context.Background()
	for _, p := range []string{"zeta", "alpha"} {
		if err := repo.CreateProviderConnectionFull(ctx, "conn-"+p, p, "apikey", "key-"+p, nil, `{"apiKey":"x"}`); err != nil {
			t.Fatalf("CreateProviderConnectionFull(%s): %v", p, err)
		}
	}

	var entries []struct {
		Provider string `json:"provider"`
		Active   bool   `json:"active"`
	}
	if err := json.Unmarshal(mcpCallToolText(t, srv, "gateway_list_providers", nil), &entries); err != nil {
		t.Fatalf("unmarshal providers payload: %v", err)
	}
	if len(entries) != 2 || entries[0].Provider != "alpha" || entries[1].Provider != "zeta" {
		t.Fatalf("entries = %#v, want sorted [alpha zeta]", entries)
	}
	for _, e := range entries {
		if !e.Active {
			t.Fatalf("entry %#v not active", e)
		}
	}
}

func TestGatewayUsageSummaryNormalizesSince(t *testing.T) {
	srv, repo := newGatewayTestServer(t)
	if err := repo.InsertUsageHistory("openai", "m-one", "", "", "/v1/chat", 10, 5, 0.001, "200", 15, "{}", "{}"); err != nil {
		t.Fatalf("InsertUsageHistory: %v", err)
	}

	// A local-offset cutoff one hour back must normalize to UTC RFC3339 and
	// still match rows written as UTC RFC3339 TEXT (the reviewer's probe:
	// "2026-11-29T17:00:00+07:00" vs rows at 10:00Z used to return []).
	cutoff := time.Now().UTC().Add(-time.Hour).In(time.FixedZone("UTC+7", 7*3600)).Format(time.RFC3339)
	if !strings.HasSuffix(cutoff, "+07:00") {
		t.Fatalf("test setup: cutoff %q is not offset-formatted", cutoff)
	}
	var rows []struct {
		Provider string `json:"provider"`
		Requests int    `json:"requests"`
	}
	if err := json.Unmarshal(mcpCallToolText(t, srv, "gateway_usage_summary", map[string]any{"since": cutoff}), &rows); err != nil {
		t.Fatalf("unmarshal usage payload: %v", err)
	}
	if len(rows) != 1 || rows[0].Provider != "openai" || rows[0].Requests != 1 {
		t.Fatalf("rows = %#v, want one openai row with requests=1", rows)
	}

	// A garbage since is rejected, not silently passed to SQL.
	out := mcpCallTool(t, srv, "gateway_usage_summary", map[string]any{"since": "not-a-date"})
	if _, isErr := out["error"]; !isErr {
		t.Fatalf("expected invalid-params error for garbage since, got %#v", out)
	}
}

func TestGatewayHealth(t *testing.T) {
	srv, repo := newGatewayTestServer(t)
	if err := repo.CreateCombo("c1", "my-combo", "custom", `["m-one"]`, "", ""); err != nil {
		t.Fatalf("CreateCombo: %v", err)
	}

	var health map[string]any
	if err := json.Unmarshal(mcpCallToolText(t, srv, "gateway_health", nil), &health); err != nil {
		t.Fatalf("unmarshal health payload: %v", err)
	}
	if health["status"] != "ok" {
		t.Fatalf("status = %#v, want ok", health["status"])
	}
	if combos, ok := health["combos"].(float64); !ok || combos != 1 {
		t.Fatalf("combos = %#v, want 1", health["combos"])
	}
}

func TestNormalizeSince(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"2026-11-29T17:00:00+07:00", "2026-11-29T10:00:00Z", false},
		{"2026-11-29T10:00:00Z", "2026-11-29T10:00:00Z", false},
		{"2026-11-29", "2026-11-29T00:00:00Z", false},
		{"garbage", "", true},
	}
	for _, c := range cases {
		got, err := normalizeSince(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("normalizeSince(%q) = %q, want error", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("normalizeSince(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

func TestGatewayToolsNilRepo(t *testing.T) {
	srv := NewMCPServer(NewBuiltinEngine(), nil)
	for _, name := range []string{"gateway_list_combos", "gateway_list_providers", "gateway_usage_summary"} {
		out := mcpCallTool(t, srv, name, nil)
		e, ok := out["error"].(map[string]any)
		if !ok {
			t.Fatalf("tool %s: expected error, got %#v", name, out)
		}
		if msg, _ := e["message"].(string); !strings.Contains(msg, fmt.Sprint("not configured")) {
			t.Errorf("tool %s: error message %q does not mention not configured", name, msg)
		}
	}
}
