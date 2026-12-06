package chat

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/models"
)

func TestCodexQuota_OutOfBandResetRecovery(t *testing.T) {
	t.Run("filterCodexQuotaExhausted probes and clears block when wham reports limit_reached false", func(t *testing.T) {
		ClearCodexQuotaCache()
		t.Cleanup(ClearCodexQuotaCache)

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = w.Write([]byte(`{"rate_limit":{"limit_reached":false,"primary_window":{"used_percent":0},"secondary_window":{"used_percent":5}}}`))
		}))
		defer srv.Close()
		withCodexUsageURL(t, srv.URL)

		BlockCodexConnectionUntil("conn-reset-ok", time.Now().UTC().Add(time.Hour))
		if !IsCodexConnectionExhausted("conn-reset-ok") {
			t.Fatal("precondition: expected connection to start blocked")
		}

		conns := []*models.ProviderConnection{{
			ID:       "conn-reset-ok",
			Provider: "codex",
			Data:     `{"accessToken":"tok-reset-ok"}`,
		}}
		got := filterCodexQuotaExhausted("codex", conns)
		if len(got) != 1 || got[0].ID != "conn-reset-ok" {
			t.Fatalf("filterCodexQuotaExhausted recovered %v, want [conn-reset-ok]", got)
		}
		if IsCodexConnectionExhausted("conn-reset-ok") {
			t.Fatal("expected IsCodexConnectionExhausted to become false after limit_reached=false refresh")
		}
		if calls.Load() != 1 {
			t.Fatalf("wham calls = %d, want 1", calls.Load())
		}
	})

	t.Run("filterCodexQuotaExhausted fails open on probe error and throttles repeat probes", func(t *testing.T) {
		ClearCodexQuotaCache()
		t.Cleanup(ClearCodexQuotaCache)

		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		withCodexUsageURL(t, srv.URL)

		BlockCodexConnectionUntil("conn-reset-fail", time.Now().UTC().Add(time.Hour))
		conns := []*models.ProviderConnection{{
			ID:       "conn-reset-fail",
			Provider: "codex",
			Data:     `{"accessToken":"tok-reset-fail"}`,
		}}

		got1 := filterCodexQuotaExhausted("codex", conns)
		got2 := filterCodexQuotaExhausted("codex", conns)
		if len(got1) != 1 || len(got2) != 1 {
			t.Fatalf("expected original slice kept on failed probe, got %d and %d", len(got1), len(got2))
		}
		if !IsCodexConnectionExhausted("conn-reset-fail") {
			t.Fatal("failed recovery probe must preserve existing block")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("wham calls = %d, want 1 (throttled within MinCodexQuotaRefreshInterval)", got)
		}
	})

	t.Run("explicit limit_reached true keeps stale block even with healthy window percentages", func(t *testing.T) {
		ClearCodexQuotaCache()
		t.Cleanup(ClearCodexQuotaCache)

		srv := withCodexUsageServer(t, `{"rate_limit":{"limit_reached":true,"primary_window":{"used_percent":0},"secondary_window":{"used_percent":10}}}`)
		BlockCodexConnectionUntil("conn-still-limited", time.Now().UTC().Add(time.Hour))

		if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-still-limited", "tok"); err != nil {
			t.Fatalf("RefreshCodexQuota() error = %v", err)
		}
		if !IsCodexConnectionExhausted("conn-still-limited") {
			t.Fatal("limit_reached=true must keep existing active block")
		}
	})

	t.Run("omitted limit_reached keeps active block while explicit false lifts it", func(t *testing.T) {
		ClearCodexQuotaCache()
		t.Cleanup(ClearCodexQuotaCache)

		srv := withCodexUsageServer(t, `{"rate_limit":{"primary_window":{"used_percent":0}}}`)
		BlockCodexConnectionUntil("conn-omitted-vs-false", time.Now().UTC().Add(time.Hour))

		if _, err := RefreshCodexQuota(t.Context(), srv.Client(), "conn-omitted-vs-false", "tok"); err != nil {
			t.Fatalf("RefreshCodexQuota(omitted) error = %v", err)
		}
		if !IsCodexConnectionExhausted("conn-omitted-vs-false") {
			t.Fatal("omitted limit_reached must preserve existing active block")
		}

		srv2 := withCodexUsageServer(t, `{"rate_limit":{"limit_reached":false,"primary_window":{"used_percent":0}}}`)
		expireCodexRefresh(t, "conn-omitted-vs-false")
		if _, err := RefreshCodexQuota(t.Context(), srv2.Client(), "conn-omitted-vs-false", "tok"); err != nil {
			t.Fatalf("RefreshCodexQuota(false) error = %v", err)
		}
		if IsCodexConnectionExhausted("conn-omitted-vs-false") {
			t.Fatal("explicit limit_reached=false must clear existing active block")
		}
	})
}
