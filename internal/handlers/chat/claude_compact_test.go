package chat

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

// Upstream parity decolua/9router@ad5ba898: Claude Code marks a compaction
// turn (x-claude-code-compaction: auto|manual|reactive, request-class
// compaction) and names the model it wants the turn served by in
// x-9router-compact-model. The gateway re-routes ONLY the marked turn to that
// model, checks key access on BOTH models, and never forwards the header.

// seedCompactConn points a provider at a stand-in upstream so the test can see
// which model a turn actually reached.
func seedCompactConn(t *testing.T, database *sql.DB, id, provider, model, url string) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{
		"apiKey":  "***",
		"baseUrl": url,
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		(?, ?, 'apikey', ?, 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		id, provider, "Mock "+provider, string(data)); err != nil {
		t.Fatalf("seed %s connection: %v", id, err)
	}
	_ = model
}

func compactMarkedRequest(t *testing.T, database *sql.DB, target string, headers map[string]string) *http.Request {
	t.Helper()
	body := `{"model":"` + target + `","messages":[{"role":"user","content":"compact me"}],"max_tokens":100,"stream":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func TestClaudeCompactModel_MarksAndRoutesTheTurn(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	var normalHits, compactHits int32
	var gotCompactHeader, gotCompactModel string
	normal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&normalHits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r1","choices":[{"message":{"content":"normal"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer normal.Close()
	compact := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&compactHits, 1)
		gotCompactHeader = r.Header.Get("x-9router-compact-model")
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		gotCompactModel, _ = parsed["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r2","choices":[{"message":{"content":"compacted"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer compact.Close()

	seedCompactConn(t, database, "conn-normal", "deepseek", "deepseek-chat", normal.URL)
	seedCompactConn(t, database, "conn-compact", "groq", "llama-3.3-70b", compact.URL)

	repo := db.NewRepo(database)
	handler := NewChatHandler(repo)

	req := compactMarkedRequest(t, database, "deepseek/deepseek-chat", map[string]string{
		"x-claude-code-compaction":    "auto",
		"x-claude-code-request-class": "compaction",
		"x-9router-compact-model":     "groq/llama-3.3-70b",
	})
	rec := httptest.NewRecorder()
	handler.HandleMessages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := atomic.LoadInt32(&compactHits); got != 1 {
		t.Errorf("compact upstream reached %d time(s), want 1 — the marked compaction turn did not route to the configured compact model", got)
	}
	if got := atomic.LoadInt32(&normalHits); got != 0 {
		t.Errorf("the request's own model was reached %d time(s), want 0", got)
	}
	if gotCompactModel != "llama-3.3-70b" {
		t.Errorf("compact upstream saw model %q, want the compact target", gotCompactModel)
	}
	if gotCompactHeader != "" {
		t.Errorf("x-9router-compact-model reached the upstream: %q — the header is private to the gateway", gotCompactHeader)
	}
}

func TestClaudeCompactModel_AccessIsCheckedOnBothModels(t *testing.T) {
	tests := []struct {
		name      string
		allowlist []string
		wantCode  int
		wantMsg   string
	}{
		{
			name:      "original allowed but compact denied",
			allowlist: []string{"deepseek/deepseek-chat"},
			wantCode:  http.StatusForbidden,
			wantMsg:   `This API key is not allowed to use model "groq/llama-3.3-70b"`,
		},
		{
			name:      "compact allowed but original denied",
			allowlist: []string{"groq/llama-3.3-70b"},
			wantCode:  http.StatusForbidden,
			wantMsg:   `This API key is not allowed to use model "deepseek/deepseek-chat"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database, cleanup := setupChatTestDB(t)
			defer cleanup()
			if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS api_key_model_access (
				api_key_id TEXT NOT NULL, model TEXT NOT NULL, created_at TEXT NOT NULL,
				PRIMARY KEY (api_key_id, model))`); err != nil {
				t.Fatalf("create allowlist table: %v", err)
			}
			repo := db.NewRepo(database)
			if err := repo.SetAllowedModels("1", tt.allowlist); err != nil {
				t.Fatalf("set allowlist: %v", err)
			}
			handler := NewChatHandler(repo)

			req := compactMarkedRequest(t, database, "deepseek/deepseek-chat", map[string]string{
				"x-claude-code-compaction": "manual",
				"x-9router-compact-model":  "groq/llama-3.3-70b",
			})
			req = req.WithContext(context.WithValue(req.Context(), middleware.ApiKeyContextKey, &models.APIKey{ID: "1", Key: "***", IsActive: 1}))
			rec := httptest.NewRecorder()
			handler.HandleMessages(rec, req)

			if rec.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantCode, rec.Body.String())
			}
			var envelope struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("parse denial body: %v", err)
			}
			if envelope.Error.Message != tt.wantMsg {
				t.Errorf("message = %q, want %q", envelope.Error.Message, tt.wantMsg)
			}
		})
	}
}

func TestClaudeCompactModel_UnmarkedTurnsRouteUnchanged(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
	}{
		{
			name: "no compaction marker",
			headers: map[string]string{
				"x-9router-compact-model": "groq/llama-3.3-70b",
			},
		},
		{
			name: "an unknown marker",
			headers: map[string]string{
				"x-claude-code-compaction": "always",
				"x-9router-compact-model":  "groq/llama-3.3-70b",
			},
		},
		{
			name: "a marked turn whose request class is not compaction",
			headers: map[string]string{
				"x-claude-code-compaction":    "reactive",
				"x-claude-code-request-class": "summarize",
				"x-9router-compact-model":     "groq/llama-3.3-70b",
			},
		},
		{
			name: "an unusable compact model",
			headers: map[string]string{
				"x-claude-code-compaction": "auto",
				"x-9router-compact-model":  "groq/llama, other",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			database, cleanup := setupChatTestDB(t)
			defer cleanup()

			var normalHits, compactHits int32
			normal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&normalHits, 1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"r1","choices":[{"message":{"content":"normal"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
			}))
			defer normal.Close()
			compact := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&compactHits, 1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"r2","choices":[{"message":{"content":"compacted"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
			}))
			defer compact.Close()

			seedCompactConn(t, database, "conn-normal", "deepseek", "deepseek-chat", normal.URL)
			seedCompactConn(t, database, "conn-compact", "groq", "llama-3.3-70b", compact.URL)

			req := compactMarkedRequest(t, database, "deepseek/deepseek-chat", tt.headers)
			rec := httptest.NewRecorder()
			NewChatHandler(db.NewRepo(database)).HandleMessages(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			if got := atomic.LoadInt32(&compactHits); got != 0 {
				t.Errorf("an unconfigured or unmarked header still re-routed the turn (%d compact hits)", got)
			}
			if got := atomic.LoadInt32(&normalHits); got != 1 {
				t.Errorf("request's own model reached %d time(s), want 1", got)
			}
		})
	}
}

func TestClaudeCompactModel_OnlyMarkedTriggersOverride(t *testing.T) {
	tests := []struct {
		name string
		hdr  map[string]string
		want string
	}{
		{name: "auto", hdr: map[string]string{"x-claude-code-compaction": "auto"}, want: "groq/llama-3.3-70b"},
		{name: "manual", hdr: map[string]string{"x-claude-code-compaction": "manual"}, want: "groq/llama-3.3-70b"},
		{name: "reactive", hdr: map[string]string{"x-claude-code-compaction": "reactive"}, want: "groq/llama-3.3-70b"},
		{name: "request class compaction", hdr: map[string]string{"x-claude-code-compaction": "auto", "x-claude-code-request-class": "compaction"}, want: "groq/llama-3.3-70b"},
		{name: "no marker", hdr: map[string]string{}, want: ""},
		{name: "unknown marker", hdr: map[string]string{"x-claude-code-compaction": "always"}, want: ""},
		{name: "other request class", hdr: map[string]string{"x-claude-code-compaction": "auto", "x-claude-code-request-class": "tool"}, want: ""},
		{name: "empty model", hdr: map[string]string{"x-claude-code-compaction": "auto", "x-9router-compact-model": "  "}, want: ""},
		{name: "comma in model", hdr: map[string]string{"x-claude-code-compaction": "auto", "x-9router-compact-model": "a,b"}, want: ""},
		{name: "non printable model", hdr: map[string]string{"x-claude-code-compaction": "auto", "x-9router-compact-model": "bad\nmodel"}, want: ""},
		{name: "overlong model", hdr: map[string]string{"x-claude-code-compaction": "auto", "x-9router-compact-model": strings.Repeat("m", 513)}, want: ""},
		{name: "marker only model", hdr: map[string]string{"x-claude-code-compaction": "auto", "x-9router-compact-model": "[1m]"}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hdr := map[string]string{"x-9router-compact-model": "groq/llama-3.3-70b"}
			for k, v := range tt.hdr {
				hdr[k] = v
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			if got := claudeCompactModel(req); got != tt.want {
				t.Errorf("claudeCompactModel = %q, want %q", got, tt.want)
			}
		})
	}
}
