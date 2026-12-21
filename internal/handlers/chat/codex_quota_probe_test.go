package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/codexquota"
	"9router/proxy/internal/models"
)

// The all-parked probe must not pay one live wham round trip per parked
// account on the request thread: the fetches fan out under one overall
// deadline, so N slow rows cost the bound, not N*latency — and a row the
// probe releases still unblocks the rotation.
func TestProbeCodexQuotaUnblocks_BoundedByOverallDeadline(t *testing.T) {
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer tok-conn-fast" {
			_, _ = w.Write([]byte(`{"rate_limit":{"limit_reached":false,"primary_window":{"used_percent":10},"secondary_window":{"used_percent":20}}}`))
			return
		}
		// A slow or unreachable wham endpoint: sleep past any sane probe bound.
		select {
		case <-time.After(10 * time.Second):
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte(`{"rate_limit":{"limit_reached":true,"primary_window":{"used_percent":100}}}`))
	}))
	t.Cleanup(srv.Close)
	prev := codexquota.UsageURL
	codexquota.UsageURL = srv.URL
	t.Cleanup(func() { codexquota.UsageURL = prev })

	conns := []*models.ProviderConnection{
		{ID: "conn-fast", Data: `{"apiKey":"tok-conn-fast"}`},
		{ID: "conn-slow-1", Data: `{"apiKey":"tok-conn-slow-1"}`},
		{ID: "conn-slow-2", Data: `{"apiKey":"tok-conn-slow-2"}`},
		{ID: "conn-slow-3", Data: `{"apiKey":"tok-conn-slow-3"}`},
	}
	for _, c := range conns {
		BlockCodexConnectionUntil(c.ID, time.Now().UTC().Add(time.Hour))
	}

	start := time.Now()
	released := probeCodexQuotaUnblocks(context.Background(), conns)
	elapsed := time.Since(start)

	if !released {
		t.Error("expected the released row to unblock the rotation")
	}
	// One overall bound, not one per row: three serial 10s fetches take 30s+.
	if elapsed > 5*time.Second {
		t.Errorf("probe took %v; it must run under one overall deadline, not one live fetch per parked row", elapsed)
	}
	if got := calls.Load(); got != 4 {
		t.Errorf("wham calls = %d, want 4 (one probe per parked row)", got)
	}
}
