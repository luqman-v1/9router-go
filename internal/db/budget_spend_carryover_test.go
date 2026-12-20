package db

import (
	"context"
	"testing"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
)

// seedCostLedgerRow inserts one usageHistory row with an exact cost, the way
// the budget reader converts it to micros.
func seedCostLedgerRow(t *testing.T, repo *Repo, id int64, clientKey, provider string, cost float64, prompt, compl int, at time.Time) {
	t.Helper()
	ts := at.UTC().Truncate(time.Second).Format(time.RFC3339)
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (id, timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
		 VALUES (?, ?, ?, 'gpt-4o', 'conn-1', 'upstream-cred', ?, '/v1/chat/completions', ?, ?, ?, 'success', '{}', '')`,
		id, ts, provider, clientKey, prompt, compl, cost,
	); err != nil {
		t.Fatalf("seed usageHistory row %d: %v", id, err)
	}
}

// TestPruneCarriesCostIntoBudgetSpend is the #2805 acceptance: a hardCutoff
// 'total' budget reads its spend from usageHistory cost, and a ledger prune
// that deletes old rows must bank that cost in the carryover instead of
// refunding the budget. Tokens were carried before; cost was silently dropped.
func TestPruneCarriesCostIntoBudgetSpend(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()

	const rawKey = "sk-prune-cost-000000001"
	if err := repo.CreateApiKey("key-cost", rawKey, "cost key", "m"); err != nil {
		t.Fatalf("CreateApiKey: %v", err)
	}
	if err := repo.SetApiKeyPeriodBudget("key-cost", 5_000_000, 0, "total", 80, true); err != nil {
		t.Fatalf("SetApiKeyPeriodBudget: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := repo.RawDB().Exec(
		`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt)
		 VALUES ('node-cost', 'openai-compatible', 'Cost Node', '{}', ?, ?)`,
		now.Format(time.RFC3339), now.Format(time.RFC3339),
	); err != nil {
		t.Fatalf("seed providerNodes: %v", err)
	}

	// Two doomed rows (40 days old, prune retention 30): $0.50 and $1.25,
	// 150 and 225 tokens, attributed to the key through clientKey and to the
	// node through provider.
	masked := handlerutil.MaskAPIKey(rawKey)
	seedCostLedgerRow(t, repo, 1, masked, "node-cost", 0.50, 100, 50, now.Add(-40*24*time.Hour))
	seedCostLedgerRow(t, repo, 2, masked, "node-cost", 1.25, 200, 25, now.Add(-40*24*time.Hour))

	want := budget.Spend{Micros: 1_750_000, Tokens: 375}
	beforeKey, err := repo.SpendForKeySince(ctx, rawKey, "")
	if err != nil {
		t.Fatalf("spend before prune: %v", err)
	}
	if beforeKey != want {
		t.Fatalf("spend before prune = %+v, want %+v", beforeKey, want)
	}
	beforeNode, err := repo.SpendForProviderSince(ctx, "node-cost", "")
	if err != nil {
		t.Fatalf("provider spend before prune: %v", err)
	}
	if beforeNode != want {
		t.Fatalf("provider spend before prune = %+v, want %+v", beforeNode, want)
	}

	res, err := repo.PruneUsageHistory(ctx, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("PruneUsageHistory: %v", err)
	}
	if res.Rows != 2 {
		t.Fatalf("pruned rows = %d, want 2", res.Rows)
	}
	// Both dimensions carry the same two rows, so the reported total counts
	// each once per table it landed in.
	if res.CarriedTokens != 750 {
		t.Errorf("carried tokens = %d, want 750", res.CarriedTokens)
	}

	// The budget must not be refunded: the deleted rows' cost is still there.
	afterKey, err := repo.SpendForKeySince(ctx, rawKey, "")
	if err != nil {
		t.Fatalf("spend after prune: %v", err)
	}
	if afterKey != want {
		t.Errorf("INVARIANT VIOLATED: spend after prune = %+v, want %+v", afterKey, want)
	}
	afterNode, err := repo.SpendForProviderSince(ctx, "node-cost", "")
	if err != nil {
		t.Fatalf("provider spend after prune: %v", err)
	}
	if afterNode != want {
		t.Errorf("provider spend after prune = %+v, want %+v", afterNode, want)
	}

	// The carryover rows hold the folded amounts exactly.
	var keyTokens, keyMicros int64
	if err := repo.RawDB().QueryRow(
		`SELECT tokens, costMicros FROM usageLedgerCarryover WHERE keyId = 'key-cost'`,
	).Scan(&keyTokens, &keyMicros); err != nil {
		t.Fatalf("read usage carryover: %v", err)
	}
	if keyTokens != 375 || keyMicros != 1_750_000 {
		t.Errorf("usage carryover = (%d tokens, %d micros), want (375, 1750000)", keyTokens, keyMicros)
	}
	var nodeTokens, nodeMicros int64
	if err := repo.RawDB().QueryRow(
		`SELECT tokens, costMicros FROM providerLedgerCarryover WHERE providerId = 'node-cost'`,
	).Scan(&nodeTokens, &nodeMicros); err != nil {
		t.Fatalf("read provider carryover: %v", err)
	}
	if nodeTokens != 375 || nodeMicros != 1_750_000 {
		t.Errorf("provider carryover = (%d tokens, %d micros), want (375, 1750000)", nodeTokens, nodeMicros)
	}

	// A second run with nothing left to delete must not double-bank: the
	// carryover rows stay put and the spend reads the same.
	res2, err := repo.PruneUsageHistory(ctx, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("second PruneUsageHistory: %v", err)
	}
	if res2.Rows != 0 {
		t.Errorf("second prune removed %d rows, want 0", res2.Rows)
	}
	var keyMicros2 int64
	if err := repo.RawDB().QueryRow(
		`SELECT costMicros FROM usageLedgerCarryover WHERE keyId = 'key-cost'`,
	).Scan(&keyMicros2); err != nil {
		t.Fatalf("re-read usage carryover: %v", err)
	}
	if keyMicros2 != 1_750_000 {
		t.Errorf("second prune left usage carryover micros = %d, want 1750000 (idempotent)", keyMicros2)
	}
	afterKey2, err := repo.SpendForKeySince(ctx, rawKey, "")
	if err != nil {
		t.Fatalf("spend after second prune: %v", err)
	}
	if afterKey2 != want {
		t.Errorf("spend after second prune = %+v, want %+v", afterKey2, want)
	}
	afterNode2, err := repo.SpendForProviderSince(ctx, "node-cost", "")
	if err != nil {
		t.Fatalf("provider spend after second prune: %v", err)
	}
	if afterNode2 != want {
		t.Errorf("provider spend after second prune = %+v, want %+v", afterNode2, want)
	}
}

// TestSpendForKeySinceWindowedIgnoresCarryover pins the boundary the fix draws:
// a windowed read sums only live rows. A carryover row is a lump covering
// everything older than a prune's cutoff, so billing it into a window whose
// floor may sit inside that range would charge the window for spend older
// than the window.
func TestSpendForKeySinceWindowedIgnoresCarryover(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()

	const rawKey = "sk-prune-win-00000001"
	if err := repo.CreateApiKey("key-win", rawKey, "window key", "m"); err != nil {
		t.Fatalf("CreateApiKey: %v", err)
	}
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageLedgerCarryover (keyId, tokens, costMicros, updatedAt) VALUES ('key-win', 99, 9_900_000, '2026-01-01T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed carryover: %v", err)
	}

	got, err := repo.SpendForKeySince(ctx, rawKey, time.Now().UTC().Add(-24*time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatalf("windowed spend: %v", err)
	}
	if got != (budget.Spend{}) {
		t.Errorf("windowed spend = %+v, want zero (the carryover lump must not reach a window)", got)
	}
}
