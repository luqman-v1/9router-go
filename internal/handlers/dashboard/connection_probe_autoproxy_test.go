package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// seedProbePool inserts one active proxy pool the way the dashboard's create
// route does, so proxy resolution reads a realistic row.
func seedProbePool(t *testing.T, repo *db.Repo, id, proxyURL string) {
	t.Helper()
	data := `{"name":"` + id + `","proxyUrl":"` + proxyURL + `"}`
	if _, err := repo.RawDB().Exec(
		`INSERT INTO proxyPools (id, isActive, data, createdAt, updatedAt) VALUES (?, 1, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		id, data,
	); err != nil {
		t.Fatalf("seed pool %s: %v", id, err)
	}
}

// stubProbeDoWithClient replaces the probe HTTP call and records the client
// the probe context carried — that is where the resolved proxy lives.
func stubProbeDoWithClient(t *testing.T, fn func(client *http.Client) (int, []byte)) {
	t.Helper()
	orig := validateProbeDo
	validateProbeDo = func(ctx context.Context, _, _ string, _ map[string]string, _ []byte) (int, []byte, error) {
		client, _ := ctx.Value(probeClientKey{}).(*http.Client)
		status, body := fn(client)
		return status, body, nil
	}
	t.Cleanup(func() { validateProbeDo = orig })
}

func createProbeConnection(t *testing.T, repo *db.Repo, id, provider, data string) {
	t.Helper()
	if err := repo.CreateProviderConnectionFull(context.Background(), id, provider, "apikey", provider, nil, data); err != nil {
		t.Fatalf("create connection %s: %v", id, err)
	}
}

// A connection with no proxy of its own borrows one from the active standard
// pools when it is tested (9router-pro pro.5), so the probe proves the egress
// production traffic will use instead of the host's own IP.
func TestTestConnection_BorrowsActiveProxyPoolWhenConnectionHasNone(t *testing.T) {
	repo, cleanup := setupProbeTestDB(t)
	defer cleanup()

	// A stand-in proxy that answers the pre-check, so the borrow is proven
	// by the client the probe then dials with.
	standIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer standIn.Close()
	// Spelled out rather than read from the const so this file compiles
	// against a base tree without the feature: proxyPrecheckURLEnv in
	// connection_probe.go must keep the same literal.
	t.Setenv("PROXY_PRECHECK_URL", standIn.URL+"/generate_204")

	seedProbePool(t, repo, "pool-borrow", standIn.URL)
	createProbeConnection(t, repo, "conn-borrow", "openai", `{"apiKey":"sk-test"}`)

	var probeClient *http.Client
	stubProbeDoWithClient(t, func(client *http.Client) (int, []byte) {
		probeClient = client
		return http.StatusOK, nil
	})

	status, body := postTestConnection(t, repo, "conn-borrow")
	if status != http.StatusOK || body["valid"] != true {
		t.Fatalf("status/body = %d %v", status, body)
	}
	if body["error"] != nil {
		t.Errorf("unexpected error on a clean borrow: %v", body["error"])
	}
	if probeClient == nil {
		t.Fatal("probe ran with no proxy client: the active pool was not borrowed")
	}
	tr, ok := probeClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", probeClient.Transport)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://api.openai.com", nil)
	resolved, err := tr.Proxy(req)
	if err != nil {
		t.Fatalf("tr.Proxy error: %v", err)
	}
	if resolved == nil || resolved.String() != standIn.URL {
		t.Errorf("probe dialed %v, want the borrowed pool proxy %s", resolved, standIn.URL)
	}
}

// A borrowed proxy that fails its pre-check falls back to direct: the pool is
// a convenience for the test, never a binding on the connection, so a down
// pool must not mark the connection broken. The failure still rides along as
// a warning so the operator learns the probe left the host's own IP.
func TestTestConnection_BorrowedProxyPrecheckFailureFallsBackToDirect(t *testing.T) {
	repo, cleanup := setupProbeTestDB(t)
	defer cleanup()

	// Port 1 answers nothing on this host, so the pre-check fails fast
	// without the network.
	seedProbePool(t, repo, "pool-dead", "http://127.0.0.1:1")
	createProbeConnection(t, repo, "conn-borrow-dead", "openai", `{"apiKey":"sk-test"}`)

	var probeClient *http.Client
	stubProbeDoWithClient(t, func(client *http.Client) (int, []byte) {
		probeClient = client
		return http.StatusOK, nil
	})

	status, body := postTestConnection(t, repo, "conn-borrow-dead")
	if status != http.StatusOK || body["valid"] != true {
		t.Fatalf("status/body = %d %v (a dead borrowed pool must not fail the connection)", status, body)
	}
	if probeClient != nil {
		t.Error("probe kept the failed borrowed proxy client instead of falling back to direct")
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, "tested directly without a proxy") {
		t.Errorf("error = %q, want the direct-fallback warning", msg)
	}
}

// An explicitly configured proxy keeps its hard fail: the operator pinned
// that egress, so a dead one must surface rather than silently fall back.
func TestTestConnection_ExplicitProxyKeepsHardFail(t *testing.T) {
	repo, cleanup := setupProbeTestDB(t)
	defer cleanup()

	standIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer standIn.Close()
	// An active pool exists, so the explicit dead proxy must win over the
	// borrow a no-proxy connection would take.
	seedProbePool(t, repo, "pool-borrow", standIn.URL)
	createProbeConnection(t, repo, "conn-explicit", "openai",
		`{"apiKey":"sk-test","connectionProxyEnabled":true,"connectionProxyUrl":"http://127.0.0.1:1"}`)

	stubProbeDoWithClient(t, func(_ *http.Client) (int, []byte) {
		t.Error("the probe ran despite the explicit proxy failing its pre-check")
		return http.StatusOK, nil
	})

	status, body := postTestConnection(t, repo, "conn-explicit")
	if status != http.StatusOK || body["valid"] != false {
		t.Fatalf("status/body = %d %v, want the hard fail", status, body)
	}
	msg, _ := body["error"].(string)
	if !strings.Contains(msg, "Proxy test failed") {
		t.Errorf("error = %q, want the proxy pre-check failure", msg)
	}
}
