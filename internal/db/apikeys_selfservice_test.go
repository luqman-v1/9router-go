package db

import (
	"context"
	"testing"

	"9router/proxy/internal/handlerutil"
)

// selfServiceKey is one fixture key plus the masked spelling its ledger rows
// carry, which is what the attribution predicate matches on.
type selfServiceKey struct {
	id     string
	raw    string
	masked string
}

func newSelfServiceKey(t *testing.T, r *Repo, id, raw string) selfServiceKey {
	t.Helper()
	if err := r.CreateApiKey(id, raw, id, "m"); err != nil {
		t.Fatalf("CreateApiKey(%s): %v", id, err)
	}
	return selfServiceKey{id: id, raw: raw, masked: handlerutil.MaskAPIKey(raw)}
}

// seedSelfServiceRow writes one ledger row with an explicit timestamp and
// attribution, because InsertUsageHistory always stamps "now".
func seedSelfServiceRow(t *testing.T, r *Repo, k selfServiceKey, ts, provider, model, endpoint string, prompt, completion int, cost float64) {
	t.Helper()
	if _, err := r.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
		 VALUES (?, ?, ?, 'c1', ?, ?, ?, ?, ?, ?, 'success', '{}', '{}')`,
		ts, provider, model, k.masked, k.masked, endpoint, prompt, completion, cost,
	); err != nil {
		t.Fatalf("seed usageHistory %s: %v", ts, err)
	}
}

func TestGetApiKeyUsageWindow(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	key := newSelfServiceKey(t, r, "kw", "sk-self-window-0000000001")
	other := newSelfServiceKey(t, r, "ko", "sk-self-other-00000000002")

	seedSelfServiceRow(t, r, key, "2026-11-01T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 100, 50, 0.5)
	seedSelfServiceRow(t, r, key, "2026-11-20T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 200, 25, 1.25)
	// A row for another key must not be counted (key isolation).
	seedSelfServiceRow(t, r, other, "2026-11-21T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 999, 999, 99.0)

	ctx := context.Background()

	t.Run("lifetime window sums every row", func(t *testing.T) {
		got, err := r.GetApiKeyUsageWindow(ctx, key.id, key.raw, "")
		if err != nil {
			t.Fatalf("GetApiKeyUsageWindow: %v", err)
		}
		want := UsageWindowTotals{Requests: 2, PromptTokens: 300, CompletionTokens: 75, TotalTokens: 375, CostUSD: 1.75}
		if got != want {
			t.Errorf("lifetime = %+v, want %+v", got, want)
		}
	})

	t.Run("timestamp floor excludes older rows", func(t *testing.T) {
		got, err := r.GetApiKeyUsageWindow(ctx, key.id, key.raw, "2026-11-15T00:00:00Z")
		if err != nil {
			t.Fatalf("GetApiKeyUsageWindow windowed: %v", err)
		}
		want := UsageWindowTotals{Requests: 1, PromptTokens: 200, CompletionTokens: 25, TotalTokens: 225, CostUSD: 1.25}
		if got != want {
			t.Errorf("windowed = %+v, want %+v", got, want)
		}
	})

	t.Run("empty key short circuits to zero", func(t *testing.T) {
		got, err := r.GetApiKeyUsageWindow(ctx, "kx", "", "")
		if err != nil || got != (UsageWindowTotals{}) {
			t.Errorf(`GetApiKeyUsageWindow("") = (%+v, %v), want zero`, got, err)
		}
	})

	t.Run("fresh key is zero spend not an error", func(t *testing.T) {
		fresh := newSelfServiceKey(t, r, "kf", "sk-self-fresh-0000000003")
		got, err := r.GetApiKeyUsageWindow(ctx, fresh.id, fresh.raw, "")
		if err != nil {
			t.Fatalf("GetApiKeyUsageWindow fresh: %v", err)
		}
		if got != (UsageWindowTotals{}) {
			t.Errorf("fresh = %+v, want zero", got)
		}
	})
}

func TestGetApiKeyUsageWindows(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	key := newSelfServiceKey(t, r, "k4win", "sk-self-4win-00000000001")
	other := newSelfServiceKey(t, r, "ko4win", "sk-self-4win-00000000002")

	seedSelfServiceRow(t, r, key, "2026-11-01T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 100, 50, 0.5)
	seedSelfServiceRow(t, r, key, "2026-11-20T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 200, 25, 1.25)
	seedSelfServiceRow(t, r, other, "2026-11-21T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 999, 999, 99.0)

	today, week, month, lifetime, err := r.GetApiKeyUsageWindows(
		context.Background(), key.id, key.raw,
		"2026-11-20T00:00:00Z", "2026-11-15T00:00:00Z", "2026-11-01T00:00:00Z",
	)
	if err != nil {
		t.Fatalf("GetApiKeyUsageWindows: %v", err)
	}
	if today.Requests != 1 || today.TotalTokens != 225 || today.CostUSD != 1.25 {
		t.Errorf("today = %+v, want 1 req / 225 tok / 1.25", today)
	}
	if week.Requests != 1 || week.TotalTokens != 225 {
		t.Errorf("week = %+v, want 1 req / 225 tok", week)
	}
	if month.Requests != 2 || month.TotalTokens != 375 {
		t.Errorf("month = %+v, want 2 req / 375 tok", month)
	}
	if lifetime.Requests != 2 || lifetime.TotalTokens != 375 {
		t.Errorf("lifetime = %+v, want 2 req / 375 tok", lifetime)
	}
}

func TestGetApiKeySessions(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	key := newSelfServiceKey(t, r, "ks", "sk-self-sessions-000001")
	other := newSelfServiceKey(t, r, "kx", "sk-self-sessions-000002")

	// Three groups for the key, two rows in the first so grouping is visible.
	seedSelfServiceRow(t, r, key, "2026-11-01T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 10, 5, 0.10)
	seedSelfServiceRow(t, r, key, "2026-11-02T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 20, 10, 0.20)
	seedSelfServiceRow(t, r, key, "2026-11-03T10:00:00Z", "anthropic", "claude-sonnet-4", "/v1/messages", 30, 15, 0.30)
	seedSelfServiceRow(t, r, key, "2026-11-04T10:00:00Z", "gemini", "gemini-2.5-pro", "/v1beta/models", 40, 20, 0.40)
	// Another key's row must never appear in this key's sessions.
	seedSelfServiceRow(t, r, other, "2026-11-05T10:00:00Z", "openai", "gpt-4o", "/v1/chat/completions", 999, 999, 9.99)

	ctx := context.Background()

	t.Run("groups by provider model endpoint with total", func(t *testing.T) {
		rows, total, err := r.GetApiKeySessions(ctx, key.id, key.raw, SelfServiceSessionQuery{Sort: "lastSeen", Order: "desc", Limit: 50})
		if err != nil {
			t.Fatalf("GetApiKeySessions: %v", err)
		}
		if total != 3 || len(rows) != 3 {
			t.Fatalf("total = %d, rows = %d, want 3 and 3", total, len(rows))
		}
		// desc by lastSeen: gemini (11-04) first, openai (11-02) last.
		if rows[0].Provider != "gemini" || rows[2].Provider != "openai" {
			t.Errorf("order = %s..%s, want gemini..openai", rows[0].Provider, rows[2].Provider)
		}
		var openaiRow *SelfServiceSessionRow
		for i := range rows {
			if rows[i].Provider == "openai" {
				openaiRow = &rows[i]
			}
		}
		if openaiRow == nil {
			t.Fatal("openai group missing")
		}
		if openaiRow.Requests != 2 || openaiRow.TotalTokens != 45 {
			t.Errorf("openai group = %+v, want 2 requests / 45 tokens", *openaiRow)
		}
		// Float sum: 0.10 + 0.20 is 0.30000000000000004, so compare with a tolerance.
		if diff := openaiRow.CostUSD - 0.30; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("openai cost = %v, want 0.30", openaiRow.CostUSD)
		}
		if openaiRow.FirstSeen != "2026-11-01T10:00:00Z" || openaiRow.LastSeen != "2026-11-02T10:00:00Z" {
			t.Errorf("openai window = %s..%s", openaiRow.FirstSeen, openaiRow.LastSeen)
		}
	})

	t.Run("sort by requests desc", func(t *testing.T) {
		rows, _, err := r.GetApiKeySessions(ctx, key.id, key.raw, SelfServiceSessionQuery{Sort: "requests", Order: "desc"})
		if err != nil {
			t.Fatalf("GetApiKeySessions requests: %v", err)
		}
		if rows[0].Provider != "openai" {
			t.Errorf("first row = %s, want openai (2 requests)", rows[0].Provider)
		}
	})

	t.Run("pagination limits and offsets", func(t *testing.T) {
		page, total, err := r.GetApiKeySessions(ctx, key.id, key.raw, SelfServiceSessionQuery{Sort: "lastSeen", Order: "desc", Limit: 1, Offset: 1})
		if err != nil {
			t.Fatalf("GetApiKeySessions page: %v", err)
		}
		if total != 3 {
			t.Errorf("total = %d, want 3 (total is pre-pagination)", total)
		}
		if len(page) != 1 || page[0].Provider != "anthropic" {
			t.Errorf("page = %+v, want the anthropic group", page)
		}
	})

	t.Run("from and to bound the window", func(t *testing.T) {
		rows, total, err := r.GetApiKeySessions(ctx, key.id, key.raw, SelfServiceSessionQuery{
			From: "2026-11-02T00:00:00Z", To: "2026-11-03T23:59:59Z", Sort: "lastSeen", Order: "asc",
		})
		if err != nil {
			t.Fatalf("GetApiKeySessions windowed: %v", err)
		}
		if total != 2 || len(rows) != 2 {
			t.Fatalf("total = %d, rows = %d, want 2 and 2", total, len(rows))
		}
		if rows[0].Provider != "openai" || rows[1].Provider != "anthropic" {
			t.Errorf("windowed order = %s..%s", rows[0].Provider, rows[1].Provider)
		}
	})

	t.Run("empty key is empty not an error", func(t *testing.T) {
		rows, total, err := r.GetApiKeySessions(ctx, "kz", "", SelfServiceSessionQuery{})
		if err != nil || total != 0 || len(rows) != 0 {
			t.Errorf(`GetApiKeySessions("") = (%v, %d, %v), want empty`, rows, total, err)
		}
	})
}
