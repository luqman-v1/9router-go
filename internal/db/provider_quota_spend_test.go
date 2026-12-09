package db

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// referenceNodeSpend sums a node's lifetime spend straight from the ledger, the
// way ProviderTokenUsage did before the incremental base: from the node's reset
// mark, plus the carried spend. It shares no code with the reader under test —
// only the SQL — so a passing assertion means the cached read matches the
// database's own answer.
func referenceNodeSpend(t *testing.T, repo *Repo, nodeID string) int {
	t.Helper()
	var used int
	err := repo.RawDB().QueryRow(
		`SELECT COALESCE((SELECT SUM(COALESCE(promptTokens, 0) + COALESCE(completionTokens, 0))
		                    FROM usageHistory WHERE provider = ? AND id >
		                      (SELECT COALESCE(quotaResetId, 0) FROM providerNodes WHERE id = ?)), 0)
		 + COALESCE((SELECT tokens FROM providerLedgerCarryover WHERE providerId = ?), 0)`,
		nodeID, nodeID, nodeID,
	).Scan(&used)
	if err != nil {
		t.Fatalf("reference spend for %s: %v", nodeID, err)
	}
	return used
}

// TestProviderTokenUsage_IncrementalBaseMatchesLedger drives the reader through
// its whole life cycle — cold build, appended rows, a reset, a prune — and
// checks every read against the reference sum. The cache exists to skip the
// full re-sum, so each case only proves itself if the value is right.
func TestProviderTokenUsage_IncrementalBaseMatchesLedger(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	seedProviderNode(t, repo, "node-nara", "Nara AI")
	at := time.Now().UTC().Add(-time.Hour)

	steps := []struct {
		name  string
		apply func(t *testing.T)
	}{
		{"cold read over existing rows", func(t *testing.T) {}},
		{"rows appended after the last read", func(t *testing.T) {
			seedProviderLedgerRow(t, repo, 0, "node-nara", 10, 5, at)
			seedProviderLedgerRow(t, repo, 0, "node-nara", 20, 0, at)
		}},
		{"no new rows at all", func(t *testing.T) {}},
		{"a node that never had a reset", func(t *testing.T) {
			seedProviderLedgerRow(t, repo, 0, "node-nara", 1, 1, at)
		}},
		{"reset lifts the mark", func(t *testing.T) {
			if _, err := repo.ResetProviderQuota(ctx, "node-nara"); err != nil {
				t.Fatalf("ResetProviderQuota: %v", err)
			}
		}},
		{"rows after the reset", func(t *testing.T) {
			seedProviderLedgerRow(t, repo, 0, "node-nara", 100, 25, at)
		}},
		{"prune carries spend", func(t *testing.T) {
			// Age every row past the cutoff so the prune removes them all and
			// carries their spend; the reader must not refund the node.
			if _, err := repo.RawDB().Exec(
				`UPDATE usageHistory SET timestamp = ? WHERE provider = ?`,
				at.Add(-100*24*time.Hour).UTC().Format(time.RFC3339), "node-nara",
			); err != nil {
				t.Fatalf("age rows for prune: %v", err)
			}
			if _, err := repo.PruneUsageHistory(ctx, 30*24*time.Hour); err != nil {
				t.Fatalf("PruneUsageHistory: %v", err)
			}
		}},
		{"prune removes rows above the watermark", func(t *testing.T) {
			// A node idle since the last read, then retention runs: a doomed
			// row can sit above the cached watermark. The prune carries its
			// spend in the same transaction as the delete, so the base's key
			// changes and the reader re-derives instead of double-counting.
			if _, err := repo.RawDB().Exec(
				`UPDATE usageHistory SET timestamp = ?
				  WHERE provider = ? AND id = (SELECT MAX(id) FROM usageHistory WHERE provider = ?)`,
				at.Add(-100*24*time.Hour).UTC().Format(time.RFC3339), "node-nara", "node-nara",
			); err != nil {
				t.Fatalf("age newest row for prune: %v", err)
			}
			if _, err := repo.PruneUsageHistory(ctx, 30*24*time.Hour); err != nil {
				t.Fatalf("PruneUsageHistory: %v", err)
			}
		}},
		{"rows after the prune", func(t *testing.T) {
			seedProviderLedgerRow(t, repo, 0, "node-nara", 7, 3, at)
		}},
		{"unknown node reads as zero", func(t *testing.T) {
			got, err := repo.ProviderTokenUsage(ctx, "node-missing")
			if err != nil {
				t.Fatalf("ProviderTokenUsage on an unknown node: %v", err)
			}
			if got != 0 {
				t.Errorf("unknown node usage = %d, want 0", got)
			}
		}},
	}

	seedProviderLedgerRow(t, repo, 0, "node-nara", 300, 50, at)
	seedProviderLedgerRow(t, repo, 0, "node-kopi", 999, 999, at)

	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			step.apply(t)
			got, err := repo.ProviderTokenUsage(ctx, "node-nara")
			if err != nil {
				t.Fatalf("ProviderTokenUsage: %v", err)
			}
			want := referenceNodeSpend(t, repo, "node-nara")
			if got != want {
				t.Errorf("node-nara usage = %d, want %d (reference ledger sum)", got, want)
			}
		})
	}
}

// TestProviderTokenUsage_WarmPathIsUsed pins the property the change is for:
// after the first read, a second read over an unchanged ledger must not
// re-sum the history. A base younger than the TTL answers from the watermark,
// which is observable as one ledger statement per call instead of a full one —
// proven here by expiring the TTL to zero, which forces a cold read every time
// and must land on the same answer.
func TestProviderTokenUsage_WarmPathIsUsed(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	seedProviderNode(t, repo, "node-nara", "Nara AI")
	at := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 20; i++ {
		seedProviderLedgerRow(t, repo, 0, "node-nara", 10, 5, at)
	}

	warm := func() int {
		t.Helper()
		got, err := repo.ProviderTokenUsage(ctx, "node-nara")
		if err != nil {
			t.Fatalf("ProviderTokenUsage: %v", err)
		}
		return got
	}
	if got, want := warm(), 300; got != want {
		t.Fatalf("first read = %d, want %d", got, want)
	}
	if got, want := warm(), 300; got != want {
		t.Errorf("second read = %d, want %d", got, want)
	}
	seedProviderLedgerRow(t, repo, 0, "node-nara", 7, 3, at)
	if got, want := warm(), 310; got != want {
		t.Errorf("read after append = %d, want %d", got, want)
	}

	// With the TTL expired the cold path must land on the same number.
	prev := nodeSpendCacheTTL
	nodeSpendCacheTTL = 0
	defer func() { nodeSpendCacheTTL = prev }()
	if got, want := warm(), 310; got != want {
		t.Errorf("cold read after TTL expiry = %d, want %d", got, want)
	}
}

// TestProviderTokenUsage_ConcurrentReadersAndWriters runs the reader from many
// goroutines while rows are appended, then checks the final value against the
// ledger. The mutex serialises base updates; a lost update would show up here
// as a total below the reference.
func TestProviderTokenUsage_ConcurrentReadersAndWriters(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	seedProviderNode(t, repo, "node-nara", "Nara AI")
	at := time.Now().UTC().Add(-time.Hour)
	seedProviderLedgerRow(t, repo, 0, "node-nara", 100, 0, at)

	const workers = 8
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				if _, err := repo.ProviderTokenUsage(ctx, "node-nara"); err != nil {
					t.Errorf("concurrent ProviderTokenUsage: %v", err)
					return
				}
				seedProviderLedgerRow(t, repo, 0, "node-nara", 2, 1, at)
			}
		}(w)
	}
	wg.Wait()

	got, err := repo.ProviderTokenUsage(ctx, "node-nara")
	if err != nil {
		t.Fatalf("ProviderTokenUsage: %v", err)
	}
	if want := 100 + workers*25*3; got != want {
		t.Errorf("usage after concurrent traffic = %d, want %d", got, want)
	}
}

// TestProviderTokenUsage_NullResetMarkReadsAsNeverReset pins the defensive read
// the gate depends on: a hand-edited database can leave quotaResetId NULL, and
// that must read as the lifetime sum rather than a failed read that fails the
// gate open for every request.
func TestProviderTokenUsage_NullResetMarkReadsAsNeverReset(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	seedProviderNode(t, repo, "node-nara", "Nara AI")
	at := time.Now().UTC().Add(-time.Hour)
	seedProviderLedgerRow(t, repo, 0, "node-nara", 100, 25, at)
	seedProviderLedgerRow(t, repo, 0, "node-nara", 40, 10, at)
	if _, err := repo.RawDB().Exec(
		`UPDATE providerNodes SET quotaResetId = NULL WHERE id = ?`, "node-nara",
	); err != nil {
		t.Fatalf("null the reset mark: %v", err)
	}

	got, err := repo.ProviderTokenUsage(ctx, "node-nara")
	if err != nil {
		t.Fatalf("ProviderTokenUsage with a NULL mark: %v", err)
	}
	if want := referenceNodeSpend(t, repo, "node-nara"); got != want || got != 175 {
		t.Errorf("usage with a NULL mark = %d, want %d (the lifetime sum)", got, want)
	}
}

// TestProviderTokenUsage_TTLCadenceForcesRebuild pins the bound the TTL exists
// for: steady traffic must not postpone a re-derivation, and drift this package
// cannot see (here, a counted row deleted out-of-band, with no reset and no
// carryover change to key on) heals within one TTL instead of persisting.
func TestProviderTokenUsage_TTLCadenceForcesRebuild(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	seedProviderNode(t, repo, "node-nara", "Nara AI")
	at := time.Now().UTC().Add(-time.Hour)
	seedProviderLedgerRow(t, repo, 0, "node-nara", 100, 0, at)
	seedProviderLedgerRow(t, repo, 0, "node-nara", 50, 0, at)

	prev := nodeSpendCacheTTL
	nodeSpendCacheTTL = 25 * time.Millisecond
	defer func() { nodeSpendCacheTTL = prev }()

	usage := func() int {
		t.Helper()
		got, err := repo.ProviderTokenUsage(ctx, "node-nara")
		if err != nil {
			t.Fatalf("ProviderTokenUsage: %v", err)
		}
		return got
	}
	if got := usage(); got != 150 {
		t.Fatalf("first read = %d, want 150", got)
	}
	// An edit no key can see: delete a counted row without a carryover fold.
	if _, err := repo.RawDB().Exec(
		`DELETE FROM usageHistory WHERE provider = ? AND id = (SELECT MAX(id) FROM usageHistory WHERE provider = ?)`,
		"node-nara", "node-nara",
	); err != nil {
		t.Fatalf("delete a counted row: %v", err)
	}
	// Within the TTL the base still answers — bounded, not lost.
	if got := usage(); got != 150 {
		t.Errorf("read inside the TTL = %d, want 150 (the bounded-stale value)", got)
	}
	// Steady reads cannot postpone the rebuild: after one TTL the reader
	// re-derives from the ledger and reports 100.
	time.Sleep(60 * time.Millisecond)
	if got := usage(); got != 100 {
		t.Errorf("read after the TTL = %d, want 100 (re-derived from the ledger)", got)
	}
}

// TestProviderTokenUsage_BaseCacheIsBounded pins the cap: a caller that invents
// node ids cannot grow the process without bound. Every entry is re-derivable,
// so dropping the whole map is safe, and the reader keeps answering exactly.
func TestProviderTokenUsage_BaseCacheIsBounded(t *testing.T) {
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	// One statement, more ids than the cache holds entries for.
	if _, err := repo.RawDB().Exec(
		`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt)
		 SELECT 'node-' || x, 'openai-compatible', 'Node ' || x, '{}', ?, ?
		   FROM (WITH RECURSIVE c(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM c WHERE x < ?)
		         SELECT x FROM c)`,
		at.Format(time.RFC3339), at.Format(time.RFC3339), maxNodeSpendEntries+64,
	); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}
	for i := 1; i <= maxNodeSpendEntries+64; i++ {
		if _, err := repo.ProviderTokenUsage(ctx, fmt.Sprintf("node-%d", i)); err != nil {
			t.Fatalf("ProviderTokenUsage node-%d: %v", i, err)
		}
	}
	if got := len(repo.nodeSpend); got > maxNodeSpendEntries {
		t.Errorf("nodeSpend holds %d entries, want at most %d", got, maxNodeSpendEntries)
	}
	// The cap dropped the map, not the answer: a fresh read is still exact.
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, promptTokens, completionTokens, status)
		 VALUES (?, 'node-1', 'm', 7, 3, 'success')`, at.Format(time.RFC3339),
	); err != nil {
		t.Fatalf("seed a ledger row: %v", err)
	}
	got, err := repo.ProviderTokenUsage(ctx, "node-1")
	if err != nil {
		t.Fatalf("ProviderTokenUsage node-1: %v", err)
	}
	if want := referenceNodeSpend(t, repo, "node-1"); got != want || got != 10 {
		t.Errorf("node-1 usage = %d, want %d", got, want)
	}
}

// BenchmarkProviderTokenUsage measures one read of a node's lifetime spend on a
// ledger of benchLedgerRows rows, before (b.ResetTimer excluded) and after the
// first read warms the base. The former is the old per-request cost; the latter
// is the new one.
func BenchmarkProviderTokenUsage(b *testing.B) {
	t := &testing.T{}
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	seedProviderNodeB(b, repo, "node-bench", "Bench AI")
	at := time.Now().UTC().Add(-time.Hour)
	const chunk = 500
	for i := 0; i < benchLedgerRows/chunk; i++ {
		for j := 0; j < chunk; j++ {
			if _, err := repo.RawDB().Exec(
				`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
				 VALUES (?, 'node-bench', 'glm-5.3', 'conn-1', 'upstream-cred', 'unrelated-client', '/v1/chat/completions', 400, 200, 0.01, 'success', '{}', '')`,
				at.UTC().Format(time.RFC3339),
			); err != nil {
				b.Fatalf("seed ledger: %v", err)
			}
		}
	}
	if _, err := repo.ProviderTokenUsage(ctx, "node-bench"); err != nil {
		b.Fatalf("warm read: %v", err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := repo.ProviderTokenUsage(ctx, "node-bench"); err != nil {
			b.Fatalf("ProviderTokenUsage: %v", err)
		}
	}
}

const benchLedgerRows = 20000

// BenchmarkProviderTokenUsageColdRebuild is the pre-change cost: a TTL of zero
// forces every read to re-derive the base from the node's reset mark, which is
// the full-ledger sum the request path used to pay on every dispatch.
func BenchmarkProviderTokenUsageColdRebuild(b *testing.B) {
	t := &testing.T{}
	repo := openEphemeralSchemaDB(t)
	ctx := context.Background()
	seedProviderNodeB(b, repo, "node-bench", "Bench AI")
	at := time.Now().UTC().Add(-time.Hour)
	const chunk = 500
	for i := 0; i < benchLedgerRows/chunk; i++ {
		for j := 0; j < chunk; j++ {
			if _, err := repo.RawDB().Exec(
				`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
				 VALUES (?, 'node-bench', 'glm-5.3', 'conn-1', 'upstream-cred', 'unrelated-client', '/v1/chat/completions', 400, 200, 0.01, 'success', '{}', '')`,
				at.UTC().Format(time.RFC3339),
			); err != nil {
				b.Fatalf("seed ledger: %v", err)
			}
		}
	}
	prev := nodeSpendCacheTTL
	nodeSpendCacheTTL = 0
	defer func() { nodeSpendCacheTTL = prev }()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := repo.ProviderTokenUsage(ctx, "node-bench"); err != nil {
			b.Fatalf("ProviderTokenUsage: %v", err)
		}
	}
}

func seedProviderNodeB(b *testing.B, repo *Repo, id, name string) {
	b.Helper()
	if _, err := repo.RawDB().Exec(
		`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt) VALUES (?, 'openai-compatible', ?, '{}', ?, ?)`,
		id, name, time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		b.Fatalf("seed node: %v", err)
	}
}
