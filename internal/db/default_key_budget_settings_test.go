package db

import (
	"context"
	"testing"
)

// The defaultKeyBudgetMicros / defaultKeyBudgetPeriod settings pair
// (issue #2724) is stored as raw JSON in the settings row and parsed through
// the per-section applies. A field on SettingsData without an apply case reads
// back as its zero value even though UpdateSettingsRaw stored it — these tests
// pin the parse case through the real write/read path.

func TestDefaultKeyBudgetSettingsRoundTrip(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	first, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if first.DefaultKeyBudgetMicros != 0 || first.DefaultKeyBudgetPeriod != "" {
		t.Fatalf("defaults = (%d, %q), want (0, \"\") — empty means no default, fully backward compatible",
			first.DefaultKeyBudgetMicros, first.DefaultKeyBudgetPeriod)
	}

	if err := repo.UpdateSettingsRaw(map[string]any{
		"defaultKeyBudgetMicros": int64(25_000_000),
		"defaultKeyBudgetPeriod": "Monthly", // mixed case on purpose: the parse normalizes
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}
	second, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after write: %v", err)
	}
	if second.DefaultKeyBudgetMicros != 25_000_000 {
		t.Fatalf("defaultKeyBudgetMicros = %d after seeding 25000000 — the parse case is missing", second.DefaultKeyBudgetMicros)
	}
	if second.DefaultKeyBudgetPeriod != "monthly" {
		t.Fatalf("defaultKeyBudgetPeriod = %q, want \"monthly\" (trimmed and lowercased)", second.DefaultKeyBudgetPeriod)
	}

	// A period outside the plans/apiKeys budgetPeriod vocabulary reads as
	// absent rather than as a window the engine would silently resolve to
	// monthly while the dashboard echoed the typo back.
	if err := repo.UpdateSettingsRaw(map[string]any{"defaultKeyBudgetPeriod": "fortnightly"}); err != nil {
		t.Fatalf("UpdateSettingsRaw bad period: %v", err)
	}
	third, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after bad period: %v", err)
	}
	if third.DefaultKeyBudgetPeriod != "" {
		t.Fatalf("defaultKeyBudgetPeriod = %q after storing \"fortnightly\", want \"\" (unknown period dropped)", third.DefaultKeyBudgetPeriod)
	}
	if third.DefaultKeyBudgetMicros != 25_000_000 {
		t.Fatalf("defaultKeyBudgetMicros = %d, want it preserved beside the dropped period", third.DefaultKeyBudgetMicros)
	}
}

// TestCreateApiKeyParamsExplicitBudgetWins pins the params contract: an
// explicit create-request budget always wins, and an explicit 0 is the
// operator choosing "no budget" — the configured default must not override it.
func TestCreateApiKeyParamsExplicitBudgetWins(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)
	seedDefaultKeyBudget(t, repo, 25_000_000, "monthly")

	zero := int64(0)
	period := "Weekly"
	if err := repo.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:           "explicit-zero",
		Key:          "explicit-zero-key",
		LimitMicros:  &zero,
		BudgetPeriod: &period,
	}); err != nil {
		t.Fatalf("CreateApiKeyWithLimits explicit zero: %v", err)
	}
	k := findKey(t, repo, "explicit-zero")
	if k.LimitMicros != 0 {
		t.Errorf("explicit 0 overridden by the default: limitMicros = %d, want 0 (the operator chose no budget)", k.LimitMicros)
	}
	if k.BudgetPeriod != "" {
		t.Errorf("explicit 0 kept a period: budgetPeriod = %q, want \"\"", k.BudgetPeriod)
	}

	winner := int64(5_000_000)
	winnerPeriod := "weekly"
	if err := repo.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:           "explicit-wins",
		Key:          "explicit-wins-key",
		LimitMicros:  &winner,
		BudgetPeriod: &winnerPeriod,
	}); err != nil {
		t.Fatalf("CreateApiKeyWithLimits explicit wins: %v", err)
	}
	k = findKey(t, repo, "explicit-wins")
	if k.LimitMicros != 5_000_000 || k.BudgetPeriod != "weekly" {
		t.Errorf("explicit budget lost: limitMicros=%d period=%q, want 5000000/weekly", k.LimitMicros, k.BudgetPeriod)
	}
}
