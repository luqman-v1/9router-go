package executor

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// TestForwardCommandCodeGo_CLIWire pins the Command Code Go lane: the CLI
// /v1/generate endpoint, the bearer studio key, the 1.100.1 CLI identity
// headers, and the registry's static headers layered on top. The reference is
// cmdcode2api (internal/app/cc.go).
func TestForwardCommandCodeGo_CLIWire(t *testing.T) {
	type captured struct {
		path, auth, ua, version, env, project, taste, session, accept, contentType string
		body                                                                       []byte
	}
	var got captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = captured{
			path:        r.URL.Path,
			auth:        r.Header.Get("Authorization"),
			ua:          r.Header.Get("User-Agent"),
			version:     r.Header.Get("x-command-code-version"),
			env:         r.Header.Get("x-cli-environment"),
			project:     r.Header.Get("x-project-slug"),
			taste:       r.Header.Get("x-taste-learning"),
			session:     r.Header.Get("x-session-id"),
			accept:      r.Header.Get("Accept"),
			contentType: r.Header.Get("Content-Type"),
			body:        body,
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(commandcodeFrame(`{"type":"text-delta","text":"hi"}`) +
			commandcodeFrame(`{"type":"finish","finishReason":"stop"}`)))
	}))
	defer srv.Close()

	cfg := providers.ProviderConfig{
		BaseURL:    srv.URL + "/v1/generate",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"x-command-code-version": "1.100.1",
			"x-cli-environment":      "production",
		},
	}
	run := func() captured {
		got = captured{}
		req := &Request{
			Ctx:       context.Background(),
			Client:    srv.Client(),
			Config:    &cfg,
			Provider:  "commandcode-go",
			APIKey:    "user_testkey123",
			SessionID: "sess-fixed",
			Body:      []byte(`{"model":"deepseek/deepseek-v4-pro","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			IsStream:  true,
			StartTime: time.Now().Add(-time.Second),
		}
		rec := httptest.NewRecorder()
		if err := ForwardCommandCodeGo(rec, req); err != nil {
			t.Fatalf("ForwardCommandCodeGo error: %v", err)
		}
		if rec.Body.Len() == 0 {
			t.Error("no stream body relayed to the client")
		}
		return got
	}

	first := run()
	second := run()

	if first.path != "/v1/generate" {
		t.Errorf("path = %q, want /v1/generate", first.path)
	}
	if first.auth != "Bearer user_testkey123" {
		t.Errorf("authorization = %q, want Bearer user_testkey123", first.auth)
	}
	if first.ua != "cli" {
		t.Errorf("user-agent = %q, want cli", first.ua)
	}
	if first.version != commandCodeGoCLIVersion {
		t.Errorf("x-command-code-version = %q, want %q", first.version, commandCodeGoCLIVersion)
	}
	if first.env != "production" {
		t.Errorf("x-cli-environment = %q, want production", first.env)
	}
	if first.project == "" {
		t.Error("x-project-slug missing")
	}
	if first.taste != "false" {
		t.Errorf("x-taste-learning = %q, want false", first.taste)
	}
	if first.accept != "text/event-stream" {
		t.Errorf("accept = %q, want text/event-stream", first.accept)
	}
	if first.contentType != "application/json" {
		t.Errorf("content-type = %q, want application/json", first.contentType)
	}

	// The session identity is hashed into a UUID shared by the threadId in the
	// envelope and the x-session-id header, and it must be conversation-stable
	// (same session -> same id) or the upstream prompt cache never hits
	// (decolua/9router#5006).
	var envelope struct {
		ThreadID string `json:"threadId"`
	}
	if err := json.Unmarshal(first.body, &envelope); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if envelope.ThreadID == "" {
		t.Fatal("threadId missing from the envelope")
	}
	if first.session != envelope.ThreadID {
		t.Errorf("x-session-id = %q, want it to equal the envelope threadId %q", first.session, envelope.ThreadID)
	}
	if second.session != first.session {
		t.Errorf("x-session-id changed between requests (%q -> %q), want conversation-stable", first.session, second.session)
	}
}

// TestSetCommandCodeGoHeaders pins the header set directly: no session id
// means no x-session-id header at all (an empty header would look like a
// session to upstream).
func TestSetCommandCodeGoHeaders(t *testing.T) {
	t.Run("without session", func(t *testing.T) {
		h := http.Header{}
		setCommandCodeGoHeaders(h, "user_k", "")
		if _, ok := h["X-Session-Id"]; ok {
			t.Errorf("x-session-id present (%q) with no session, want it omitted", h.Get("x-session-id"))
		}
		if h.Get("Authorization") != "Bearer user_k" {
			t.Errorf("authorization = %q, want Bearer user_k", h.Get("Authorization"))
		}
	})

	t.Run("with session", func(t *testing.T) {
		h := http.Header{}
		setCommandCodeGoHeaders(h, "user_k", "thread-1")
		if h.Get("x-session-id") != "thread-1" {
			t.Errorf("x-session-id = %q, want thread-1", h.Get("x-session-id"))
		}
	})
}
