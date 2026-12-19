package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

// POST /api/keys budget behaviour (issue #2724): a create request that sets no
// budget is stored with the configured default, an explicit budget wins, and
// an explicit 0 is the operator choosing "no budget". The tests drive the real
// route table, so the copy-on-create red below fails behaviourally on the
// pristine base through an existing entry point.

func createKeyWithBody(t *testing.T, router http.Handler, body map[string]any) (id string) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/keys", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create apiKey expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	id, _ = created["id"].(string)
	if id == "" {
		t.Fatalf("create returned no id: %s", rec.Body.String())
	}
	return id
}

func listedKeyBudget(t *testing.T, router http.Handler, id string) (micros float64, period string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list keys: status %d: %s", rec.Code, rec.Body.String())
	}
	var listed []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("unmarshal keys: %v", err)
	}
	for _, row := range listed {
		if row["id"] == id {
			m, _ := row["limitMicros"].(float64)
			p, _ := row["budgetPeriod"].(string)
			return m, p
		}
	}
	t.Fatalf("key %s not found among %d listed keys", id, len(listed))
	return 0, ""
}

func disableLogin(t *testing.T, repo *db.Repo) {
	t.Helper()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
}

// TestCreateApiKeyHandlerCopiesDefaultBudget is the handler-lane red proof:
// on the pristine base the key is created with limitMicros 0 even though the
// operator configured a default — the unbounded-key gap issue #2724 describes.
func TestCreateApiKeyHandlerCopiesDefaultBudget(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	disableLogin(t, repo)
	if err := repo.UpdateSettingsRaw(map[string]any{
		"defaultKeyBudgetMicros": 25_000_000,
		"defaultKeyBudgetPeriod": "monthly",
	}); err != nil {
		t.Fatalf("seed default key budget: %v", err)
	}
	router := setupTestRouter(repo)

	id := createKeyWithBody(t, router, map[string]any{"name": "Default Copy Key"})
	micros, period := listedKeyBudget(t, router, id)
	if micros != 25_000_000 {
		t.Errorf("limitMicros = %v, want 25000000 (create with no budget takes the configured default)", micros)
	}
	if period != "monthly" {
		t.Errorf("budgetPeriod = %q, want \"monthly\"", period)
	}
}

// TestCreateApiKeyHandlerExplicitZeroBudgetWins pins the escape hatch: a
// request that names limitMicros 0 chose "no budget", and the default must
// not override it.
func TestCreateApiKeyHandlerExplicitZeroBudgetWins(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	disableLogin(t, repo)
	if err := repo.UpdateSettingsRaw(map[string]any{
		"defaultKeyBudgetMicros": 25_000_000,
		"defaultKeyBudgetPeriod": "monthly",
	}); err != nil {
		t.Fatalf("seed default key budget: %v", err)
	}
	router := setupTestRouter(repo)

	id := createKeyWithBody(t, router, map[string]any{"name": "Explicit Zero Key", "limitMicros": 0})
	micros, period := listedKeyBudget(t, router, id)
	if micros != 0 {
		t.Errorf("limitMicros = %v, want 0 (explicit 0 means the operator chose no budget)", micros)
	}
	if period != "" {
		t.Errorf("budgetPeriod = %q, want \"\"", period)
	}
}

// TestCreateApiKeyHandlerExplicitBudgetWins pins that a create-request budget
// is stored as given instead of being replaced by the default.
func TestCreateApiKeyHandlerExplicitBudgetWins(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	disableLogin(t, repo)
	if err := repo.UpdateSettingsRaw(map[string]any{
		"defaultKeyBudgetMicros": 25_000_000,
		"defaultKeyBudgetPeriod": "monthly",
	}); err != nil {
		t.Fatalf("seed default key budget: %v", err)
	}
	router := setupTestRouter(repo)

	id := createKeyWithBody(t, router, map[string]any{
		"name":         "Explicit Wins Key",
		"limitMicros":  5_000_000,
		"budgetPeriod": "weekly",
	})
	micros, period := listedKeyBudget(t, router, id)
	if micros != 5_000_000 {
		t.Errorf("limitMicros = %v, want 5000000 (explicit create-request budget always wins)", micros)
	}
	if period != "weekly" {
		t.Errorf("budgetPeriod = %q, want \"weekly\"", period)
	}
}

// TestCreateApiKeyHandlerRejectsNegativeBudget pins the boundary the policy
// editor already enforces: a negative amount would read as "unlimited" in the
// limiter while looking like a configured limit in the dashboard.
func TestCreateApiKeyHandlerRejectsNegativeBudget(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	disableLogin(t, repo)
	router := setupTestRouter(repo)

	raw, _ := json.Marshal(map[string]any{"name": "Negative Key", "limitMicros": -1})
	req := httptest.NewRequest(http.MethodPost, "/api/keys", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}

	raw, _ = json.Marshal(map[string]any{"name": "Bad Period Key", "limitMicros": 1, "budgetPeriod": "fortnightly"})
	req = httptest.NewRequest(http.MethodPost, "/api/keys", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}
