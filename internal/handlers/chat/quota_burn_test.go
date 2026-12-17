package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/quota"
)

// TestRefreshAntigravityQuotaFeedsBurnEstimator pins the observation tap
// (issue #2680): every parsed remainingPercentage is folded into the burn
// estimator, and a measurable drop between refreshes produces a rate.
func TestRefreshAntigravityQuotaFeedsBurnEstimator(t *testing.T) {
	prevAge := quota.MinSampleAge
	quota.MinSampleAge = 0
	t.Cleanup(func() { quota.MinSampleAge = prevAge })
	quota.Reset()
	t.Cleanup(quota.Reset)

	prevInterval := MinAntigravityQuotaRefreshInterval
	MinAntigravityQuotaRefreshInterval = 0
	t.Cleanup(func() { MinAntigravityQuotaRefreshInterval = prevInterval })

	resetTime := time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fraction := "1.0"
		if calls.Add(1) == 2 {
			fraction = "0.9" // 10pp drop between the two refreshes
		}
		_, _ = w.Write([]byte(`{"models":{"gemini-4-carbon":{"quotaInfo":{"remainingFraction":` +
			fraction + `,"resetTime":"` + resetTime + `"}}}}`))
	}))
	t.Cleanup(srv.Close)
	oldBase := antigravityQuotaBaseURL
	antigravityQuotaBaseURL = srv.URL
	t.Cleanup(func() { antigravityQuotaBaseURL = oldBase })

	ctx := context.Background()
	if _, err := RefreshAntigravityQuota(ctx, srv.Client(), "conn-burn", "tok", "proj"); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if rates := quota.RatesFor("conn-burn"); len(rates) != 0 {
		t.Errorf("rates after baseline-only refresh = %v, want none", rates)
	}
	if _, err := RefreshAntigravityQuota(ctx, srv.Client(), "conn-burn", "tok", "proj"); err != nil {
		t.Fatalf("second refresh: %v", err)
	}

	rates := quota.RatesFor("conn-burn")
	rate, ok := rates["gemini-4-carbon"]
	if !ok {
		t.Fatalf("no burn rate for gemini-4-carbon: %v", rates)
	}
	if rate.FractionPerHour <= 0 || rate.FractionPerHour > quota.MaxBurnFractionPerHour {
		t.Errorf("FractionPerHour = %v, want in (0, %v]", rate.FractionPerHour, quota.MaxBurnFractionPerHour)
	}
	wantReset, _ := time.Parse(time.RFC3339, resetTime)
	if !rate.ResetAt.Equal(wantReset) {
		t.Errorf("ResetAt = %v, want %v", rate.ResetAt, wantReset)
	}
}

// TestRefreshCodexQuotaFeedsBurnEstimator pins the codex observation tap:
// both cached windows (session + weekly) observe when the wham snapshot
// carries them.
func TestRefreshCodexQuotaFeedsBurnEstimator(t *testing.T) {
	prevAge := quota.MinSampleAge
	quota.MinSampleAge = 0
	t.Cleanup(func() { quota.MinSampleAge = prevAge })
	quota.Reset()
	t.Cleanup(quota.Reset)

	prevInterval := MinCodexQuotaRefreshInterval
	MinCodexQuotaRefreshInterval = 0
	t.Cleanup(func() { MinCodexQuotaRefreshInterval = prevInterval })

	reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second).Unix()
	payload := func(sessionUsed, weeklyUsed int) string {
		return `{"rate_limit":{"primary_window":{"used_percent":` + strconv.Itoa(sessionUsed) +
			`,"reset_at":` + strconv.FormatInt(reset, 10) + `},"secondary_window":{"used_percent":` +
			strconv.Itoa(weeklyUsed) + `,"reset_at":` + strconv.FormatInt(reset, 10) + `}}}`
	}

	srv := withCodexUsageServer(t, payload(10, 5))
	if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-cb", "tok"); err != nil {
		t.Fatalf("first refresh: %v", err)
	}

	srv2 := withCodexUsageServer(t, payload(20, 5))
	if _, err := RefreshCodexQuota(t.Context(), srv2.Client(), "conn-cb", "tok"); err != nil {
		t.Fatalf("second refresh: %v", err)
	}

	rates := quota.RatesFor("conn-cb")
	session, ok := rates["session"]
	if !ok {
		t.Fatalf("no session burn rate: %v", rates)
	}
	if session.FractionPerHour <= 0 {
		t.Errorf("session FractionPerHour = %v, want positive (10pp drop)", session.FractionPerHour)
	}
	if _, ok := rates["weekly"]; ok {
		t.Error("weekly had no drop between refreshes; a rate must not appear")
	}
}
