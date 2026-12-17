package db

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestComboFallbackCodesRoundTrip pins the per-combo trigger override column
// (issue #2690): the setter stores the raw JSON array, the name-keyed getter
// returns it, a combo without an override reads as "", and a missing combo
// reads as "" too.
func TestComboFallbackCodesRoundTrip(t *testing.T) {
	ctx := context.Background()
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.CreateCombo("c-fb-1", "c-fb-1", "", `["openai/gpt-4o"]`, "fallback", ""); err != nil {
		t.Fatalf("create combo: %v", err)
	}
	if err := repo.CreateCombo("c-fb-2", "c-fb-2", "", `["openai/gpt-4o"]`, "fallback", ""); err != nil {
		t.Fatalf("create combo: %v", err)
	}

	// A combo written before the feature has no override.
	raw, err := repo.ComboFallbackStatusCodesByName(ctx, "c-fb-2")
	if err != nil || raw != "" {
		t.Fatalf("fresh combo override = %q, err %v; want \"\"", raw, err)
	}

	if err := repo.SetComboFallbackCodes(ctx, "c-fb-1", "[400,429]"); err != nil {
		t.Fatalf("set override: %v", err)
	}
	raw, err = repo.ComboFallbackStatusCodesByName(ctx, "c-fb-1")
	if err != nil || raw != "[400,429]" {
		t.Fatalf("override = %q, err %v; want [400,429]", raw, err)
	}

	// Clearing restores the default.
	if err := repo.SetComboFallbackCodes(ctx, "c-fb-1", ""); err != nil {
		t.Fatalf("clear override: %v", err)
	}
	if raw, _ = repo.ComboFallbackStatusCodesByName(ctx, "c-fb-1"); raw != "" {
		t.Fatalf("override after clear = %q; want \"\"", raw)
	}

	// A combo that does not exist is not an error and not an override.
	if raw, err = repo.ComboFallbackStatusCodesByName(ctx, "no-such-combo"); err != nil || raw != "" {
		t.Fatalf("missing combo = %q, err %v; want \"\"", raw, err)
	}
}

// TestComboFallbackCodesRunsOnBothEngines is the dual-engine differential:
// the same override write and read lands the same column on SQLite and
// PostgreSQL. The PostgreSQL leg skips without TEST_PG_DSN; the pg-smoke
// workflow names this test in its -run list so the leg runs in CI.
func TestComboFallbackCodesRunsOnBothEngines(t *testing.T) {
	ctx := context.Background()
	exercise := func(t *testing.T, repo *Repo, name string, cleanup func()) {
		t.Helper()
		if cleanup != nil {
			t.Cleanup(cleanup)
		}
		if err := repo.CreateCombo("c-fb-both", name, "", `["openai/gpt-4o"]`, "fallback", ""); err != nil {
			t.Fatalf("create combo: %v", err)
		}
		if err := repo.SetComboFallbackCodes(ctx, "c-fb-both", "[400]"); err != nil {
			t.Fatalf("set override: %v", err)
		}
		raw, err := repo.ComboFallbackStatusCodesByName(ctx, name)
		if err != nil {
			t.Fatalf("read override: %v", err)
		}
		if raw != "[400]" {
			t.Fatalf("override = %q, want [400]", raw)
		}
	}

	t.Run("sqlite", func(t *testing.T) {
		database, cleanup := setupTestDB(t)
		t.Cleanup(cleanup)
		exercise(t, NewRepo(database), "c-fb-sqlite", nil)
	})

	pgDSN := os.Getenv("TEST_PG_DSN")
	if pgDSN == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG differential")
	}
	t.Run("postgres", func(t *testing.T) {
		conn, err := OpenDatabase(pgDSN)
		if err != nil {
			t.Fatalf("open pg: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := EnsureCoreSchema(conn); err != nil {
			t.Fatalf("pg schema: %v", err)
		}
		repo := NewRepo(conn)
		name := time.Now().UTC().Format("c-fb-20060102-150405.000000000")
		cleanup := func() {
			_, _ = conn.ExecContext(ctx, `DELETE FROM combos WHERE id = 'c-fb-both'`)
		}
		exercise(t, repo, name, cleanup)
	})
}
