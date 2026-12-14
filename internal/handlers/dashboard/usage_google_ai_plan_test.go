package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Upstream parity decolua/9router 61d3e1b3 ("feat(google-ai-plan): show plan
// quota in usage"): the Google AI Ultra plan's per-user quota must be readable
// through the dashboard usage dispatcher.

const googleAiPlanQuotaBody = `{"quotaItems":[{"type":"tokens","remainingPercentage":75,"resetTime":"2026-01-01T00:00:00Z"},{"type":"requests","remainingPercentage":10,"resetTime":"2026-01-01T00:00:00Z"}]}`

func TestFetchGoogleAiPlanUsageQuotaRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gemini-4-hydrogen:getUsagePerUserQuota" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(googleAiPlanQuotaBody))
	}))
	defer srv.Close()

	orig := googleAiPlanQuotaBaseURL
	googleAiPlanQuotaBaseURL = srv.URL
	defer func() { googleAiPlanQuotaBaseURL = orig }()

	res, ok := fetchProviderUsage(context.Background(), "google-ai-plan", map[string]any{"accessToken": "tok"})
	if !ok {
		t.Fatal("fetchProviderUsage does not handle google-ai-plan")
	}
	if res.plan != "Google AI Ultra" {
		t.Errorf("plan = %q, want Google AI Ultra", res.plan)
	}
	tokens, ok := res.quotas["gemini-4-hydrogen"].(map[string]any)
	if !ok {
		t.Fatalf("no tokens row: %+v", res.quotas)
	}
	if tokens["total"] != float64(100) || tokens["used"] != float64(25) || tokens["remaining"] != float64(75) {
		t.Errorf("tokens row = %+v, want total 100 / used 25 / remaining 75", tokens)
	}
	if tokens["remainingPercentage"] != float64(75) {
		t.Errorf("remainingPercentage = %v, want 75", tokens["remainingPercentage"])
	}
	if tokens["resetAt"] != "2026-01-01T00:00:00Z" {
		t.Errorf("resetAt = %v, want 2026-01-01T00:00:00Z", tokens["resetAt"])
	}
	requests, ok := res.quotas["gemini-4-hydrogen:requests"].(map[string]any)
	if !ok {
		t.Fatalf("no requests row: %+v", res.quotas)
	}
	if requests["name"] != "Gemini 4 Hydrogen (requests)" {
		t.Errorf("requests name = %v, want Gemini 4 Hydrogen (requests)", requests["name"])
	}
	if requests["used"] != float64(90) {
		t.Errorf("requests used = %v, want 90", requests["used"])
	}
}

func TestFetchGoogleAiPlanUsageMessages(t *testing.T) {
	orig := googleAiPlanQuotaBaseURL
	googleAiPlanQuotaBaseURL = "http://127.0.0.1:0/unused"
	defer func() { googleAiPlanQuotaBaseURL = orig }()

	res, ok := fetchProviderUsage(context.Background(), "google-ai-plan", map[string]any{})
	if !ok {
		t.Fatal("fetchProviderUsage does not handle google-ai-plan")
	}
	if res.message != "Google AI Ultra access token not available." {
		t.Errorf("no-token message = %q", res.message)
	}

	for status, want := range map[int]string{
		http.StatusUnauthorized: "Google AI Ultra authentication failed. Reconnect the account.",
		http.StatusForbidden:    "This Google account doesn't have an eligible Google AI Ultra plan.",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		googleAiPlanQuotaBaseURL = srv.URL
		res, ok := fetchProviderUsage(context.Background(), "google-ai-plan", map[string]any{"accessToken": "tok"})
		srv.Close()
		if !ok {
			t.Fatalf("status %d: not handled", status)
		}
		if res.message != want {
			t.Errorf("status %d: message = %q, want %q", status, res.message, want)
		}
		if len(res.quotas) != 0 {
			t.Errorf("status %d: quotas = %+v, want none", status, res.quotas)
		}
	}
}
