package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestOpenRouterUsage drives the openrouter entry of fetchProviderUsage end to
// end: the stub plays /api/v1/key and /api/v1/credits and the assertions check
// that credits, budget and free-daily-requests map into the usage result
// (upstream decolua/9router 0f4689cdf, open-sse/services/usage/openrouter.js).
func TestOpenRouterUsage(t *testing.T) {
	var keyHits, creditsHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-or-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/key":
			keyHits++
			_, _ = w.Write([]byte(`{"data":{"is_free_tier":false,"effective_budget":{"limit_usd":50,"spend_usd":12.5,"resets_at":"2027-01-01T00:00:00Z"},"free_model_daily_requests":{"used":3,"limit":50}}}`))
		case "/api/v1/credits":
			creditsHits++
			_, _ = w.Write([]byte(`{"data":{"total_credits":80,"total_usage":17.25}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	res, ok := fetchProviderUsage(context.Background(), "openrouter", map[string]any{
		"apiKey":  "sk-or-test",
		"baseUrl": srv.URL,
	})
	if !ok {
		t.Fatalf("fetchProviderUsage has no openrouter case — the live quota fetcher is missing, so OpenRouter connections never show credits or limits")
	}
	if res.plan != "OpenRouter" {
		t.Errorf("plan = %q, want OpenRouter", res.plan)
	}
	if res.message != "" {
		t.Errorf("unexpected message: %s", res.message)
	}
	if keyHits != 1 {
		t.Fatalf("/api/v1/key hits = %d, want 1", keyHits)
	}
	if creditsHits != 1 {
		t.Fatalf("/api/v1/credits hits = %d, want 1 (paid tier must fetch the USD balance)", creditsHits)
	}

	credits, ok := res.quotas["Credits"].(map[string]any)
	if !ok || credits["used"] != float64(17.25) || credits["total"] != float64(80) {
		t.Errorf("Credits row = %v, want used 17.25 / total 80", credits)
	}
	if credits["isCreditBalance"] != true || credits["currency"] != "USD" {
		t.Errorf("Credits row credit markers = %v / %v, want true / USD", credits["isCreditBalance"], credits["currency"])
	}
	wantRemaining := (80 - 17.25) / 80 * 100
	if credits["remainingPercentage"] != wantRemaining {
		t.Errorf("Credits remainingPercentage = %v, want %v", credits["remainingPercentage"], wantRemaining)
	}

	budget, ok := res.quotas["Budget"].(map[string]any)
	if !ok || budget["used"] != float64(12.5) || budget["total"] != float64(50) {
		t.Errorf("Budget row = %v, want used 12.5 / total 50", budget)
	}
	if budget["resetAt"] != "2027-01-01T00:00:00Z" {
		t.Errorf("Budget resetAt = %v, want 2027-01-01T00:00:00Z", budget["resetAt"])
	}

	free, ok := res.quotas["Free requests"].(map[string]any)
	if !ok || free["used"] != float64(3) || free["total"] != float64(50) {
		t.Errorf("Free requests row = %v, want used 3 / total 50", free)
	}
	tomorrow := time.Now().UTC().AddDate(0, 0, 1)
	wantReset := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if free["resetAt"] != wantReset {
		t.Errorf("Free requests resetAt = %v, want next UTC midnight %v", free["resetAt"], wantReset)
	}
}

// TestOpenRouterUsage_FreeTierSkipsCredits pins the tier branch: free keys get
// the daily counter but no /api/v1/credits call, whose 402 on free accounts
// must not surface as an error row.
func TestOpenRouterUsage_FreeTierSkipsCredits(t *testing.T) {
	var creditsHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/key":
			_, _ = w.Write([]byte(`{"data":{"is_free_tier":true,"free_model_daily_requests":{"used":10,"limit":20}}}`))
		case "/api/v1/credits":
			creditsHits++
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	res, ok := fetchProviderUsage(context.Background(), "openrouter", map[string]any{
		"apiKey":  "sk-or-free",
		"baseUrl": srv.URL,
	})
	if !ok {
		t.Fatalf("fetchProviderUsage has no openrouter case — the live quota fetcher is missing")
	}
	if creditsHits != 0 {
		t.Errorf("/api/v1/credits hits = %d, want 0 on the free tier", creditsHits)
	}
	if _, ok := res.quotas["Credits"]; ok {
		t.Errorf("Credits row present on a free-tier key: %v", res.quotas["Credits"])
	}
	free, ok := res.quotas["Free requests"].(map[string]any)
	if !ok || free["used"] != float64(10) || free["total"] != float64(20) {
		t.Errorf("Free requests row = %v, want used 10 / total 20", free)
	}
}
