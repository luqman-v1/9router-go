package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/headerquota"
	"9router/proxy/internal/quota"
)

var burnReset = time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC)

// TestAttachBurnRatesMergesIntoQuotaRows pins the dashboard merge: rows whose
// window key has a tracked rate gain the burn fields; untouched rows stay
// byte-identical (issue #2680).
func TestAttachBurnRatesMergesIntoQuotaRows(t *testing.T) {
	quota.Reset()
	t.Cleanup(quota.Reset)

	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	quota.Observe("conn-x/daily", 60, burnReset, base)
	rate, ok := quota.Observe("conn-x/daily", 50, burnReset, base.Add(2*time.Hour))
	if !ok {
		t.Fatal("setup: expected a rate")
	}

	resp := map[string]any{
		"plan": "megaseek",
		"quotas": map[string]any{
			"daily": map[string]any{"remainingPercentage": float64(50)},
			"other": map[string]any{"remainingPercentage": float64(90)},
		},
	}
	attachBurnRates("conn-x", resp)

	quotas := resp["quotas"].(map[string]any)
	daily := quotas["daily"].(map[string]any)
	if daily["burnFractionPerHour"] != rate.FractionPerHour {
		t.Errorf("burnFractionPerHour = %v, want %v", daily["burnFractionPerHour"], rate.FractionPerHour)
	}
	if daily["burnResetAt"] != burnReset.UTC().Format(time.RFC3339) {
		t.Errorf("burnResetAt = %v, want %v", daily["burnResetAt"], burnReset.UTC().Format(time.RFC3339))
	}
	if daily["burnObservedAt"] != rate.ObservedAt.UTC().Format(time.RFC3339) {
		t.Errorf("burnObservedAt = %v, want %v", daily["burnObservedAt"], rate.ObservedAt.UTC().Format(time.RFC3339))
	}

	other := quotas["other"].(map[string]any)
	if len(other) != 1 {
		t.Errorf("untracked row gained fields: %v", other)
	}

	// A connection with no rates must not gain anything.
	resp2 := map[string]any{"quotas": map[string]any{"daily": map[string]any{"remainingPercentage": float64(50)}}}
	attachBurnRates("conn-y", resp2)
	if row := resp2["quotas"].(map[string]any)["daily"].(map[string]any); len(row) != 1 {
		t.Errorf("connection without rates gained fields: %v", row)
	}
}

// TestHandleGetConnectionUsage_ServesBurnRate pins the end-to-end surface:
// a rate the header-quota tap derived from two captured readings rides the
// /api/usage/{connectionId} response on its quota row.
func TestHandleGetConnectionUsage_ServesBurnRate(t *testing.T) {
	prevAge := quota.MinSampleAge
	quota.MinSampleAge = 0
	t.Cleanup(func() { quota.MinSampleAge = prevAge })
	quota.Reset()
	t.Cleanup(quota.Reset)
	t.Cleanup(headerquota.ClearAll)

	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)

	if err := repo.CreateProviderConnectionFull(t.Context(), "conn-hb", "megaseek", "apikey", "Mega", nil, `{"apiKey":"k"}`); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	reset := time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339)
	names := headerquota.HeaderQuotaNames{Limit: "x-quota-limit", Used: "x-quota-used", Reset: "x-quota-reset"}
	h := http.Header{}
	h.Set("x-quota-limit", "1000")
	h.Set("x-quota-used", "400")
	h.Set("x-quota-reset", reset)
	headerquota.Update("conn-hb", h, names)
	h.Set("x-quota-used", "500") // 10pp drop between captures
	headerquota.Update("conn-hb", h, names)

	rec := httptest.NewRecorder()
	setupTestRouter(repo).ServeHTTP(rec, httptest.NewRequest("GET", "/api/usage/conn-hb", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	quotas, _ := out["quotas"].(map[string]any)
	row, _ := quotas["daily"].(map[string]any)
	burn, ok := row["burnFractionPerHour"].(float64)
	if !ok || burn <= 0 {
		t.Fatalf("daily row carries no burn rate: %v (body %s)", row, rec.Body.String())
	}
	if row["burnResetAt"] != reset {
		t.Errorf("burnResetAt = %v, want %v", row["burnResetAt"], reset)
	}
}
