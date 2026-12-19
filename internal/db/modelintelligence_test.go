package db

import (
	"context"
	"slices"
	"testing"
)

// Model intelligence domain tests (issue #2678): the refresh's atomic
// upsert+prune, the override CRUD with its clamp, the precedence-resolved
// score read, and the per-source health aggregate.

func intelligenceTestRepo(t *testing.T) *Repo {
	t.Helper()
	d, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	if err := EnsureModelIntelligenceTables(d); err != nil {
		t.Fatalf("model intelligence tables: %v", err)
	}
	return NewRepo(d)
}

func TestApplyIntelligenceRefreshUpsertsAndPrunes(t *testing.T) {
	repo := intelligenceTestRepo(t)
	ctx := context.Background()

	first := []IntelligenceRefresh{
		{Model: "claude-opus-4-6", Category: "default", Score: 0.9, Vendor: "Anthropic"},
		{Model: "kimi-k2", Category: "coding", Score: 0.7},
	}
	upserted, pruned, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, first)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if upserted != 2 || pruned != 0 {
		t.Fatalf("first refresh = upserted %d pruned %d, want 2/0", upserted, pruned)
	}

	// Second refresh drops kimi-k2 and updates claude: the update lands and
	// the vanished row is pruned in the same transaction.
	second := []IntelligenceRefresh{
		{Model: "claude-opus-4-6", Category: "default", Score: 0.95, Vendor: "Anthropic"},
		{Model: "gpt-5.6", Category: "default", Score: 0.8},
	}
	upserted, pruned, err = repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, second)
	if err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if upserted != 2 {
		t.Fatalf("second refresh upserted %d, want 2", upserted)
	}
	if pruned != 1 {
		t.Fatalf("second refresh pruned %d, want 1 (the vanished kimi-k2 row)", pruned)
	}

	rows, err := repo.ListIntelligence(ctx, IntelligenceSourceArenaElo, "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, row := range rows {
		if row.Model == "claude-opus-4-6" && row.Score != 0.95 {
			t.Fatalf("claude score = %v, want the refreshed 0.95", row.Score)
		}
	}
	// Overrides are a different source: the prune must never touch them.
	if err := repo.SetUserFitnessOverrideEntry(ctx, "claude-opus-4-6", "default", 0.5); err != nil {
		t.Fatalf("override set: %v", err)
	}
	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, second); err != nil {
		t.Fatalf("third refresh: %v", err)
	}
	overrides, err := repo.ListIntelligence(ctx, IntelligenceSourceOverride, "")
	if err != nil {
		t.Fatalf("list overrides: %v", err)
	}
	if len(overrides) != 1 {
		t.Fatalf("override rows = %d, want 1 (a source refresh prunes only its own source)", len(overrides))
	}
}

func TestApplyIntelligenceRefreshEmptyKeepsStoredDataset(t *testing.T) {
	repo := intelligenceTestRepo(t)
	ctx := context.Background()
	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, []IntelligenceRefresh{
		{Model: "m-1", Category: "default", Score: 0.5},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// A refresh that resolved to zero rows must not drain the table: the
	// upstream may just be having a bad day.
	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, nil); err != nil {
		t.Fatalf("empty refresh: %v", err)
	}
	rows, err := repo.ListIntelligence(ctx, IntelligenceSourceArenaElo, "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows after empty refresh = %d, want 1", len(rows))
	}
}

func TestGetIntelligenceScoresPrecedence(t *testing.T) {
	repo := intelligenceTestRepo(t)
	ctx := context.Background()

	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, []IntelligenceRefresh{
		{Model: "m-duel", Category: "default", Score: 0.4},
		{Model: "m-elo", Category: "default", Score: 0.9},
	}); err != nil {
		t.Fatalf("arena refresh: %v", err)
	}
	if err := repo.SetUserFitnessOverrideEntry(ctx, "m-duel", "default", 0.75); err != nil {
		t.Fatalf("override: %v", err)
	}

	scores, err := repo.GetIntelligenceScores(ctx, "default")
	if err != nil {
		t.Fatalf("scores: %v", err)
	}
	if got := scores["m-duel"]; got != 0.75 {
		t.Fatalf("m-duel = %v, want the user_override 0.75 over the arena_elo 0.4", got)
	}
	if got := scores["m-elo"]; got != 0.9 {
		t.Fatalf("m-elo = %v, want the arena_elo 0.9", got)
	}
}

func TestUserOverrideClampAndDelete(t *testing.T) {
	repo := intelligenceTestRepo(t)
	ctx := context.Background()

	if err := repo.SetUserFitnessOverrideEntry(ctx, "m-clamp", "default", 5); err != nil {
		t.Fatalf("set high: %v", err)
	}
	scores, err := repo.GetIntelligenceScores(ctx, "default")
	if err != nil {
		t.Fatalf("scores: %v", err)
	}
	if scores["m-clamp"] != 1 {
		t.Fatalf("score %v, want clamped 1", scores["m-clamp"])
	}
	if err := repo.SetUserFitnessOverrideEntry(ctx, "m-clamp", "default", -2); err != nil {
		t.Fatalf("set low: %v", err)
	}
	scores, _ = repo.GetIntelligenceScores(ctx, "default")
	if scores["m-clamp"] != 0 {
		t.Fatalf("score %v, want clamped 0", scores["m-clamp"])
	}

	deleted, err := repo.DeleteUserFitnessOverrideEntry(ctx, "m-clamp", "default")
	if err != nil || !deleted {
		t.Fatalf("delete = %v, %v; want true", deleted, err)
	}
	deleted, err = repo.DeleteUserFitnessOverrideEntry(ctx, "m-clamp", "default")
	if err != nil || deleted {
		t.Fatalf("second delete = %v, %v; want false (idempotent)", deleted, err)
	}
}

func TestIntelligenceExpiryFilteredFromReads(t *testing.T) {
	repo := intelligenceTestRepo(t)
	ctx := context.Background()
	expired := "2020-01-01T00:00:00Z"
	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, []IntelligenceRefresh{
		{Model: "m-old", Category: "default", Score: 0.9, ExpiresAt: &expired},
		{Model: "m-new", Category: "default", Score: 0.5},
	}); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	scores, err := repo.GetIntelligenceScores(ctx, "default")
	if err != nil {
		t.Fatalf("scores: %v", err)
	}
	if _, ok := scores["m-old"]; ok {
		t.Fatalf("expired row leaked into the score read: %v", scores)
	}
	if scores["m-new"] != 0.5 {
		t.Fatalf("live row missing: %v", scores)
	}
}

func TestIntelligenceHealthAggregates(t *testing.T) {
	repo := intelligenceTestRepo(t)
	ctx := context.Background()
	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, []IntelligenceRefresh{
		{Model: "m-a", Category: "default", Score: 0.9},
		{Model: "m-b", Category: "coding", Score: 0.8},
	}); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := repo.SetUserFitnessOverrideEntry(ctx, "m-a", "coding", 0.5); err != nil {
		t.Fatalf("override: %v", err)
	}
	health, err := repo.GetIntelligenceSourcesHealth(ctx)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if health["arena_elo"].Count != 2 {
		t.Fatalf("arena_elo count = %d, want 2", health["arena_elo"].Count)
	}
	if health["user_override"].Count != 1 {
		t.Fatalf("user_override count = %d, want 1", health["user_override"].Count)
	}
	if health["arena_elo"].LastSync == nil || *health["arena_elo"].LastSync == "" {
		t.Fatalf("arena_elo lastSync missing: %+v", health["arena_elo"])
	}
	// Absent sources still answer, with zeros — callers never handle absence.
	if health["user_override"].OldestExpiresAt != nil {
		t.Fatalf("override rows never expire; oldestExpiresAt = %v", health["user_override"].OldestExpiresAt)
	}
}

func TestDeleteIntelligenceBySource(t *testing.T) {
	repo := intelligenceTestRepo(t)
	ctx := context.Background()
	if _, _, err := repo.ApplyIntelligenceRefresh(ctx, IntelligenceSourceArenaElo, []IntelligenceRefresh{
		{Model: "m-a", Category: "default", Score: 0.9},
	}); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := repo.SetUserFitnessOverrideEntry(ctx, "m-a", "default", 0.5); err != nil {
		t.Fatalf("override: %v", err)
	}
	deleted, err := repo.DeleteIntelligenceBySource(ctx, IntelligenceSourceArenaElo)
	if err != nil || deleted != 1 {
		t.Fatalf("deleted = %d, %v; want 1", deleted, err)
	}
	rows, err := repo.ListIntelligence(ctx, "", "")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 || rows[0].Source != IntelligenceSourceOverride {
		t.Fatalf("rows = %+v, want only the override row", rows)
	}
}

// TestIntelligenceRowShapesMatchDeclaration keeps the scan list and the
// schema in step: a column added to one and not the other breaks every read.
func TestIntelligenceRowShapesMatchDeclaration(t *testing.T) {
	repo := intelligenceTestRepo(t)
	rank := int64(3)
	ci := 4.5
	votes := int64(7000)
	expires := "2030-01-01T00:00:00Z"
	_, _, err := repo.ApplyIntelligenceRefresh(context.Background(), IntelligenceSourceArenaElo, []IntelligenceRefresh{
		{Model: "m-full", Vendor: "V", Category: "default", Rank: &rank, Score: 0.8, CI: &ci, Votes: &votes, License: "open", ExpiresAt: &expires},
	})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	rows, err := repo.ListIntelligence(context.Background(), IntelligenceSourceArenaElo, "default")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Vendor != "V" || row.Rank == nil || *row.Rank != 3 || row.CI == nil || *row.CI != 4.5 ||
		row.Votes == nil || *row.Votes != 7000 || row.License != "open" || row.ExpiresAt == nil {
		t.Fatalf("round-trip lost fields: %+v", row)
	}
	if !slices.Contains([]string{IntelligenceSourceArenaElo}, row.Source) {
		t.Fatalf("unexpected source %q", row.Source)
	}
}
