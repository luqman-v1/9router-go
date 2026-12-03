package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
)

// upstreamJSON is the body a healthy connection answers with, so a fallback
// that reaches the last account can be asserted from the response status.
const upstreamJSON = `{"id":"resp-ok","choices":[{"message":{"content":"hello"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`

// failThenOK starts one upstream that answers with status, counts its hits,
// and one that answers 200. The pair is the smallest rotation that can prove
// a failure on the first account reached the second.
func failThenOK(t *testing.T, status int) (failURL string, failHits *atomic.Int32, okURL string, okHits *atomic.Int32) {
	t.Helper()
	failHits = &atomic.Int32{}
	okHits = &atomic.Int32{}

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(`{"error":{"message":"upstream refused","type":"upstream_error"}}`))
	}))
	t.Cleanup(failSrv.Close)

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(upstreamJSON))
	}))
	t.Cleanup(okSrv.Close)

	return failSrv.URL, failHits, okSrv.URL, okHits
}

// TestHandleAccountFallback_PinnedRetryableWalksRotation pins the report this
// fix exists for: a provider-node prefix resolves to one account, that account
// answers 429 (or 500), and the request must still reach the node's remaining
// accounts instead of ending on the pin.
func TestHandleAccountFallback_PinnedRetryableWalksRotation(t *testing.T) {
	tests := []struct {
		name   string
		status int
	}{
		{name: "429 rate limit", status: http.StatusTooManyRequests},
		{name: "500 upstream fault", status: http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			if _, err := database.Exec(`DELETE FROM providerConnections WHERE provider = 'deepseek'`); err != nil {
				t.Fatalf("clear seeded connections: %v", err)
			}

			failURL, failHits, okURL, okHits := failThenOK(t, tt.status)
			seedConnDB(t, database, "deepseek", "conn-pinned", "sk-pinned", failURL)
			seedConnDB(t, database, "deepseek", "conn-ok", "sk-ok", okURL)
			if _, err := database.Exec(`UPDATE providerConnections SET priority = 0 WHERE id = 'conn-pinned'`); err != nil {
				t.Fatalf("set pinned priority: %v", err)
			}
			if _, err := database.Exec(`UPDATE providerConnections SET priority = 1 WHERE id = 'conn-ok'`); err != nil {
				t.Fatalf("set fallback priority: %v", err)
			}

			handler := NewChatHandler(db.NewRepo(database))
			rec := httptest.NewRecorder()
			body := []byte(`{"model":"deepseek-chat","messages":[{"role":"user","content":"hello"}]}`)
			err := handler.handleAccountFallback(context.Background(), rec, "deepseek", "deepseek-chat", "conn-pinned", body, false, false, "/v1/chat/completions")
			if err != nil {
				t.Fatalf("pinned request should have been served by the next account, got error: %v", err)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: the pin must not end the turn", rec.Code)
			}
			if got := failHits.Load(); got != 1 {
				t.Errorf("pinned account hits = %d, want 1", got)
			}
			if got := okHits.Load(); got != 1 {
				t.Errorf("fallback account hits = %d, want 1: the rotation was not walked", got)
			}
		})
	}
}

// TestHandleAccountFallback_TransportFailureWalksRotation covers the other
// shape the report names as "upstream error": no HTTP answer at all. A refused
// connection says nothing about the next account, so the request must move on.
func TestHandleAccountFallback_TransportFailureWalksRotation(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE provider = 'deepseek'`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}

	okHits := &atomic.Int32{}
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(upstreamJSON))
	}))
	defer okSrv.Close()

	// Port 1 on loopback refuses immediately: a deterministic transport
	// failure with no upstream response behind it.
	seedConnDB(t, database, "deepseek", "conn-dead", "sk-dead", "http://127.0.0.1:1")
	seedConnDB(t, database, "deepseek", "conn-ok", "sk-ok", okSrv.URL)
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 0 WHERE id = 'conn-dead'`); err != nil {
		t.Fatalf("set dead priority: %v", err)
	}
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 1 WHERE id = 'conn-ok'`); err != nil {
		t.Fatalf("set live priority: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hello"}]}`))
	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: a transport failure must not end the turn (body: %s)", rec.Code, rec.Body.String())
	}
	if got := okHits.Load(); got != 1 {
		t.Errorf("healthy account hits = %d, want 1", got)
	}
}

// TestHandleAccountFallback_PinnedEgressRefusalFailsClosed pins the other half
// of the pinned contract: when the pinned account's assigned proxy pool cannot
// serve, the request must end there instead of walking to a healthy sibling.
// Nothing left the process on the pinned attempt, so a second account would
// send the request over an egress the operator did not choose.
func TestHandleAccountFallback_PinnedEgressRefusalFailsClosed(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE provider = 'deepseek'`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create proxyPools table: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		VALUES ('pool-inactive', 0, 'unknown', '{"name":"inactive","proxyUrl":"http://127.0.0.1:1"}', '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`); err != nil {
		t.Fatalf("insert inactive pool: %v", err)
	}

	siblingHits := &atomic.Int32{}
	sibling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		siblingHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(upstreamJSON))
	}))
	defer sibling.Close()

	seedConnDB(t, database, "deepseek", "conn-pinned", "sk-pinned", "https://api.deepseek.com")
	seedConnDB(t, database, "deepseek", "conn-sibling", "sk-sibling", sibling.URL)
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 0 WHERE id = 'conn-pinned'`); err != nil {
		t.Fatalf("set pinned priority: %v", err)
	}
	if _, err := database.Exec(`UPDATE providerConnections SET priority = 1 WHERE id = 'conn-sibling'`); err != nil {
		t.Fatalf("set sibling priority: %v", err)
	}
	if _, err := database.Exec(`UPDATE providerConnections
		SET data = json_set(data, '$.proxyPoolId', 'pool-inactive') WHERE id = 'conn-pinned'`); err != nil {
		t.Fatalf("bind pool to pinned connection: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	rec := httptest.NewRecorder()
	err := handler.handleAccountFallback(context.Background(), rec, "deepseek", "deepseek-chat", "conn-pinned",
		[]byte(`{"model":"deepseek-chat","messages":[{"role":"user","content":"hello"}]}`), false, false, "/v1/chat/completions")
	if err == nil {
		t.Fatal("expected the pinned egress refusal to fail the request closed")
	}
	if !isProxyEgressRefusal(err) {
		t.Errorf("error = %v, want the proxy-egress refusal", err)
	}
	if got := siblingHits.Load(); got != 0 {
		t.Errorf("healthy sibling hits = %d, want 0: the refusal must not walk to another egress", got)
	}
}
