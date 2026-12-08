package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/providers"
)

// X-Mavis-Agent-Id defaults to "main" even when the connection config defines
// no StaticHeaders entry for it, so every MiniMax Code / mavis request always
// carries the agent id.
func TestMinimaxCodeHeadersAgentIdDefaultsToMain(t *testing.T) {
	req := &Request{
		Ctx:       t.Context(),
		Client:    &http.Client{Timeout: 10 * time.Second},
		Config:    &providers.ProviderConfig{BaseURL: "https://api.minimax.io", Format: "claude"},
		Provider:  "minimax-code",
		ModelName: "MiniMax-M2",
		APIKey:    "sk-test",
		Body:      []byte(`{"model":"MiniMax-M2","messages":[{"role":"user","content":"hi"}]}`),
		ConnData:  map[string]any{"authType": "oauth"},
	}
	h := minimaxCodeHeaders(req)
	if got := h["X-Mavis-Agent-Id"]; got != "main" {
		t.Errorf("X-Mavis-Agent-Id = %q, want %q", got, "main")
	}
}

// minimaxDelayedHeaderServer holds the response headers for delay, the shape
// of a MiniMax Code region that waits for generation before answering.
func minimaxDelayedHeaderServer(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_test","type":"message","role":"assistant","model":"MiniMax-M2","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestForwardMinimaxCodeResponseHeaderTimeout pins the per-region bound
// end to end: both regions honor MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS, an
// unusable value falls back to the shared FETCH_CONNECT_TIMEOUT_MS behaviour,
// and the base client's shared transport is never mutated (decolua/9router
// 3ae3a417d6). The sub-1m case is the one that fails without the fix: the
// shared 2-minute default would serve the request the override refuses.
func TestForwardMinimaxCodeResponseHeaderTimeout(t *testing.T) {
	RegisterAll()
	for _, provider := range []string{"minimax-code", "minimax-code-global"} {
		t.Run(provider, func(t *testing.T) {
			// Both regions must dispatch to this executor, or the bound below
			// never reaches the global lane.
			if Get(provider) == nil {
				t.Fatalf("no executor registered for %s", provider)
			}
			upstream := minimaxDelayedHeaderServer(t, 400*time.Millisecond)
			transport := constants.DefaultHTTPTransportConfig.NewTransport()
			baseClient := &http.Client{Transport: transport}
			newRequest := func() *Request {
				return &Request{
					Ctx:       t.Context(),
					Client:    baseClient,
					Config:    &providers.ProviderConfig{BaseURL: upstream.URL, Format: "claude"},
					Provider:  provider,
					ModelName: "MiniMax-M2",
					APIKey:    "sk-test",
					Body:      []byte(`{"model":"MiniMax-M2","messages":[{"role":"user","content":"hi"}]}`),
				}
			}

			t.Run("a wait longer than the delay serves the request", func(t *testing.T) {
				t.Setenv(constants.MinimaxCodeResponseHeaderTimeoutEnv, "30000")
				t.Setenv(constants.ResponseHeaderTimeoutEnv, "")
				rec := httptest.NewRecorder()
				if err := ForwardMinimaxCode(rec, newRequest()); err != nil {
					t.Fatalf("ForwardMinimaxCode: %v", err)
				}
				if rec.Code != http.StatusOK {
					t.Errorf("status = %d, want 200", rec.Code)
				}
			})

			t.Run("a wait shorter than the delay refuses the request", func(t *testing.T) {
				t.Setenv(constants.MinimaxCodeResponseHeaderTimeoutEnv, "50")
				t.Setenv(constants.ResponseHeaderTimeoutEnv, "")
				rec := httptest.NewRecorder()
				err := ForwardMinimaxCode(rec, newRequest())
				if err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
					t.Fatalf("ForwardMinimaxCode err = %v, want a response-header timeout", err)
				}
			})

			// Unset, invalid and non-positive all fall back to the shared
			// behaviour: with both variables unusable the lane keeps the
			// client's own 2-minute wait and serves the request.
			for _, raw := range []string{"", "not-a-number", "0", "-5"} {
				t.Run("unusable value "+raw+" falls back to the shared wait", func(t *testing.T) {
					t.Setenv(constants.MinimaxCodeResponseHeaderTimeoutEnv, raw)
					t.Setenv(constants.ResponseHeaderTimeoutEnv, "")
					rec := httptest.NewRecorder()
					if err := ForwardMinimaxCode(rec, newRequest()); err != nil {
						t.Fatalf("ForwardMinimaxCode: %v", err)
					}
					if rec.Code != http.StatusOK {
						t.Errorf("status = %d, want 200", rec.Code)
					}
				})
			}

			// The lane's wait must never reach the shared transport: every
			// other provider keeps the global bound.
			t.Run("the shared transport keeps its own bound", func(t *testing.T) {
				t.Setenv(constants.MinimaxCodeResponseHeaderTimeoutEnv, "50")
				t.Setenv(constants.ResponseHeaderTimeoutEnv, "")
				if got := transport.ResponseHeaderTimeout; got != constants.DefaultResponseHeaderTimeout {
					t.Errorf("shared ResponseHeaderTimeout = %v, want the default %v", got, constants.DefaultResponseHeaderTimeout)
				}
			})

			// Two turns reuse one derived client, so the lane keeps its
			// connection pool instead of cloning per request.
			t.Run("consecutive turns reuse the derived client", func(t *testing.T) {
				t.Setenv(constants.MinimaxCodeResponseHeaderTimeoutEnv, "30000")
				t.Setenv(constants.ResponseHeaderTimeoutEnv, "")
				first := minimaxCodeClient(newRequest())
				second := minimaxCodeClient(newRequest())
				if first != second {
					t.Error("consecutive turns derived separate clients, so the connection pool is not reused")
				}
				if first.Transport == transport {
					t.Error("the derived client reuses the shared transport")
				}
			})
		})
	}
}
