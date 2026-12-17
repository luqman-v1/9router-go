//go:build integration

package db

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestTeamCRUDRunsOnBothEngines is the pg-smoke differential for the teams
// port (issue #2676): the same create → assign → reassign → unassign → spend
// sequence must behave identically on PostgreSQL and SQLite, including the
// NOCASE name uniqueness (an expression index on PG) and the one-open-
// binding-per-key partial unique index. Skipped unless TEST_PG_DSN names a
// live PostgreSQL; pg-smoke runs it with the DSN set.
func TestTeamCRUDRunsOnBothEngines(t *testing.T) {
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set; needs a live PostgreSQL")
	}

	openRepo := func(path string) *Repo {
		t.Helper()
		conn, err := OpenDatabase(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := EnsureCoreSchema(conn); err != nil {
			t.Fatalf("ensure schema %s: %v", path, err)
		}
		return NewRepo(conn)
	}

	run := func(t *testing.T, r *Repo) {
		t.Helper()
		ctx := context.Background()
		amount := 20.0
		duration := "1d"
		team := &Team{Name: "diff-" + uniqueSuffix(t), MaxBudgetUsd: &amount, BudgetDuration: &duration}
		if err := r.CreateTeam(team); err != nil {
			t.Fatalf("create: %v", err)
		}
		if team.MaxBudgetUsd == nil || *team.MaxBudgetUsd != 20 || team.BudgetResetAt == nil {
			t.Fatalf("budget round-trip: %+v", team)
		}
		// NOCASE name uniqueness holds on this engine.
		if err := r.CreateTeam(&Team{Name: "DIFF-" + team.Name[5:]}); err != ErrTeamNameExists {
			t.Fatalf("case-insensitive duplicate must be ErrTeamNameExists, got %v", err)
		}

		const keyID = "diff-key-1"
		if _, err := r.db.Exec(
			`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES (?, ?, 'Diff Key', 1, ?)`,
			keyID, "sk-diff-"+team.ID, time.Now().UTC().Format(time.RFC3339),
		); err != nil {
			t.Fatalf("seed key: %v", err)
		}

		a1, err := r.AssignApiKeyBillingTeam(keyID, team.ID, nil)
		if err != nil {
			t.Fatalf("assign: %v", err)
		}
		if a1.ValidTo != nil {
			t.Fatalf("fresh binding must be open: %+v", a1)
		}
		members, err := r.ListTeamMembers(team.ID)
		if err != nil || len(members) != 1 || members[0].ApiKeyID != keyID {
			t.Fatalf("members: %+v %v", members, err)
		}

		// Ledger rows inside the window are attributed through the binding.
		now := time.Now().UTC()
		raw := "sk-diff-" + team.ID
		if _, err := r.db.Exec(
			`INSERT INTO usageHistory (timestamp, apiKey, clientKey, promptTokens, completionTokens, cost, status)
			 VALUES (?, ?, '', 10, 20, 1.5, 'success')`,
			now.Add(-time.Minute).Format(time.RFC3339), raw,
		); err != nil {
			t.Fatalf("seed ledger: %v", err)
		}
		spend, err := r.SpendForTeamSince(ctx, team.ID, now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
		if err != nil {
			t.Fatalf("spend: %v", err)
		}
		if spend.Micros != 1_500_000 || spend.Tokens != 30 {
			t.Fatalf("spend: got %d micros / %d tokens, want 1500000 / 30", spend.Micros, spend.Tokens)
		}

		// Reassignment closes the old binding at the new start.
		team2 := &Team{Name: team.Name + "-b"}
		if err := r.CreateTeam(team2); err != nil {
			t.Fatalf("create second: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
		a2, err := r.AssignApiKeyBillingTeam(keyID, team2.ID, nil)
		if err != nil {
			t.Fatalf("reassign: %v", err)
		}
		history, err := r.ListApiKeyBillingHistory(keyID)
		if err != nil || len(history) != 2 {
			t.Fatalf("history: %d rows, %v", len(history), err)
		}
		if history[0].ID != a1.ID || history[0].ValidTo == nil || *history[0].ValidTo != a2.ValidFrom {
			t.Fatalf("old binding must close at the new start: %+v", history[0])
		}
		if members, _ := r.ListTeamMembers(team.ID); len(members) != 0 {
			t.Fatalf("old team must have no members: %+v", members)
		}

		// Unassign closes the binding; a second unassign finds nothing.
		if removed, err := r.UnassignApiKeyBillingTeam(keyID, team2.ID); err != nil || !removed {
			t.Fatalf("unassign: %v %v", removed, err)
		}
		if removed, err := r.UnassignApiKeyBillingTeam(keyID, team2.ID); err != nil || removed {
			t.Fatalf("double unassign: %v %v", removed, err)
		}
	}

	run(t, openRepo(filepath.Join(t.TempDir(), "teams-diff.sqlite")))
	run(t, openRepo(dsn))
}

// uniqueSuffix keeps team names distinct across runs against the shared
// pg-smoke database, where earlier rows survive.
func uniqueSuffix(t *testing.T) string {
	t.Helper()
	return time.Now().UTC().Format("20060102T150405.000") + "-" + t.Name()
}
