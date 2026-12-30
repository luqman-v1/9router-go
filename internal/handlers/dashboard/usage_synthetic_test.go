package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func stubSyntheticQuotas(t *testing.T, body string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/quotas" {
			http.NotFound(w, r)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	previous := syntheticQuotasURL
	syntheticQuotasURL = srv.URL + "/v2/quotas"
	t.Cleanup(func() { syntheticQuotasURL = previous })
	return srv
}

// TestFetchSyntheticUsage_RendersAllThreeWindows ports the live-probed
// /v2/quotas shape: the subscription and hourly search counts plus the weekly
// percentage pool (upstream gateway-quota-usage.test.js).
func TestFetchSyntheticUsage_RendersAllThreeWindows(t *testing.T) {
	var sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{
			"subscription": {"limit": 500, "requests": 0, "renewsAt": "2026-11-11T20:20:15.616Z"},
			"search": {"hourly": {"limit": 250, "requests": 0, "renewsAt": "2026-11-11T16:20:15.616Z"}},
			"planWeeklyLimit": {"nextRegenAt": "2026-11-11T18:29:44.000Z", "percentRemaining": 84.23147714285714, "nextRegenPercent": 2}
		}`))
	}))
	t.Cleanup(srv.Close)
	previous := syntheticQuotasURL
	syntheticQuotasURL = srv.URL + "/v2/quotas"
	t.Cleanup(func() { syntheticQuotasURL = previous })

	res := fetchSyntheticUsage(context.Background(), "syn_key_123")
	if res.message != "" {
		t.Fatalf("unexpected message: %s", res.message)
	}
	if res.plan != "Synthetic" {
		t.Errorf("plan = %q, want Synthetic", res.plan)
	}
	if sawAuth != "Bearer syn_key_123" {
		t.Errorf("Authorization = %q, want the bearer key", sawAuth)
	}
	if len(res.quotas) != 3 {
		t.Fatalf("quotas = %v, want three rows", res.quotas)
	}

	sub, ok := res.quotas["Requests"].(map[string]any)
	if !ok || sub["used"] != float64(0) || sub["total"] != float64(500) || sub["remainingPercentage"] != float64(100) {
		t.Errorf("subscription row = %v", sub)
	}
	if sub["resetAt"] != "2026-11-11T20:20:15Z" {
		t.Errorf("subscription resetAt = %v", sub["resetAt"])
	}

	hourly, ok := res.quotas["Search (hourly)"].(map[string]any)
	if !ok || hourly["used"] != float64(0) || hourly["total"] != float64(250) || hourly["remainingPercentage"] != float64(100) {
		t.Errorf("hourly search row = %v", hourly)
	}
	if hourly["resetAt"] != "2026-11-11T16:20:15Z" {
		t.Errorf("hourly resetAt = %v", hourly["resetAt"])
	}

	// percentRemaining is "how much is left": it maps straight to the bar and
	// its complement becomes used (84.23% left → 15.77 used of 100).
	weekly, ok := res.quotas["Weekly"].(map[string]any)
	if !ok {
		t.Fatalf("missing Weekly row: %v", res.quotas)
	}
	if weekly["used"] != 15.77 {
		t.Errorf("weekly used = %v, want 15.77", weekly["used"])
	}
	if weekly["total"] != float64(100) || weekly["remainingPercentage"] != 84.23147714285714 {
		t.Errorf("weekly row = %v, want total 100 at 84.23147714285714%% remaining", weekly)
	}
	if weekly["resetAt"] != "2026-11-11T18:29:44Z" {
		t.Errorf("weekly resetAt = %v", weekly["resetAt"])
	}
}

// TestFetchSyntheticUsage_CountsUsedAgainstLimit pins the clamping and the
// missing-weekly case.
func TestFetchSyntheticUsage_CountsUsedAgainstLimit(t *testing.T) {
	stubSyntheticQuotas(t, `{
		"subscription": {"limit": 500, "requests": 125, "renewsAt": "2026-11-11T20:20:15.616Z"},
		"search": {"hourly": {"limit": 250, "requests": 250, "renewsAt": "2026-11-11T16:20:15.616Z"}}
	}`, 0)

	res := fetchSyntheticUsage(context.Background(), "k")
	sub := res.quotas["Requests"].(map[string]any)
	if sub["used"] != float64(125) || sub["remainingPercentage"] != float64(75) {
		t.Errorf("subscription row = %v, want 125 used at 75%% remaining", sub)
	}
	hourly := res.quotas["Search (hourly)"].(map[string]any)
	if hourly["used"] != float64(250) || hourly["remainingPercentage"] != float64(0) {
		t.Errorf("hourly row = %v, want 250 used at 0%% remaining", hourly)
	}
	if _, ok := res.quotas["Weekly"]; ok {
		t.Errorf("weekly row present without planWeeklyLimit: %v", res.quotas)
	}
}

// TestFetchSyntheticUsage_SkipsZeroLimitBuckets keeps a 0/0 row off the page:
// a non-positive limit is not a quota.
func TestFetchSyntheticUsage_SkipsZeroLimitBuckets(t *testing.T) {
	stubSyntheticQuotas(t, `{"subscription": {"limit": 0, "requests": 0, "renewsAt": "2026-11-11T20:20:15.616Z"}}`, 0)

	res := fetchSyntheticUsage(context.Background(), "k")
	if len(res.quotas) != 0 {
		t.Errorf("quotas = %v, want none", res.quotas)
	}
	if res.message == "" {
		t.Error("expected the no-quota message")
	}
}

// TestFetchSyntheticUsage_ClampsOverLimit clamps requests above the limit.
func TestFetchSyntheticUsage_ClampsOverLimit(t *testing.T) {
	stubSyntheticQuotas(t, `{"subscription": {"limit": 100, "requests": 180}}`, 0)

	res := fetchSyntheticUsage(context.Background(), "k")
	sub := res.quotas["Requests"].(map[string]any)
	if sub["used"] != float64(100) || sub["remainingPercentage"] != float64(0) {
		t.Errorf("subscription row = %v, want clamped to 100 used at 0%% remaining", sub)
	}
}

// TestFetchSyntheticUsage_Messages pins the failure wording: a missing key, a
// 401 and a non-JSON body each answer with a message and no rows.
func TestFetchSyntheticUsage_Messages(t *testing.T) {
	missing := fetchSyntheticUsage(context.Background(), "  ")
	if missing.message == "" {
		t.Error("expected a message without an API key")
	}

	stubSyntheticQuotas(t, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	unauthorized := fetchSyntheticUsage(context.Background(), "bad")
	if unauthorized.message == "" {
		t.Error("expected the authentication-failed message on 401")
	}

	stubSyntheticQuotas(t, `<html>oops</html>`, 0)
	notJSON := fetchSyntheticUsage(context.Background(), "k")
	if notJSON.message == "" {
		t.Error("expected the not-JSON message")
	}
}

// TestSyntheticIsUsageEligible proves the provider joined the apikey quota
// dashboard (upstream USAGE_SUPPORTED_PROVIDERS/USAGE_APIKEY_PROVIDERS).
func TestSyntheticIsUsageEligible(t *testing.T) {
	if !strSliceContains(usageSupportedProviders, "synthetic") {
		t.Error("synthetic missing from usageSupportedProviders")
	}
	if !strSliceContains(usageApikeyProviders, "synthetic") {
		t.Error("synthetic missing from usageApikeyProviders")
	}
	if !isUsageEligibleConnection(testUsageConn("synthetic", "apikey")) {
		t.Error("synthetic connection should be usage eligible")
	}
}
