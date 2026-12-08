//go:build integration

package db

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"9router/proxy/internal/analyticsrange"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// openDifferentialRepo opens one engine through the production OpenDatabase
// path — the PostgreSQL branch wraps the pgx connector with the rebind layer
// every gateway query passes through — and boots the shared core schema on it.
func openDifferentialRepo(t *testing.T, dsn string) *Repo {
	t.Helper()
	db, err := OpenDatabase(dsn)
	if err != nil {
		t.Fatalf("open %s: %v", dsn, err)
	}
	if err := EnsureCoreSchema(db); err != nil {
		t.Fatalf("schema %s: %v", dsn, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewRepo(db)
}

func openDifferentialSQLite(t *testing.T) *Repo {
	t.Helper()
	return openDifferentialRepo(t, filepath.Join(t.TempDir(), "diff.sqlite"))
}

func openDifferentialPG(t *testing.T) *Repo {
	t.Helper()
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set; needs a live PostgreSQL")
	}
	return openDifferentialRepo(t, dsn)
}

// cleanDifferential removes this test's fixture rows from both engines so the
// shared PostgreSQL container stays reusable for the next run (and for other
// agents). It deletes only the ids and timestamps the fixtures above write.
func cleanDifferential(t *testing.T, repos ...*Repo) {
	t.Helper()
	for _, r := range repos {
		for _, q := range []string{
			`DELETE FROM providerConnections WHERE id IN ('conn-1', 'conn-2', 'conn-3', 'conn-4')`,
			`DELETE FROM usageHistory WHERE apiKey IN ('k1', 'k2', 'k3', 'k4', 'k5', 'k6')`,
			`DELETE FROM requestDetails WHERE id IN ('rd-1', 'rd-2', 'rd-3')`,
			`DELETE FROM kv WHERE scope = 'jailbreak' AND key = 'doc:Preset-Mixed'`,
			`DELETE FROM audit_log WHERE id = 'audit-1'`,
			`DELETE FROM compressionAnalytics WHERE requestId IN ('rd-1', 'rd-2', 'rd-3')
			   OR (requestId = '' AND timestamp IN ('2026-01-02T03:11:05Z', '2026-01-02T03:12:05Z', '2026-01-02T03:13:05Z'))`,
			`DELETE FROM _meta WHERE key = 'migration_compression_backfill_done'`,
		} {
			if _, err := r.db.Exec(q); err != nil {
				t.Fatalf("clean %s: %v", q, err)
			}
		}
	}
}

// seedDifferential writes the same fixture rows to both engines. The `?`
// placeholders are the SQLite convention the query layer is written against;
// the PG handle rebinds them centrally, so one seed list serves both.
func seedDifferential(t *testing.T, repos ...*Repo) {
	t.Helper()
	for _, r := range repos {
		active := differentialActive(r)
		for _, stmt := range []struct {
			q    string
			args []any
		}{
			{`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
			  VALUES (?, ?, 'api_key', ?, '', 1, ?, '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
				[]any{"conn-1", "openai", "OpenAI Main", active(1)}},
			{`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
			  VALUES (?, ?, 'api_key', ?, '', 2, ?, '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
				[]any{"conn-2", "openai", "openai backup", active(0)}},
			{`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
			  VALUES (?, ?, 'api_key', ?, '', 1, ?, '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
				[]any{"conn-3", "anthropic", "Anthropic Prod", active(1)}},
			{`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
			  VALUES (?, ?, 'api_key', ?, '', 1, ?, '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
				[]any{"conn-4", "gemini", "Gemini Only", active(0)}},
			// usageHistory: the cache-hit fixture the issues were reproduced
			// with (hit=40, total=100 on SQLite), plus the shapes whose
			// cached-tokens value is a boolean or a non-numeric string.
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:04:05Z', 'openai', 'gpt-4', 'conn-1', 'k1', 'client-1', '/v1/chat', 100, 50, 0.01, 'ok',
			          '{"cached_tokens":40,"cache_creation_input_tokens":0}')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:05:05Z', 'openai', 'gpt-4', 'conn-1', 'k1', 'client-1', '/v1/chat', 0, 10, 0.01, 'ok',
			          '{"cached_tokens":true,"prompt_tokens":50}')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:06:05Z', 'openai', 'gpt-4', 'conn-1', 'k1', 'client-2', '/v1/chat', 0, 10, 0.01, 'ok',
			          '{"cached_tokens":"38abc","prompt_tokens":60}')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:07:05Z', 'openai', 'gpt-4', 'conn-1', 'k2', 'client-2', '/v1/chat', 70, 20, 0.01, 'ok',
			          '{"prompt_tokens_details":{"cached_tokens":12},"prompt_tokens":70}')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:08:05Z', 'openai', 'gpt-4', 'conn-1', 'k2', 'client-2', '/v1/chat', 30, 20, 0.01, 'ok', 'not json at all')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:09:05Z', 'openai', 'gpt-4', 'conn-1', 'k3', 'client-3', '/v1/chat', 30, 20, 0.01, 'ok',
			          '{"cached_tokens":30,"prompt_tokens":30}')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:10:05Z', 'anthropic', 'claude', 'conn-3', 'k4', 'client-1', '/v1/chat', 80, 20, 0.01, 'ok',
			          '{"cache_read_input_tokens":20,"prompt_tokens":80}')`, nil},
			// Compression backfill fixtures: a clean compressed row plus rows
			// whose saved-token counters are a boolean and a non-numeric string.
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:11:05Z', 'openai', 'gpt-4', 'conn-1', 'k5', 'client-4', '/v1/chat', 100, 40, 0.01, 'ok',
			          '{"saved_tokens":40,"saved_percent":12.5,"original_input_tokens":100,"compressed_input_tokens":60}')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:12:05Z', 'openai', 'gpt-4', 'conn-1', 'k5', 'client-4', '/v1/chat', 50, 10, 0.01, 'ok',
			          '{"saved_tokens":true,"saved_percent":"junk","original_input_tokens":50,"compressed_input_tokens":10}')`, nil},
			{`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
			  VALUES ('2026-01-02T03:13:05Z', 'openai', 'gpt-4', 'conn-1', 'k6', 'client-5', '/v1/chat', 80, 30, 0.01, 'ok',
			          '{"saved_tokens":"38abc","saved_percent":"7xyz","original_input_tokens":"80abc","compressed_input_tokens":40}')`, nil},
			// requestDetails: a clean row plus rows carrying a boolean latency
			// and a non-numeric cached_tokens string.
			{`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data)
			  VALUES ('rd-1', '2026-01-02T03:04:05Z', 'openai', 'gpt-4', 'conn-1', 'success',
			          '{"latency":{"ttft":120,"total":800},"tokens":{"completion_tokens":40,"output_tokens":40,"cached_tokens":40},"cost":0.5,"combo":"c1","protocol":"openai","account":"acct-1"}')`, nil},
			{`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data)
			  VALUES ('rd-2', '2026-01-02T03:05:05Z', 'openai', 'gpt-4', 'conn-1', 'success',
			          '{"latency":{"total":true},"tokens":{"completion_tokens":"38abc"},"cost":"bad"}')`, nil},
			{`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data)
			  VALUES ('rd-3', '2026-01-02T03:06:05Z', 'openai', 'gpt-4', 'conn-1', 'success',
			          '{"tokens":{"saved_tokens":true,"original_input_tokens":90,"compressed_input_tokens":30,"cached_tokens":"38abc"},"latency":{"ttft":"x","total":"1y"}}')`, nil},
			// kv: a LIKE pattern that differs only in case.
			{`INSERT INTO kv (scope, key, value) VALUES ('jailbreak', 'doc:Preset-Mixed', '{"id":"Preset-Mixed"}')`, nil},
		} {
			if _, err := r.db.Exec(stmt.q, stmt.args...); err != nil {
				t.Fatalf("seed %s: %v", stmt.q, err)
			}
		}
	}
}

// TestPortableScalarSQLDifferential runs the production reads the four issues
// name on both engines and compares the answers. Every site below returns
// SQLite-only SQL on origin/main, so each subtest is also the before/after
// proof for its fix: on the unfixed tree the PostgreSQL side fails with the
// engine's own error (42704 collation, 42883 function, 22P02 cast), and with
// the fix both engines answer identically.
func TestPortableScalarSQLDifferential(t *testing.T) {
	sq := openDifferentialSQLite(t)
	pg := openDifferentialPG(t)
	cleanDifferential(t, sq, pg)
	t.Cleanup(func() { cleanDifferential(t, sq, pg) })
	seedDifferential(t, sq, pg)

	t.Run("connection_by_name_case_insensitive", func(t *testing.T) {
		for _, prefix := range []string{"openai main", "OpenAI Main", "OPENAI-BACKUP", "conn-3", "anthropic prod"} {
			sqProvider, sqID, sqOK := sq.ResolveConnectionRoutingByPrefix(prefix)
			pgProvider, pgID, pgOK := pg.ResolveConnectionRoutingByPrefix(prefix)
			if sqProvider != pgProvider || sqID != pgID || sqOK != pgOK {
				t.Errorf("ResolveConnectionRoutingByPrefix(%q): sqlite=(%q,%q,%v) pg=(%q,%q,%v)",
					prefix, sqProvider, sqID, sqOK, pgProvider, pgID, pgOK)
			}
		}
		// An inactive connection must not route, on either engine.
		if _, id, ok := pg.ResolveConnectionRoutingByPrefix("openai backup"); ok {
			t.Errorf("inactive connection routed by name on pg: id=%q", id)
		}
	})

	t.Run("provider_active_status_gate", func(t *testing.T) {
		sqStatus, err := sq.ProviderActiveStatus(context.Background())
		if err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		pgStatus, err := pg.ProviderActiveStatus(context.Background())
		if err != nil {
			t.Fatalf("pg: %v", err)
		}
		for provider, want := range map[string]bool{"openai": true, "anthropic": true, "gemini": false} {
			if sqStatus[provider] != want {
				t.Errorf("sqlite status[%s] = %v, want %v", provider, sqStatus[provider], want)
			}
			if pgStatus[provider] != want {
				t.Errorf("pg status[%s] = %v, want %v (the inactive-provider gate never runs when the query errors)", provider, pgStatus[provider], want)
			}
		}
	})

	t.Run("usage_cache_hit_totals", func(t *testing.T) {
		sqHit, sqTotal, err := sq.GetUsageCacheHitTotalsSince("2000-01-01T00:00:00Z")
		if err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		pgHit, pgTotal, err := pg.GetUsageCacheHitTotalsSince("2000-01-01T00:00:00Z")
		if err != nil {
			t.Fatalf("pg: %v", err)
		}
		if pgHit != sqHit || pgTotal != sqTotal {
			t.Errorf("cache hit totals: sqlite=(%d,%d) pg=(%d,%d)", sqHit, sqTotal, pgHit, pgTotal)
		}
	})

	t.Run("usage_group_by_client_key_cached_tokens", func(t *testing.T) {
		sqRows, err := sq.GetUsageGroupByClientKeySince("2000-01-01T00:00:00Z")
		if err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		pgRows, err := pg.GetUsageGroupByClientKeySince("2000-01-01T00:00:00Z")
		if err != nil {
			t.Fatalf("pg: %v", err)
		}
		if len(sqRows) != len(pgRows) {
			t.Fatalf("group rows: sqlite=%d pg=%d", len(sqRows), len(pgRows))
		}
		for i := range sqRows {
			if sqRows[i] != pgRows[i] {
				t.Errorf("group row %d: sqlite=%+v pg=%+v", i, sqRows[i], pgRows[i])
			}
		}
	})

	t.Run("request_details_paged_and_perf", func(t *testing.T) {
		sqPage, sqTotal, err := sq.GetRequestDetailsPaged(context.Background(), 50, 0, "")
		if err != nil {
			t.Fatalf("sqlite paged: %v", err)
		}
		pgPage, pgTotal, err := pg.GetRequestDetailsPaged(context.Background(), 50, 0, "")
		if err != nil {
			t.Fatalf("pg paged: %v", err)
		}
		if sqTotal != pgTotal {
			t.Errorf("request detail count: sqlite=%d pg=%d", sqTotal, pgTotal)
		}
		if len(sqPage) != len(pgPage) {
			t.Fatalf("request detail rows: sqlite=%d pg=%d", len(sqPage), len(pgPage))
		}
		for i := range sqPage {
			a, b := sqPage[i], pgPage[i]
			if a.ID != b.ID || a.LatencyTTFT != b.LatencyTTFT || a.LatencyTotal != b.LatencyTotal ||
				a.Cost != b.Cost || a.Combo != b.Combo || a.Protocol != b.Protocol || a.Account != b.Account ||
				a.LoopWarning != b.LoopWarning || !sameJSONText(a.TokensJSON, b.TokensJSON) {
				t.Errorf("request detail row %s: sqlite=%+v pg=%+v", a.ID, a, b)
			}
		}
		sqPerf, err := sq.GetRequestDetailPerf()
		if err != nil {
			t.Fatalf("sqlite perf: %v", err)
		}
		pgPerf, err := pg.GetRequestDetailPerf()
		if err != nil {
			t.Fatalf("pg perf: %v", err)
		}
		if fmt.Sprint(sqPerf) != fmt.Sprint(pgPerf) {
			t.Errorf("request detail perf: sqlite=%v pg=%v", sqPerf, pgPerf)
		}
		sqTPS, err := sq.GetModelTPSSince(context.Background(), "")
		if err != nil {
			t.Fatalf("sqlite tps: %v", err)
		}
		pgTPS, err := pg.GetModelTPSSince(context.Background(), "")
		if err != nil {
			t.Fatalf("pg tps: %v", err)
		}
		if fmt.Sprint(sqTPS) != fmt.Sprint(pgTPS) {
			t.Errorf("model tps: sqlite=%v pg=%v", sqTPS, pgTPS)
		}
	})

	t.Run("prompt_cache_metrics", func(t *testing.T) {
		sqMetrics, err := sq.GetPromptCacheMetrics(context.Background(), analyticsrange.Window{})
		if err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		pgMetrics, err := pg.GetPromptCacheMetrics(context.Background(), analyticsrange.Window{})
		if err != nil {
			t.Fatalf("pg: %v", err)
		}
		if sqMetrics.TotalRequests != pgMetrics.TotalRequests ||
			sqMetrics.TotalInputTokens != pgMetrics.TotalInputTokens ||
			sqMetrics.TotalCachedTokens != pgMetrics.TotalCachedTokens ||
			sqMetrics.TotalCacheCreationTokens != pgMetrics.TotalCacheCreationTokens {
			t.Errorf("prompt cache metrics: sqlite=(req %d in %d cached %d creation %d) pg=(req %d in %d cached %d creation %d)",
				sqMetrics.TotalRequests, sqMetrics.TotalInputTokens, sqMetrics.TotalCachedTokens, sqMetrics.TotalCacheCreationTokens,
				pgMetrics.TotalRequests, pgMetrics.TotalInputTokens, pgMetrics.TotalCachedTokens, pgMetrics.TotalCacheCreationTokens)
		}
	})

	t.Run("compression_analytics_summary", func(t *testing.T) {
		// Runs before the backfill below on purpose: with compressionAnalytics
		// empty the summary read takes the usageHistory backfill path, which
		// is the one the issue's CAST failure lives on.
		sqSummary, err := sq.GetCompressionAnalyticsSummary(context.Background(), analyticsrange.Window{})
		if err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		pgSummary, err := pg.GetCompressionAnalyticsSummary(context.Background(), analyticsrange.Window{})
		if err != nil {
			t.Fatalf("pg: %v", err)
		}
		if sqSummary.TotalRequests != pgSummary.TotalRequests ||
			sqSummary.TotalTokensSaved != pgSummary.TotalTokensSaved ||
			sqSummary.AvgSavingsPct != pgSummary.AvgSavingsPct ||
			len(sqSummary.TopSavers) != len(pgSummary.TopSavers) ||
			len(sqSummary.Trend) != len(pgSummary.Trend) ||
			len(sqSummary.ByProvider) != len(pgSummary.ByProvider) {
			t.Errorf("compression summary: sqlite=(req %d saved %d pct %v top %d trend %d providers %d) pg=(req %d saved %d pct %v top %d trend %d providers %d)",
				sqSummary.TotalRequests, sqSummary.TotalTokensSaved, sqSummary.AvgSavingsPct, len(sqSummary.TopSavers), len(sqSummary.Trend), len(sqSummary.ByProvider),
				pgSummary.TotalRequests, pgSummary.TotalTokensSaved, pgSummary.AvgSavingsPct, len(pgSummary.TopSavers), len(pgSummary.Trend), len(pgSummary.ByProvider))
		}
		for i := range sqSummary.TopSavers {
			// The row id legitimately differs between engines: each database
			// carries its own earlier rows, so the identity values do not line
			// up. Everything the aggregation computes does.
			a, b := sqSummary.TopSavers[i], pgSummary.TopSavers[i]
			a.RequestID, b.RequestID = "", ""
			if a != b {
				t.Errorf("top saver %d: sqlite=%+v pg=%+v", i, a, b)
			}
		}
	})

	t.Run("compression_backfill", func(t *testing.T) {
		// The backfill reads both usageHistory and requestDetails through the
		// same CAST(json_extract(...)) shape, then writes compressionAnalytics.
		if err := BackfillCompressionAnalytics(context.Background(), sq.db); err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		if err := BackfillCompressionAnalytics(context.Background(), pg.db); err != nil {
			t.Fatalf("pg: %v", err)
		}
		var sqCount, pgCount int
		if err := sq.db.QueryRow(`SELECT COUNT(*) FROM compressionAnalytics`).Scan(&sqCount); err != nil {
			t.Fatalf("sqlite count: %v", err)
		}
		if err := pg.db.QueryRow(`SELECT COUNT(*) FROM compressionAnalytics`).Scan(&pgCount); err != nil {
			t.Fatalf("pg count: %v", err)
		}
		if sqCount != pgCount {
			t.Errorf("compressionAnalytics rows: sqlite=%d pg=%d", sqCount, pgCount)
		}
	})

	t.Run("audit_query_substring_is_case_insensitive", func(t *testing.T) {
		seedAuditFixture(t, sq, pg)
		sqRows, err := sq.Audit().List(context.Background(), AuditFilter{Query: "DEEPSEEK"})
		if err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		pgRows, err := pg.Audit().List(context.Background(), AuditFilter{Query: "DEEPSEEK"})
		if err != nil {
			t.Fatalf("pg: %v", err)
		}
		if len(sqRows) == 0 {
			t.Fatalf("sqlite fixture matched nothing; the audit fixture is wrong")
		}
		if len(sqRows) != len(pgRows) {
			t.Errorf("audit substring search for DEEPSEEK: sqlite matched %d rows, pg matched %d", len(sqRows), len(pgRows))
		}
	})

	t.Run("kv_key_like_is_case_insensitive", func(t *testing.T) {
		// Expression level, matching the shim differential's shape: the exact
		// predicate the jailbreak preset readers issue.
		const q = `SELECT COUNT(*) FROM kv WHERE scope = ? AND key LIKE ?`
		var sqCount, pgCount int
		if err := sq.db.QueryRow(q, "jailbreak", "doc:%").Scan(&sqCount); err != nil {
			t.Fatalf("sqlite: %v", err)
		}
		if err := pg.db.QueryRow(q, "jailbreak", "doc:%").Scan(&pgCount); err != nil {
			t.Fatalf("pg: %v", err)
		}
		if sqCount != pgCount {
			t.Errorf("kv key LIKE 'doc:%%': sqlite=%d pg=%d (PG LIKE is case-sensitive, SQLite's is not)", sqCount, pgCount)
		}
	})
}

// sameJSONText compares two JSON fragments by value: the PG jsonb shim
// renders a fragment with spaces and its own key order, while SQLite returns
// the stored text verbatim, so byte equality is not the contract here.
func sameJSONText(a, b string) bool {
	var av, bv any
	if err := json.Unmarshal([]byte(a), &av); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(b), &bv); err != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

// differentialActive returns a binder for the isActive flag in the shape each
// engine stores it: 0/1 INTEGER on SQLite, BOOLEAN on PostgreSQL.
func differentialActive(r *Repo) func(int) any {
	if engineOf(r.db) == EnginePostgres {
		return func(v int) any { return v == 1 }
	}
	return func(v int) any { return v }
}

func seedAuditFixture(t *testing.T, repos ...*Repo) {
	t.Helper()
	const insert = `INSERT INTO audit_log (id, tenant_id, actor, actor_type, action, target, resource_type,
		outcome, severity, client_ip, user_agent, http_method, http_route, status_code, created_at)
		VALUES (?, 'default', 'session:abc', 'dashboard', 'keys.create', 'deepseek/key_1', 'keys',
		        'success', 'info', '127.0.0.1', 'agent', 'POST', '/api/keys', 201, 1767325445000000)`
	for _, r := range repos {
		if _, err := r.db.Exec(insert, "audit-1"); err != nil {
			t.Fatalf("seed audit_log: %v", err)
		}
	}
}
