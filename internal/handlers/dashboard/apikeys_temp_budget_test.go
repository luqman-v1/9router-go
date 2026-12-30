package dashboard

import (
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/policy"
)

// The temporary budget top-up (#2723, LiteLLM's temp_budget_increase /
// temp_budget_expiry): a bounded one-off raise to a key's period cap while
// now < expiry. The base limitMicros is never edited, a re-send REPLACES the
// previous raise (never stacks), and after the RFC3339 expiry enforcement
// reverts at read time — no reset job. A bare duration ("30d") is a raise
// length, not a point in time, and is refused 422 (LiteLLM parity).
//
// The assertions run through the existing entry points — PUT /api/keys/{id},
// the /api/keys listing and policy.Resolve on the reloaded row — so the test
// fails on a base without the feature for a behavioural reason (the fields are
// ignored, the cap never moves) rather than a compile error.

func TestTempBudgetRaiseRaisesCapInsideWindow(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	router := setupTestRouter(repo)
	id, _ := createTestKey(t, router, "TopUp")

	// A $1 base period budget, stored once and never touched again.
	if rec := putSessionCaps(t, router, id, map[string]any{"limitMicros": 1_000_000}); rec.Code != http.StatusOK {
		t.Fatalf("set base budget = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	if rec := putSessionCaps(t, router, id, map[string]any{
		"tempBudgetIncreaseMicros": 4_000_000,
		"tempBudgetExpiry":         future,
	}); rec.Code != http.StatusOK {
		t.Fatalf("set top-up = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	key, err := repo.GetApiKeyByID(id)
	if err != nil || key == nil {
		t.Fatalf("reload key: %v", err)
	}
	if got := policy.Resolve(repo, key).LimitMicros; got != 5_000_000 {
		t.Errorf("effective cap inside the window = %d, want 5000000 (base 1000000 + raise 4000000)", got)
	}
}

func TestTempBudgetRaiseRevertsAfterExpiry(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	router := setupTestRouter(repo)
	id, _ := createTestKey(t, router, "TopUpExp")

	if rec := putSessionCaps(t, router, id, map[string]any{"limitMicros": 1_000_000}); rec.Code != http.StatusOK {
		t.Fatalf("set base budget = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec := putSessionCaps(t, router, id, map[string]any{
		"tempBudgetIncreaseMicros": 4_000_000,
		"tempBudgetExpiry":         "2020-01-01T00:00:00Z",
	}); rec.Code != http.StatusOK {
		t.Fatalf("set expired top-up = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	key, err := repo.GetApiKeyByID(id)
	if err != nil || key == nil {
		t.Fatalf("reload key: %v", err)
	}
	pol := policy.Resolve(repo, key)
	if pol.LimitMicros != 1_000_000 {
		t.Errorf("effective cap after expiry = %d, want 1000000 (the raise reverts at read time)", pol.LimitMicros)
	}
}

func TestTempBudgetRaiseRejectsBareDuration(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	router := setupTestRouter(repo)
	id, _ := createTestKey(t, router, "TopUpDur")

	if rec := putSessionCaps(t, router, id, map[string]any{"tempBudgetExpiry": "30d"}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("tempBudgetExpiry \"30d\" = %d, want 422 (a duration is not a point in time)", rec.Code)
	}
}

func TestTempBudgetRaiseReplacesNeverStacks(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	router := setupTestRouter(repo)
	id, _ := createTestKey(t, router, "TopUpRep")
	if rec := putSessionCaps(t, router, id, map[string]any{"limitMicros": 1_000_000}); rec.Code != http.StatusOK {
		t.Fatalf("set base budget = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	for _, raise := range []int64{2_000_000, 3_000_000} {
		if rec := putSessionCaps(t, router, id, map[string]any{
			"tempBudgetIncreaseMicros": raise,
			"tempBudgetExpiry":         future,
		}); rec.Code != http.StatusOK {
			t.Fatalf("re-send top-up %d = %d, want 200: %s", raise, rec.Code, rec.Body.String())
		}
	}

	row := sessionCapsFromList(t, router)
	if got := intFromJSON(row["tempBudgetIncreaseMicros"]); got != 3_000_000 {
		t.Errorf("tempBudgetIncreaseMicros = %d, want 3000000 (re-sending replaces, never stacks)", got)
	}
	if got := intFromJSON(row["limitMicros"]); got != 1_000_000 {
		t.Errorf("limitMicros = %d, want 1000000 (the base budget is stored untouched)", got)
	}

	// An explicit 0 with an empty expiry clears the raise.
	if rec := putSessionCaps(t, router, id, map[string]any{
		"tempBudgetIncreaseMicros": 0,
		"tempBudgetExpiry":         "",
	}); rec.Code != http.StatusOK {
		t.Fatalf("clear top-up = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	row = sessionCapsFromList(t, router)
	if got := intFromJSON(row["tempBudgetIncreaseMicros"]); got != 0 {
		t.Errorf("tempBudgetIncreaseMicros after clear = %d, want 0", got)
	}

	// A negative raise is refused like every other amount column.
	if rec := putSessionCaps(t, router, id, map[string]any{"tempBudgetIncreaseMicros": -1}); rec.Code != http.StatusBadRequest {
		t.Errorf("negative top-up = %d, want 400", rec.Code)
	}
}
