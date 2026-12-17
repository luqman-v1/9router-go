package db

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// The per-provider budget read (issue #2689): SpendForProviderSince is the
// sibling of SpendForKeySince that reads the same ledger grouped by the
// providerNodes id instead of the client key.

func seedProviderSpend(t *testing.T, repo *Repo, provider string, age time.Duration, cost float64, prompt, completion int) {
	t.Helper()
	ts := time.Now().UTC().Add(-age).Format(time.RFC3339)
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
		 VALUES (?, ?, 'glm-5.3', 'conn-1', 'sk-a', '/v1/chat/completions', ?, ?, ?, 'success', '{}')`,
		ts, provider, prompt, completion, cost,
	); err != nil {
		t.Fatalf("seed usage row: %v", err)
	}
}

func TestSpendForProviderSinceSumsCostAndTokens(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	seedProviderSpend(t, r, "node-nara", time.Hour, 0.0000005, 100, 50) // rounds to 1 micro
	seedProviderSpend(t, r, "node-nara", 2*time.Hour, 0.25, 10, 5)      // 250000 micros, 15 tokens
	seedProviderSpend(t, r, "node-other", time.Hour, 99.0, 1000, 1000)  // another node's spend

	spend, err := r.SpendForProviderSince(context.Background(), "node-nara", "")
	if err != nil {
		t.Fatalf("SpendForProviderSince: %v", err)
	}
	if spend.Micros != 250001 {
		t.Errorf("micros = %d, want 250001 (rounded, node-scoped)", spend.Micros)
	}
	if spend.Tokens != 165 {
		t.Errorf("tokens = %d, want 165", spend.Tokens)
	}
}

func TestSpendForProviderSinceWindowFloorExcludesOlderRows(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	seedProviderSpend(t, r, "node-nara", 25*time.Hour, 1.0, 10, 0) // yesterday
	seedProviderSpend(t, r, "node-nara", time.Hour, 1.0, 20, 0)    // today

	floor := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	spend, err := r.SpendForProviderSince(context.Background(), "node-nara", floor)
	if err != nil {
		t.Fatalf("SpendForProviderSince: %v", err)
	}
	if spend.Micros != 1000000 {
		t.Errorf("micros = %d, want only the row inside the window (1000000)", spend.Micros)
	}
	if spend.Tokens != 20 {
		t.Errorf("tokens = %d, want 20", spend.Tokens)
	}
}

func TestSpendForProviderSinceNoHistoryIsZeroSpend(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	spend, err := r.SpendForProviderSince(context.Background(), "node-fresh", "")
	if err != nil {
		t.Fatalf("SpendForProviderSince: %v", err)
	}
	if spend.Micros != 0 || spend.Tokens != 0 {
		t.Fatalf("fresh node spend = %+v, want zero", spend)
	}
}

func TestSetProviderLimitsCostBudgetRoundTrip(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	if _, err := r.CreateProviderNode("node-nara", "openai-compatible", "Nara", `{"prefix":"nara"}`); err != nil {
		t.Fatalf("CreateProviderNode: %v", err)
	}

	want := ProviderLimits{
		RPM:             10,
		CostLimitMicros: 5_000_000,
		CostPeriod:      "daily",
		CostAlertPct:    80,
		CostHardCutoff:  true,
	}
	if err := r.SetProviderLimits(ctx, "node-nara", want); err != nil {
		t.Fatalf("SetProviderLimits: %v", err)
	}
	got, err := r.GetProviderLimits(ctx, "node-nara")
	if err != nil {
		t.Fatalf("GetProviderLimits: %v", err)
	}
	if got.CostLimitMicros != want.CostLimitMicros || got.CostPeriod != want.CostPeriod ||
		got.CostAlertPct != want.CostAlertPct || got.CostHardCutoff != want.CostHardCutoff {
		t.Fatalf("cost budget round trip = %+v, want %+v", got, want)
	}

	listed, err := r.ListProviderLimits(ctx)
	if err != nil {
		t.Fatalf("ListProviderLimits: %v", err)
	}
	if l := listed["node-nara"]; l.CostLimitMicros != want.CostLimitMicros || l.CostPeriod != want.CostPeriod {
		t.Fatalf("listed cost budget = %+v, want %+v", l, want)
	}

	// A policy save must not disturb a budget it does not carry: the write is a
	// whole-row update, so the caller always sends the fields it read.
	if err := r.SetProviderLimits(ctx, "node-nara", ProviderLimits{RPM: 20}); err != nil {
		t.Fatalf("SetProviderLimits (clear): %v", err)
	}
	if got, _ := r.GetProviderLimits(ctx, "node-nara"); got.CostLimitMicros != 0 {
		t.Fatalf("cleared policy kept CostLimitMicros = %d, want 0", got.CostLimitMicros)
	}
}

func TestSetProviderLimitsRejectsInvalidCostBudgets(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	if _, err := r.CreateProviderNode("node-nara", "openai-compatible", "Nara", `{"prefix":"nara"}`); err != nil {
		t.Fatalf("CreateProviderNode: %v", err)
	}
	for _, tc := range []struct {
		name    string
		limits  ProviderLimits
		wantErr string
	}{
		{"negative ceiling", ProviderLimits{CostLimitMicros: -1}, "cannot be negative"},
		{"bad period", ProviderLimits{CostLimitMicros: 1, CostPeriod: "yearly"}, "costPeriod"},
		{"alert over 100", ProviderLimits{CostAlertPct: 101}, "costAlertPct"},
		{"alert negative", ProviderLimits{CostAlertPct: -5}, "costAlertPct"},
	} {
		err := r.SetProviderLimits(ctx, "node-nara", tc.limits)
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: SetProviderLimits error = %v, want it to name %q", tc.name, err, tc.wantErr)
		}
	}
}

// TestProviderBudgetSpendOnBothEngines is the §4.H.4 differential: the same
// budget write and the same ledger read run on SQLite and PostgreSQL 16 and
// must answer the same numbers. Skipped without TEST_PG_DSN.
func TestProviderBudgetSpendOnBothEngines(t *testing.T) {
	pgDSN := os.Getenv("TEST_PG_DSN")
	if pgDSN == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG differential")
	}
	ctx := context.Background()
	want := ProviderLimits{CostLimitMicros: 7_500_000, CostPeriod: "weekly", CostAlertPct: 60, CostHardCutoff: true}

	check := func(t *testing.T, r *Repo) {
		t.Helper()
		const node = "node-diff-budget"
		if _, err := r.CreateProviderNode(node, "openai-compatible", "Diff", `{"prefix":"diff"}`); err != nil {
			t.Fatalf("CreateProviderNode: %v", err)
		}
		if err := r.SetProviderLimits(ctx, node, want); err != nil {
			t.Fatalf("SetProviderLimits: %v", err)
		}
		got, err := r.GetProviderLimits(ctx, node)
		if err != nil {
			t.Fatalf("GetProviderLimits: %v", err)
		}
		if got.CostLimitMicros != want.CostLimitMicros || got.CostPeriod != want.CostPeriod ||
			got.CostAlertPct != want.CostAlertPct || got.CostHardCutoff != want.CostHardCutoff {
			t.Fatalf("stored cost budget = %+v, want %+v", got, want)
		}
		seedProviderSpend(t, r, node, time.Hour, 1.5, 30, 12)
		spend, err := r.SpendForProviderSince(ctx, node, "")
		if err != nil {
			t.Fatalf("SpendForProviderSince: %v", err)
		}
		if spend.Micros != 1_500_000 || spend.Tokens != 42 {
			t.Fatalf("ledger read = %+v, want 1500000 micros / 42 tokens", spend)
		}
	}

	t.Run("sqlite", func(t *testing.T) { check(t, openEphemeralSchemaDB(t)) })

	pgDB, err := OpenDatabase(pgDSN)
	if err != nil {
		t.Fatalf("open pg: %v", err)
	}
	defer func() { _ = pgDB.Close() }()
	if err := EnsureCoreSchema(pgDB); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	check(t, NewRepo(pgDB))
}
