package chat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

func TestAntigravityTOSProbePreservesBodyWithoutParking(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"appeal at https://forms.gle/private-token","details":[{"reason":"TOS_VIOLATION","metadata":{"appeal_url":"https://forms.gle/private-token"}}]}}`))
	}))
	defer upstream.Close()
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	data := `{"apiKey":"token","accessToken":"token","projectId":"test-project","baseUrl":"` + upstream.URL + `"}`
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('ag-probe', 'antigravity', 'oauth', 'AG', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, data); err != nil {
		t.Fatal(err)
	}
	repo := db.NewRepo(database)
	h := NewChatHandler(repo)
	ctx := handlerutil.WithProbeContext(context.Background())
	recorder := NewFallbackAttemptRecorder()
	ctx = WithFallbackAttemptRecorder(ctx, recorder)
	err := h.handleAccountFallback(ctx, httptest.NewRecorder(), "antigravity", "gemini-3.7-flash-low", "", []byte(`{"model":"gemini-3.7-flash-low","messages":[{"role":"user","content":"hello"}]}`), false, false, "/v1/chat/completions")
	var ue *upstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusForbidden || !strings.Contains(string(ue.Body), "private-token") {
		t.Fatalf("probe did not retain upstream 403: %v", err)
	}
	if got := repo.GetConnectionAccountBanFailures("ag-probe"); got != 0 {
		t.Errorf("probe parked account: %d", got)
	}
	for _, attempt := range recorder.Snapshot() {
		if strings.Contains(attempt.Error, "private-token") {
			t.Errorf("probe attempt diagnostics leaked token: %q", attempt.Error)
		}
	}
	var leaks int
	if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE data LIKE '%private-token%'`).Scan(&leaks); err != nil {
		t.Fatal(err)
	}
	if leaks != 0 {
		t.Error("probe diagnostics leaked token")
	}
}

func TestAntigravityTOSComboBothClientLanes(t *testing.T) {
	for _, lane := range []struct {
		name, path, body string
		retry            bool
		triggers         string
	}{
		{"chat", "/v1/chat/completions", `{"model":"tos-combo","messages":[{"role":"user","content":"hello"}]}`, false, ""},
		{"messages", "/v1/messages", `{"model":"tos-combo","max_tokens":128,"messages":[{"role":"user","content":"hello"}]}`, false, ""},
		{"chat after bare 429", "/v1/chat/completions", `{"model":"tos-combo","messages":[{"role":"system","content":"test retry verdict"},{"role":"user","content":"hello"}]}`, true, ""},
		{"chat with 403 excluded", "/v1/chat/completions", `{"model":"tos-combo","messages":[{"role":"user","content":"hello"}]}`, false, "[429]"},
		{"messages with 403 excluded", "/v1/messages", `{"model":"tos-combo","max_tokens":128,"messages":[{"role":"user","content":"hello"}]}`, false, "[429]"},
	} {
		t.Run(lane.name, func(t *testing.T) {
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if hits.Add(1) == 1 && lane.retry {
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Resource exhausted","status":"RESOURCE_EXHAUSTED"}}`))
					return
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"status":"PERMISSION_DENIED","details":[{"reason":"TOS_VIOLATION","metadata":{"appeal_url":"https://forms.gle/private-token"}}]}}`))
			}))
			defer upstream.Close()
			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			clearSeededConns(t, database)
			data := `{"apiKey":"token","accessToken":"token","projectId":"test-project","baseUrl":"` + upstream.URL + `"}`
			if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES ('ag-combo', 'antigravity', 'oauth', 'AG', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, data); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, fallbackStatusCodes, createdAt, updatedAt) VALUES ('c-tos', 'tos-combo', 'llm', '["antigravity/gemini-3.7-flash-low"]', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, lane.triggers); err != nil {
				t.Fatal(err)
			}
			repo := db.NewRepo(database)
			h := NewChatHandler(repo)
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, lane.path, strings.NewReader(lane.body))
			if lane.path == "/v1/chat/completions" {
				h.HandleChatCompletions(w, req)
			} else {
				h.HandleMessages(w, req)
			}
			wantHits := int32(1)
			if lane.retry {
				wantHits++
			}
			if got := hits.Load(); got != wantHits {
				t.Fatalf("upstream hits = %d, want %d; status=%d body=%s", got, wantHits, w.Code, w.Body.String())
			}
			if w.Code != http.StatusForbidden {
				t.Errorf("status = %d, want 403; body=%s", w.Code, w.Body.String())
			}
			if got := repo.GetConnectionAccountBanFailures("ag-combo"); got != 1 {
				t.Errorf("ban failures = %d, want 1", got)
			}
			if strings.Contains(w.Body.String(), "private-token") {
				t.Error("response leaks appeal token")
			}
			var leaks int
			if err := database.QueryRow(`SELECT COUNT(*) FROM requestDetails WHERE data LIKE '%private-token%'`).Scan(&leaks); err != nil {
				t.Fatal(err)
			}
			if leaks != 0 {
				t.Errorf("requestDetails leaked token in %d rows", leaks)
			}
		})
	}
}
