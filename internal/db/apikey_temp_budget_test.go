package db

import (
	"testing"
	"time"

	"9router/proxy/internal/models"
)

// The temporary budget top-up columns (#2723): additive apiKeys columns read
// through the same scan the #2721 session caps ride, with 0/"" meaning off so
// every key written before the feature behaves as before. The dual-engine
// leg runs the same assertions on PostgreSQL when TEST_PG_DSN names a live
// PG16 (AGENTS.md §4.H); it skips without one.
func TestTempBudgetRoundTrip(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkTempBudgetRoundTrip(t, openEphemeralSchemaDB(t)) })
	t.Run("pg", func(t *testing.T) { checkTempBudgetRoundTrip(t, pgProbeRepo(t)) })
}

func checkTempBudgetRoundTrip(t *testing.T, r *Repo) {
	t.Helper()
	const id = "pgprobe-tempbudget"
	t.Cleanup(func() {
		_, _ = r.db.Exec(`DELETE FROM apiKeys WHERE id = ?`, id)
	})
	if err := r.CreateApiKey(id, "sk-tempbudget-001", "temp budget key", ""); err != nil {
		t.Fatalf("CreateApiKey: %v", err)
	}

	got, err := r.GetApiKeyByID(id)
	if err != nil || got == nil {
		t.Fatalf("GetApiKeyByID: %v", err)
	}
	if got.TempBudgetIncreaseMicros != 0 || got.TempBudgetExpiry != "" {
		t.Errorf("fresh key top-up = %d/%q, want 0/\"\"",
			got.TempBudgetIncreaseMicros, got.TempBudgetExpiry)
	}

	expiry := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	if err := r.SetApiKeyTempBudget(id, 4_000_000, expiry); err != nil {
		t.Fatalf("SetApiKeyTempBudget: %v", err)
	}
	got, err = r.GetApiKeyByID(id)
	if err != nil || got == nil {
		t.Fatalf("GetApiKeyByID after set: %v", err)
	}
	if got.TempBudgetIncreaseMicros != 4_000_000 || got.TempBudgetExpiry != expiry {
		t.Errorf("top-up = %d/%q, want 4000000/%q",
			got.TempBudgetIncreaseMicros, got.TempBudgetExpiry, expiry)
	}

	// The listing path uses the same reader and must agree.
	keys, err := r.GetApiKeys()
	if err != nil {
		t.Fatalf("GetApiKeys: %v", err)
	}
	var listed *models.APIKey
	for i := range keys {
		if keys[i].ID == id {
			listed = keys[i]
		}
	}
	if listed == nil || listed.TempBudgetIncreaseMicros != 4_000_000 || listed.TempBudgetExpiry != expiry {
		t.Errorf("listing top-up = %v, want 4000000/%q", listed, expiry)
	}

	// A re-send replaces the previous raise (never stacks) and an empty
	// write clears both columns.
	if err := r.SetApiKeyTempBudget(id, 2_000_000, expiry); err != nil {
		t.Fatalf("re-send SetApiKeyTempBudget: %v", err)
	}
	if got, _ = r.GetApiKeyByID(id); got.TempBudgetIncreaseMicros != 2_000_000 {
		t.Errorf("top-up after re-send = %d, want 2000000 (replace, never stack)", got.TempBudgetIncreaseMicros)
	}
	if err := r.SetApiKeyTempBudget(id, 0, ""); err != nil {
		t.Fatalf("clear SetApiKeyTempBudget: %v", err)
	}
	if got, _ = r.GetApiKeyByID(id); got.TempBudgetIncreaseMicros != 0 || got.TempBudgetExpiry != "" {
		t.Errorf("cleared top-up = %d/%q, want 0/\"\"", got.TempBudgetIncreaseMicros, got.TempBudgetExpiry)
	}
}
