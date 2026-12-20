package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// DIVERGENCE (this build): discovery lives in the refresh sweep, so the
// upstream pinned/no-fetch guarantees moved there. A pinned connection must
// make zero upstream calls during RefreshLiveCatalogs (upstream #782,
// d329f9f4): its published list is what the operator chose, and a live
// catalog adds nothing.

func TestRefreshLiveCatalogs_PinnedConnectionMakesZeroUpstreamCalls(t *testing.T) {
	resetLiveCatalog(t)
	liveCatalogKVSnapshotReset()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"models":[{"modelId":"auto"}]}`))
	}))
	defer srv.Close()
	prevURL := kiroCatalogBaseURL
	kiroCatalogBaseURL = srv.URL + "/%s"
	t.Cleanup(func() { kiroCatalogBaseURL = prevURL })

	h := seedLiveConn(t, "conn-kiro-pinned-refresh", "kiro",
		`{"accessToken":"ya29.pinned","providerSpecificData":{"enabledModels":["claude-sonnet-4.5"]}}`, srv.Client())

	refreshed, failed, skipped, _ := h.RefreshLiveCatalogs(context.Background(), "kiro")
	if calls.Load() != 0 {
		t.Fatalf("pinned connection hit the upstream %d times during refresh — pin skip is broken", calls.Load())
	}
	if refreshed != 0 || failed != 0 {
		t.Fatalf("refresh = (%d, %d), want (0, 0)", refreshed, failed)
	}
	if skipped != 1 {
		t.Fatalf("skipped = %d, want 1 (pinned connections are skipped, not attempted)", skipped)
	}
}
