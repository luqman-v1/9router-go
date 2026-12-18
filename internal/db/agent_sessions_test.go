package db

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The agent-session aggregate (issue #2710, OmniRoute lib/db/agentSessions.ts):
// one row per (client key, client session id), written in the same transaction
// as the usage row so the counters always move together. Requests without a
// client session id join the key's most recent session seen within the idle
// window.

func bundleForSession(session *AgentSessionUpsert) UsageBundleWrite {
	return UsageBundleWrite{
		Provider: "openai", Model: "gpt-probe", ConnectionID: "conn-1",
		APIKey: "sk-****upst", Endpoint: "/v1/chat/completions",
		PromptTokens: 100, CompletionTkns: 50, Cost: 0.01, Status: "success",
		TotalTokens: 150, Meta: `{"provider":"openai"}`, TokensJSON: `{"prompt_tokens":100}`,
		ClientKey: session.ClientKey,
		Session:   session,
	}
}

func agentSessionRowCount(t *testing.T, repo *Repo) int {
	t.Helper()
	var n int
	if err := repo.db.QueryRow(`SELECT COUNT(*) FROM agent_sessions`).Scan(&n); err != nil {
		t.Fatalf("count agent_sessions: %v", err)
	}
	return n
}

// TestAgentSessionBundleUpsertsSameRow pins the aggregate: two requests under
// one (client key, client session id) land on ONE row whose counters sum, and
// the last_* columns carry the latest request.
func TestAgentSessionBundleUpsertsSameRow(t *testing.T) {
	repo := newUsageBundleRepo(t)

	first := bundleForSession(&AgentSessionUpsert{
		ClientKey: "sk-****wxyz", ClientSessionID: "sess-1",
		Provider: "openai", Model: "gpt-probe", ConnectionID: "conn-1",
		Cost: 0.01, Success: true,
		Tokens: AgentSessionTokens{Input: 100, Output: 50, CacheRead: 10, CacheCreation: 5, Reasoning: 8},
	})
	if err := repo.WriteUsageBundle(first); err != nil {
		t.Fatalf("first bundle: %v", err)
	}
	second := first
	second.Session.Provider, second.Session.Model, second.Session.ConnectionID = "anthropic", "claude-probe", "conn-2"
	second.Session.Cost = 0.02
	second.Session.Tokens = AgentSessionTokens{Input: 200, Output: 70, CacheRead: 0, CacheCreation: 0, Reasoning: 12}
	if err := repo.WriteUsageBundle(second); err != nil {
		t.Fatalf("second bundle: %v", err)
	}

	if got := agentSessionRowCount(t, repo); got != 1 {
		t.Fatalf("agent_sessions rows = %d, want 1 (two requests, one session)", got)
	}
	var (
		requestCount, errorCount int
		input, output            int64
		cacheRead, cacheCreation int64
		reasoning                int64
		cost                     float64
		lastProvider, lastModel  string
	)
	err := repo.db.QueryRow(`SELECT request_count, error_count, tokens_input, tokens_output,
		tokens_cache_read, tokens_cache_creation, tokens_reasoning, cost, last_provider, last_model
		FROM agent_sessions WHERE id = ?`, AgentSessionRowID("sk-****wxyz", "sess-1")).
		Scan(&requestCount, &errorCount, &input, &output, &cacheRead, &cacheCreation, &reasoning, &cost, &lastProvider, &lastModel)
	if err != nil {
		t.Fatalf("read session row: %v", err)
	}
	if requestCount != 2 || errorCount != 0 {
		t.Errorf("request_count=%d error_count=%d, want 2 and 0", requestCount, errorCount)
	}
	if input != 300 || output != 120 || cacheRead != 10 || cacheCreation != 5 || reasoning != 20 {
		t.Errorf("token buckets = (%d,%d,%d,%d,%d), want (300,120,10,5,20)", input, output, cacheRead, cacheCreation, reasoning)
	}
	if cost < 0.029 || cost > 0.031 {
		t.Errorf("cost = %v, want 0.03", cost)
	}
	if lastProvider != "anthropic" || lastModel != "claude-probe" {
		t.Errorf("last_provider/last_model = %s/%s, want the second request's", lastProvider, lastModel)
	}
}

// TestAgentSessionIdleWindowJoinsKeySession covers the no-explicit-id path: a
// request without a client session id joins the key's most recent
// anonymous session within the idle window, starts a new one past it, and
// never joins an explicit-id session.
func TestAgentSessionIdleWindowJoinsKeySession(t *testing.T) {
	repo := newUsageBundleRepo(t)
	noID := func() UsageBundleWrite {
		b := bundleForSession(&AgentSessionUpsert{ClientKey: "sk-****aaaa", Success: true})
		b.Session.ClientSessionID = ""
		return b
	}

	// First anonymous request creates a session; the next one inside the
	// window joins it.
	if err := repo.WriteUsageBundle(noID()); err != nil {
		t.Fatalf("first anonymous bundle: %v", err)
	}
	if err := repo.WriteUsageBundle(noID()); err != nil {
		t.Fatalf("second anonymous bundle: %v", err)
	}
	if got := agentSessionRowCount(t, repo); got != 1 {
		t.Fatalf("rows = %d, want 1 (second request joined the idle-window session)", got)
	}
	var requestCount int
	var clientSessionID any
	if err := repo.db.QueryRow(`SELECT request_count, client_session_id FROM agent_sessions WHERE client_key = 'sk-****aaaa'`).
		Scan(&requestCount, &clientSessionID); err != nil {
		t.Fatalf("read session: %v", err)
	}
	if requestCount != 2 {
		t.Errorf("request_count = %d, want 2", requestCount)
	}
	if clientSessionID != nil {
		t.Errorf("client_session_id = %v, want NULL for an anonymous session", clientSessionID)
	}

	// Past the idle window the next anonymous request starts a fresh session.
	cutoff := time.Now().UTC().Add(-(AgentSessionIdleWindow + time.Minute)).Format(time.RFC3339)
	if _, err := repo.db.Exec(`UPDATE agent_sessions SET last_seen_at = ?`, cutoff); err != nil {
		t.Fatalf("backdate last_seen: %v", err)
	}
	if err := repo.WriteUsageBundle(noID()); err != nil {
		t.Fatalf("post-window bundle: %v", err)
	}
	if got := agentSessionRowCount(t, repo); got != 2 {
		t.Fatalf("rows = %d, want 2 (expired session starts a new one)", got)
	}
}

// TestAgentSessionExplicitIDDoesNotJoinAnonymous pins the scoping: an explicit
// client session id resolves to its own fingerprint row and never merges into
// the key's anonymous session.
func TestAgentSessionExplicitIDDoesNotJoinAnonymous(t *testing.T) {
	repo := newUsageBundleRepo(t)
	anon := bundleForSession(&AgentSessionUpsert{ClientKey: "sk-****bbbb", Success: true})
	anon.Session.ClientSessionID = ""
	if err := repo.WriteUsageBundle(anon); err != nil {
		t.Fatalf("anonymous bundle: %v", err)
	}
	explicit := bundleForSession(&AgentSessionUpsert{
		ClientKey: "sk-****bbbb", ClientSessionID: "sess-explicit", Success: true,
	})
	if err := repo.WriteUsageBundle(explicit); err != nil {
		t.Fatalf("explicit bundle: %v", err)
	}
	if got := agentSessionRowCount(t, repo); got != 2 {
		t.Fatalf("rows = %d, want 2 (explicit id keeps its own row)", got)
	}
	var requestCount int
	if err := repo.db.QueryRow(`SELECT request_count FROM agent_sessions WHERE id = ?`,
		AgentSessionRowID("sk-****bbbb", "sess-explicit")).Scan(&requestCount); err != nil {
		t.Fatalf("read explicit session: %v", err)
	}
	if requestCount != 1 {
		t.Errorf("explicit session request_count = %d, want 1", requestCount)
	}
}

// TestAgentSessionKeysAreIsolated pins the per-key scope: the same client
// session id under two keys is two sessions — one key can never write into
// another key's session.
func TestAgentSessionKeysAreIsolated(t *testing.T) {
	repo := newUsageBundleRepo(t)
	for _, key := range []string{"sk-****cccc", "sk-****dddd"} {
		b := bundleForSession(&AgentSessionUpsert{
			ClientKey: key, ClientSessionID: "shared-sess", Success: true,
		})
		if err := repo.WriteUsageBundle(b); err != nil {
			t.Fatalf("bundle for %s: %v", key, err)
		}
	}
	if got := agentSessionRowCount(t, repo); got != 2 {
		t.Fatalf("rows = %d, want 2 (keys are isolated)", got)
	}
	if got := len(AgentSessionRowID("sk-****cccc", "shared-sess")); got != 35 {
		t.Errorf("row id length = %d, want 35 (as_ + 32 hex)", got)
	}
	if !strings.HasPrefix(AgentSessionRowID("k", "s"), "as_") {
		t.Errorf("row id %q lacks the as_ prefix", AgentSessionRowID("k", "s"))
	}
}

// TestListAgentSessionsPagesAndSorts covers the dashboard read side: filters by
// key, sorts, and pages with a correct total.
func TestListAgentSessionsPagesAndSorts(t *testing.T) {
	repo := newUsageBundleRepo(t)
	for i := 0; i < 3; i++ {
		b := bundleForSession(&AgentSessionUpsert{
			ClientKey: "sk-****page", ClientSessionID: "sess-" + string(rune('a'+i)), Success: true,
			Cost: float64(i) + 1,
		})
		if err := repo.WriteUsageBundle(b); err != nil {
			t.Fatalf("bundle %d: %v", i, err)
		}
	}

	rows, total, err := repo.ListAgentSessions(context.Background(), AgentSessionFilter{
		ClientKey: "sk-****page", Sort: "cost", Order: "desc", Limit: 2, Offset: 0,
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	if len(rows) != 2 {
		t.Fatalf("page len = %d, want 2", len(rows))
	}
	if rows[0].ClientSessionID == nil || *rows[0].ClientSessionID != "sess-c" {
		t.Errorf("top row = %v, want sess-c (cost desc)", rows[0].ClientSessionID)
	}

	// A different key's rows never leak into the filter's page.
	otherRows, otherTotal, err := repo.ListAgentSessions(context.Background(), AgentSessionFilter{
		ClientKey: "sk-****other", Limit: 20,
	})
	if err != nil {
		t.Fatalf("list other: %v", err)
	}
	if otherTotal != 0 || len(otherRows) != 0 {
		t.Errorf("other key list = %d rows (total %d), want 0", len(otherRows), otherTotal)
	}
}
