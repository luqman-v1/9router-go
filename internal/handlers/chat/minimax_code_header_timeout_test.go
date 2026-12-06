package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// delayedHeaderServer answers with headers only after delay, so a client whose
// ResponseHeaderTimeout is shorter than delay fails with a header timeout while
// a 2-minute transport bound is never reached.
func delayedHeaderServer(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"late"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestMinimaxCodeHeaderTimeoutOverride covers both MiniMax Code regions on the
// direct (poolless) path: with MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS below
// the upstream's header delay the request must fail at that bound rather than
// wait out the 2-minute transport bound, and the retimed client must be reused
// across requests instead of cloned per call.
func TestMinimaxCodeHeaderTimeoutOverride(t *testing.T) {
	for _, provider := range []string{"minimax-code", "minimax-code-global"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS", "150")
			srv := delayedHeaderServer(t, 3*time.Second)

			h := &ChatHandler{Client: &http.Client{
				Transport: &http.Transport{ResponseHeaderTimeout: 2 * time.Minute},
			}}
			connData := &ConnectionData{BaseURL: srv.URL}

			first, err := h.getClientForConnection(connData, provider)
			if err != nil {
				t.Fatalf("first getClientForConnection: %v", err)
			}
			second, err := h.getClientForConnection(connData, provider)
			if err != nil {
				t.Fatalf("second getClientForConnection: %v", err)
			}
			if first != second {
				t.Error("the retimed direct client was not reused across requests")
			}

			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			start := time.Now()
			_, err = first.Do(req)
			elapsed := time.Since(start)
			if err == nil {
				t.Fatal("request error = nil, want a response-header timeout")
			}
			if elapsed > time.Second {
				t.Errorf("elapsed = %v, want the request bounded by the 150ms override, not the 2m transport bound", elapsed)
			}
			if got := h.Client.Transport.(*http.Transport).ResponseHeaderTimeout; got != 2*time.Minute {
				t.Errorf("shared base transport mutated: %v", got)
			}
		})
	}
}

// TestMinimaxCodeHeaderTimeoutUnsetKeepsClient proves an unset override leaves
// every provider on the handler's own client, so pool reuse, auth and wire
// behaviour are exactly what they were before the override existed.
func TestMinimaxCodeHeaderTimeoutUnsetKeepsClient(t *testing.T) {
	t.Setenv("MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS", "")

	h := &ChatHandler{Client: &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 2 * time.Minute}}}
	for _, provider := range []string{"minimax-code", "minimax-code-global", "deepseek"} {
		client, err := h.getClientForConnection(&ConnectionData{BaseURL: "https://example.invalid"}, provider)
		if err != nil {
			t.Fatalf("%s: getClientForConnection: %v", provider, err)
		}
		if client != h.Client {
			t.Errorf("%s: client = %p, want the base client %p unchanged", provider, client, h.Client)
		}
	}
}

// TestProxyPoolClientSharedAcrossProviders proves the bounded pool keeps one
// entry per proxy URL for providers with no override: namespacing the cache per
// provider unconditionally would fragment it and lose keep-alive reuse.
func TestProxyPoolClientSharedAcrossProviders(t *testing.T) {
	t.Setenv("MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS", "")

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY, isActive INTEGER, testStatus TEXT, data TEXT, createdAt TEXT, updatedAt TEXT)`); err != nil {
		t.Fatalf("create proxyPools: %v", err)
	}
	data := `{"name":"p","urls":["http://proxy.invalid:8080"],"type":"http"}`
	if _, err := database.Exec(`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		VALUES ('pool-mmx', 1, 'unknown', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, data); err != nil {
		t.Fatalf("insert pool: %v", err)
	}

	h := &ChatHandler{Repo: db.NewRepo(database), Client: &http.Client{Transport: &http.Transport{}}}
	first, err := h.getClientForConnection(&ConnectionData{ProxyPoolID: "pool-mmx"}, "deepseek")
	if err != nil {
		t.Fatalf("deepseek: %v", err)
	}
	second, err := h.getClientForConnection(&ConnectionData{ProxyPoolID: "pool-mmx"}, "openai")
	if err != nil {
		t.Fatalf("openai: %v", err)
	}
	if first != second {
		t.Error("providers without an override did not share one pooled client per proxy URL")
	}
}
