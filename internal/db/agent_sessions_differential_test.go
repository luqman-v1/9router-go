package db

import (
	"testing"
)

// The dual-engine leg of the agent-session aggregate (issue #2710): the same
// bundle-driven assertions run against SQLite (this file's fixture) and, when
// TEST_PG_DSN names a live PostgreSQL 16, against the PG schema bootstrap.
// The upsert leans on ON CONFLICT ... DO UPDATE and scalar CASE, so the bugs
// this guards against (a SQLite-only scalar like MIN(a,b), a boolean-bound
// increment) only surface on PG.

// assertAgentSessionsRun exercises the aggregate through WriteUsageBundle and
// reads back what the transaction landed. Shared by both engines' legs.
func assertAgentSessionsRun(t *testing.T, repo *Repo) {
	t.Helper()

	first := UsageBundleWrite{
		Provider: "pgprobe-openai", Model: "pgprobe-model", ConnectionID: "pgprobe-conn",
		APIKey: "pgprobe-agent-key", Endpoint: "/v1/chat/completions",
		PromptTokens: 100, CompletionTkns: 50, Cost: 0.01, Status: "success",
		TotalTokens: 150, Meta: `{"provider":"pgprobe-openai"}`, TokensJSON: `{"prompt_tokens":100}`,
		ClientKey: "pgprobe-agent-key",
		Session: &AgentSessionUpsert{
			ClientKey: "pgprobe-agent-key", ClientSessionID: "pgprobe-agent-sess",
			Provider: "pgprobe-openai", Model: "pgprobe-model", ConnectionID: "pgprobe-conn",
			Cost: 0.01, Success: true,
			Tokens: AgentSessionTokens{Input: 100, Output: 50, CacheRead: 10, Reasoning: 8},
		},
	}
	if err := repo.WriteUsageBundle(first); err != nil {
		t.Fatalf("first bundle: %v", err)
	}
	second := first
	second.Session.Provider, second.Session.Model = "pgprobe-anthropic", "pgprobe-claude"
	second.Session.Tokens = AgentSessionTokens{Input: 200, Output: 70, Reasoning: 12}
	second.Session.Cost = 0.02
	if err := repo.WriteUsageBundle(second); err != nil {
		t.Fatalf("second bundle: %v", err)
	}

	var (
		requestCount int
		input, out   int64
		cost         float64
		lastModel    *string
	)
	if err := repo.db.QueryRow(
		`SELECT request_count, tokens_input, tokens_output, cost, last_model
		 FROM agent_sessions WHERE id = ?`,
		AgentSessionRowID("pgprobe-agent-key", "pgprobe-agent-sess"),
	).Scan(&requestCount, &input, &out, &cost, &lastModel); err != nil {
		t.Fatalf("read session row: %v", err)
	}
	if requestCount != 2 || input != 300 || out != 120 {
		t.Errorf("counters = (%d, %d, %d), want (2, 300, 120)", requestCount, input, out)
	}
	if cost < 0.029 || cost > 0.031 {
		t.Errorf("cost = %v, want 0.03", cost)
	}
	if lastModel == nil || *lastModel != "pgprobe-claude" {
		t.Errorf("last_model = %v, want pgprobe-claude", lastModel)
	}

	// The anonymous (idle-window) path writes too: a no-id request joins the
	// key's most recent anonymous session within the window.
	anon := first
	anon.Session = &AgentSessionUpsert{ClientKey: "pgprobe-agent-key", Success: true}
	if err := repo.WriteUsageBundle(anon); err != nil {
		t.Fatalf("anonymous bundle: %v", err)
	}
	var clientSessionID any
	if err := repo.db.QueryRow(
		`SELECT client_session_id FROM agent_sessions WHERE client_key = 'pgprobe-agent-key' AND client_session_id IS NULL`,
	).Scan(&clientSessionID); err != nil {
		t.Fatalf("read anonymous session: %v", err)
	}
	if clientSessionID != nil {
		t.Errorf("anonymous client_session_id = %v, want NULL", clientSessionID)
	}
}

// TestAgentSessionsRunOnBothEngines is the SQLite leg; the PG leg skips
// without TEST_PG_DSN (pg-smoke sets it and runs this name explicitly).
func TestAgentSessionsRunOnBothEngines(t *testing.T) {
	repo := newUsageBundleRepo(t)
	assertAgentSessionsRun(t, repo)
}

// TestAgentSessionsRunOnPostgres is the PG-only leg. The differential tests
// share one live PG server, so this leg removes every row it wrote: the
// bundles land usageHistory rows too, and the later counting subtests
// (TestPortableScalarSQLDifferential's usage-group and prompt-cache legs) read
// unfiltered totals that a leftover row would inflate.
func TestAgentSessionsRunOnPostgres(t *testing.T) {
	repo := pgProbeRepo(t)
	t.Cleanup(func() {
		pgProbeCleanup(t, repo,
			`DELETE FROM agent_sessions WHERE client_key = 'pgprobe-agent-key'`,
			`DELETE FROM usageHistory WHERE clientKey = 'pgprobe-agent-key'`,
		)
	})
	assertAgentSessionsRun(t, repo)
}
