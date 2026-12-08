package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/db"
)

// A combo member can fail with a gateway fault (502/503/504) while a sibling
// member on the SAME provider and connection is healthy. That fault names the
// endpoint that answered, not the credential in front of it, so the account
// must stay in rotation for the rest of the pass. Before this regression test
// the failing member parked the account and added the connection to the
// pass-wide exclude set, so every later member was skipped and the client got
// the first member's 503 even though the next model would have served.
func TestComboFallback_GatewayFaultKeepsSiblingModelInRotation(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		model, _ := req["model"].(string)

		mu.Lock()
		calls[model]++
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if model == "gpt-4o" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"this model endpoint is down"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"sibling answered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("clear connections: %v", err)
	}
	if _, err := database.Exec(`DELETE FROM combos`); err != nil {
		t.Fatalf("clear combos: %v", err)
	}

	data, _ := json.Marshal(map[string]any{"apiKey": "sk-mock", "baseUrl": upstream.URL})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('conn-shared', 'openai', 'apikey', 'shared', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(data)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	models, _ := json.Marshal([]string{"openai/gpt-4o", "openai/gpt-4o-mini", "openai/gpt-5"})
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES ('c-gateway', 'gateway-fault-combo', 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(models)); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	repo := db.NewRepo(database)
	_ = repo.SetComboStrategy("gateway-fault-combo", db.ComboStrategy{Strategy: "fallback"})
	h := NewChatHandler(repo)

	req := httptest.NewRequest(http.MethodPost, "/chat/completions",
		strings.NewReader(`{"model":"gateway-fault-combo","messages":[{"role":"user","content":"hi"}],"stream":false}`))
	rec := httptest.NewRecorder()
	h.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("combo answered %d instead of rotating to the healthy sibling: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "sibling answered") {
		t.Fatalf("expected the sibling model's answer, got: %s", rec.Body.String())
	}

	mu.Lock()
	siblingCalls := calls["gpt-4o-mini"]
	mu.Unlock()
	if siblingCalls == 0 {
		t.Fatal("the sibling model was never called")
	}

	// The failing model is still parked: failover must not turn the model
	// cooldown off, only the account-wide park that starved its siblings.
	locked, err := repo.IsConnectionModelLocked(t.Context(), "conn-shared", "gpt-4o")
	if err != nil {
		t.Fatalf("IsConnectionModelLocked: %v", err)
	}
	if !locked {
		t.Error("the failing model was not parked after a gateway fault")
	}

	var raw string
	if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = 'conn-shared'`).Scan(&raw); err != nil {
		t.Fatalf("read connection: %v", err)
	}
	if _, parked := db.ConnectionCooldownUntil(raw); parked {
		t.Error("a gateway fault on one model parked the whole account; sibling models would be starved")
	}
}

// The predicate is deliberately narrow: only a non-local 502/503/504 that is
// not a classified pre-output empty-content fault frees the account for the
// rest of the pass. Everything else keeps the pass-scoped exclusion it had.
func TestIsComboGatewayFault(t *testing.T) {
	tests := []struct {
		name string
		ue   *upstreamError
		want bool
	}{
		{"nil", nil, false},
		{"502", &upstreamError{StatusCode: http.StatusBadGateway}, true},
		{"503", &upstreamError{StatusCode: http.StatusServiceUnavailable}, true},
		{"504", &upstreamError{StatusCode: http.StatusGatewayTimeout}, true},
		{"501 is not transient", &upstreamError{StatusCode: http.StatusNotImplemented}, false},
		{"429 is account scoped", &upstreamError{StatusCode: http.StatusTooManyRequests}, false},
		{"local refusal", &upstreamError{StatusCode: http.StatusServiceUnavailable, Local: true}, false},
		{"classified empty content", &upstreamError{
			StatusCode: http.StatusBadGateway,
			Body:       []byte(`{"error":{"code":"empty_content"}}`),
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isComboGatewayFault(tt.ue); got != tt.want {
				t.Fatalf("isComboGatewayFault(%+v) = %v, want %v", tt.ue, got, tt.want)
			}
		})
	}
}
