package db

import (
	"context"
	"strings"
	"testing"

	"9router/proxy/internal/models"
)

// The copy-on-create default budget (issue #2724): a key created with no
// budget in its request is stored with the configured default, LiteLLM's
// default_key_generate_params semantics. Every test here drives only
// pre-existing symbols, so the suite fails behaviourally on the pristine
// base — the red proof for the feature.

const testDefaultMicros = 25_000_000

func seedDefaultKeyBudget(t *testing.T, repo *Repo, micros int64, period string) {
	t.Helper()
	if err := repo.UpdateSettingsRaw(map[string]any{
		"defaultKeyBudgetMicros": micros,
		"defaultKeyBudgetPeriod": period,
	}); err != nil {
		t.Fatalf("seed default key budget: %v", err)
	}
}

func findKey(t *testing.T, repo *Repo, id string) *models.APIKey {
	t.Helper()
	keys, err := repo.GetApiKeys()
	if err != nil {
		t.Fatalf("GetApiKeys: %v", err)
	}
	for _, k := range keys {
		if k.ID == id {
			return k
		}
	}
	t.Fatalf("key %s not found among %d keys", id, len(keys))
	return nil
}

// TestCreateApiKeyWithNoBudgetCopiesDefaultBudget is the red proof: before the
// fix the key is created unbounded (limitMicros 0) even though the operator
// configured a default, which is exactly the unbounded-key gap issue #2724
// describes.
func TestCreateApiKeyWithNoBudgetCopiesDefaultBudget(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)
	seedDefaultKeyBudget(t, repo, testDefaultMicros, "monthly")

	if err := repo.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:  "copy-default",
		Key: "copy-default-key",
	}); err != nil {
		t.Fatalf("CreateApiKeyWithLimits: %v", err)
	}

	k := findKey(t, repo, "copy-default")
	if k.LimitMicros != testDefaultMicros {
		t.Errorf("limitMicros = %d, want %d (the configured default must be copied on create)", k.LimitMicros, testDefaultMicros)
	}
	if k.BudgetPeriod != "monthly" {
		t.Errorf("budgetPeriod = %q, want %q (the default's window travels with it)", k.BudgetPeriod, "monthly")
	}
}

// TestCreateApiKeyDefaultIsCopiedNotLinked proves the copy: editing the
// default after a key exists leaves that key's stored ceiling alone.
func TestCreateApiKeyDefaultIsCopiedNotLinked(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)
	seedDefaultKeyBudget(t, repo, testDefaultMicros, "monthly")

	if err := repo.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:  "before-edit",
		Key: "before-edit-key",
	}); err != nil {
		t.Fatalf("CreateApiKeyWithLimits: %v", err)
	}
	seedDefaultKeyBudget(t, repo, 30_000_000, "weekly")

	if err := repo.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:  "after-edit",
		Key: "after-edit-key",
	}); err != nil {
		t.Fatalf("CreateApiKeyWithLimits: %v", err)
	}

	first := findKey(t, repo, "before-edit")
	if first.LimitMicros != testDefaultMicros || first.BudgetPeriod != "monthly" {
		t.Errorf("existing key moved with the default: limitMicros=%d period=%q, want %d/monthly (copy-on-create, never linked)",
			first.LimitMicros, first.BudgetPeriod, testDefaultMicros)
	}
	second := findKey(t, repo, "after-edit")
	if second.LimitMicros != 30_000_000 || second.BudgetPeriod != "weekly" {
		t.Errorf("new key missed the new default: limitMicros=%d period=%q, want 30000000/weekly", second.LimitMicros, second.BudgetPeriod)
	}
}

// TestImportApiKeyAppliesDefaultBudget pins the import lane: an imported key
// carries no budget fields, so it must take the configured default exactly
// like a dashboard-created key — an import is not a bypass around the default.
func TestImportApiKeyAppliesDefaultBudget(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)
	seedDefaultKeyBudget(t, repo, testDefaultMicros, "monthly")

	res, err := repo.ImportApiKey(context.Background(), ImportApiKeyParams{
		Key: "sk-" + strings.Repeat("a", 29),
	})
	if err != nil {
		t.Fatalf("ImportApiKey: %v", err)
	}
	if !res.Created || res.Key == nil {
		t.Fatalf("import did not create a row: %+v", res)
	}
	if res.Key.LimitMicros != testDefaultMicros {
		t.Errorf("imported key limitMicros = %d, want %d (imports take the default too)", res.Key.LimitMicros, testDefaultMicros)
	}
	if res.Key.BudgetPeriod != "monthly" {
		t.Errorf("imported key budgetPeriod = %q, want %q", res.Key.BudgetPeriod, "monthly")
	}

	// The idempotent retry returns the stored row and must not rewrite it,
	// even with a different default configured in between.
	seedDefaultKeyBudget(t, repo, 30_000_000, "weekly")
	retry, err := repo.ImportApiKey(context.Background(), ImportApiKeyParams{
		ID:  res.Key.ID,
		Key: "sk-" + strings.Repeat("a", 29),
	})
	if err != nil {
		t.Fatalf("idempotent re-import: %v", err)
	}
	if retry.Created {
		t.Fatal("re-import with the same id+key must be the idempotent answer")
	}
	if retry.Key.LimitMicros != testDefaultMicros || retry.Key.BudgetPeriod != "monthly" {
		t.Errorf("idempotent re-import rewrote the stored budget: limitMicros=%d period=%q, want %d/monthly",
			retry.Key.LimitMicros, retry.Key.BudgetPeriod, testDefaultMicros)
	}
}

// TestCreateApiKeyWithoutDefaultStaysUnbounded pins backward compatibility:
// no configured default means keys are created exactly as before.
func TestCreateApiKeyWithoutDefaultStaysUnbounded(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:  "no-default",
		Key: "no-default-key",
	}); err != nil {
		t.Fatalf("CreateApiKeyWithLimits: %v", err)
	}
	k := findKey(t, repo, "no-default")
	if k.LimitMicros != 0 {
		t.Errorf("limitMicros = %d, want 0 with no default configured", k.LimitMicros)
	}
}
