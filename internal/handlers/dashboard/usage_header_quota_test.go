package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/headerquota"
)

// TestHandleGetConnectionUsage_PrefersCapturedHeaderQuota pins the serve
// half of issue #2137: a fresh reading captured from upstream response
// headers answers the request from the cache, without an upstream call.
func TestHandleGetConnectionUsage_PrefersCapturedHeaderQuota(t *testing.T) {
	t.Cleanup(headerquota.ClearAll)
	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)

	// No usage fetcher knows this provider; only the captured headers can
	// answer.
	payload := `{"apiKey":"k"}`
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-hq", "megaseek", "apikey", "Mega", nil, payload); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	reset := time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339)
	h := http.Header{}
	h.Set("x-quota-limit", "1000")
	h.Set("x-quota-used", "400")
	h.Set("x-quota-reset", reset)
	headerquota.Update("conn-hq", h, headerquota.HeaderQuotaNames{
		Limit: "x-quota-limit", Used: "x-quota-used", Reset: "x-quota-reset",
	})

	rec := httptest.NewRecorder()
	setupTestRouter(repo).ServeHTTP(rec, httptest.NewRequest("GET", "/api/usage/conn-hq", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["source"] != "response-headers" {
		t.Fatalf("source = %v, want response-headers (body %s)", out["source"], rec.Body.String())
	}
	quotas, _ := out["quotas"].(map[string]any)
	row, _ := quotas["daily"].(map[string]any)
	if row["total"] != float64(1000) || row["used"] != float64(400) {
		t.Errorf("row = %v, want total 1000 used 400", row)
	}
	if row["remainingPercentage"] != float64(60) {
		t.Errorf("remainingPercentage = %v, want 60", row["remainingPercentage"])
	}
}

// TestHandleGetConnectionUsage_StaleHeaderQuotaFallsBack: an expired window
// must not be served from the cache.
func TestHandleGetConnectionUsage_StaleHeaderQuotaFallsBack(t *testing.T) {
	t.Cleanup(headerquota.ClearAll)
	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)

	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-old", "megaseek", "apikey", "Mega", nil, `{"apiKey":"k"}`); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	h := http.Header{}
	h.Set("x-quota-limit", "1000")
	h.Set("x-quota-used", "400")
	h.Set("x-quota-reset", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
	headerquota.Update("conn-old", h, headerquota.HeaderQuotaNames{
		Limit: "x-quota-limit", Used: "x-quota-used", Reset: "x-quota-reset",
	})

	rec := httptest.NewRecorder()
	setupTestRouter(repo).ServeHTTP(rec, httptest.NewRequest("GET", "/api/usage/conn-old", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["source"] == "response-headers" {
		t.Error("an expired header reading was served")
	}
}
