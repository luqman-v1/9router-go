package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
)

// Review blocker: the old resolver switch handled qoder-team alongside
// qoder and qoder-cn; the refresh rewrite must not drop it.
func TestRefreshLiveCatalogs_QoderTeamHasAResolver(t *testing.T) {
	resetLiveCatalog(t)

	if !hasLiveCatalogResolver("qoder-team") {
		t.Fatal("qoder-team must be recognized as a live-catalog provider")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()

	h := seedLiveConn(t, "conn-qoder-team", "qoder-team", `{"accessToken":"qoder-team-tok","providerSpecificData":{"userId":"q-uid"}}`, srv.Client())
	// The fetcher itself must exist for the provider — a nil fetcher would
	// also surface as failed=1 below, hiding the regression.
	var connData shared.ConnectionData
	_ = json.Unmarshal([]byte(`{"accessToken":"qoder-team-tok","providerSpecificData":{"userId":"q-uid"}}`), &connData)
	if h.liveCatalogFetcher(&models.ProviderConnection{ID: "conn-qoder-team", Provider: "qoder-team", IsActive: 1}, &connData, "qoder-team") == nil {
		t.Fatal("qoder-team has no live-catalog fetcher")
	}
	refreshed, failed, skipped, _ := h.RefreshLiveCatalogs(context.Background(), "qoder-team")
	if skipped != 0 {
		t.Fatalf("qoder-team skipped by the refresh sweep — resolver lost")
	}
	// The fake feed is not a real qoder COSY endpoint, so the fetch fails
	// (failed=1); the point of the test is that the connection is attempted,
	// not skipped.
	if refreshed != 0 || failed != 1 {
		t.Fatalf("refresh = (%d, %d), want (0, 1) — attempted but upstream rejected", refreshed, failed)
	}
}

// A persisted record stamped with a different provider (the connection's
// provider was edited between refreshes) must not be served.
func TestLoadPersistedLiveCatalog_RejectsForeignProvider(t *testing.T) {
	resetLiveCatalog(t)

	h := seedLiveConn(t, "conn-edited", "after-edit", `{"apiKey":"sk-x"}`, nil)
	conn := &models.ProviderConnection{ID: "conn-edited", Provider: "after-edit", IsActive: 1}
	connData := &shared.ConnectionData{APIKey: "sk-x"}
	h.persistLiveCatalog("before-edit", "conn-edited", conn, connData, []LiveModel{{ID: "stale-model"}})

	if got := h.loadPersistedLiveCatalog("before-edit", "conn-edited", conn, connData); len(got) != 1 {
		t.Fatalf("matching provider must read the record, got %d models", len(got))
	}
	if got := h.loadPersistedLiveCatalog("after-edit", "conn-edited", conn, connData); len(got) != 0 {
		t.Fatalf("stale record from the previous provider must be ignored, got %d models", len(got))
	}
}
