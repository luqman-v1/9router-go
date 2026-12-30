package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// TestForwardFreebuff_WireShapeMatchesCLI pins the whole request the lane
// puts on the wire, so a future change that stops looking like the shipped
// CLI is caught by one assertion rather than by an upstream ban.
func TestForwardFreebuff_WireShapeMatchesCLI(t *testing.T) {
	type capture struct {
		path    string
		method  string
		headers http.Header
		body    string
	}
	var seen []capture

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen = append(seen, capture{path: r.URL.Path, method: r.Method, headers: r.Header.Clone(), body: string(raw)})
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == freebuffCatalogPath:
			_, _ = w.Write([]byte("{\"rows\":[{\"key\":\"deepseek/deepseek-v4-flash\",\"handle\":\"base3-free-from-catalog\"}]}"))
		case r.URL.Path == freebuffAdmissionPath:
			_, _ = w.Write([]byte("{\"status\":\"active\",\"instanceId\":\"cli:inst-1\",\"expiresAt\":\"2030-01-01T00:00:00Z\"}"))
		case r.URL.Path == freebuffRunPath:
			if strings.Contains(string(raw), "\"START\"") {
				_, _ = w.Write([]byte("{\"runId\":\"run-1\"}"))
			} else {
				w.WriteHeader(http.StatusOK)
			}
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_, _ = w.Write([]byte("{\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	req := &Request{
		Ctx:    context.Background(),
		Client: srv.Client(),
		Config: &providers.ProviderConfig{
			BaseURL: srv.URL + "/api/v1/chat/completions",
			StaticHeaders: map[string]string{
				"User-Agent": providers.FreebuffChatUserAgent,
			},
		},
		APIKey: "tok",
		Body:   []byte("{\"model\":\"deepseek/deepseek-v4-flash\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"tools\":[{\"type\":\"function\",\"function\":{\"name\":\"bash\"}}]}"),
	}
	rec := httptest.NewRecorder()
	if err := ForwardFreebuff(rec, req); err != nil {
		t.Fatalf("ForwardFreebuff: %v", err)
	}

	var chat *capture
	var agentRun *capture
	var admission *capture
	for i := range seen {
		switch {
		case strings.HasSuffix(seen[i].path, "/chat/completions"):
			chat = &seen[i]
		case seen[i].path == freebuffRunPath && strings.Contains(seen[i].body, "\"START\""):
			agentRun = &seen[i]
		case seen[i].path == freebuffAdmissionPath:
			admission = &seen[i]
		}
	}
	if chat == nil {
		t.Fatal("no chat request was made")
	}
	if agentRun == nil {
		t.Fatal("no agent-run start was made")
	}
	if admission == nil {
		t.Fatal("no admission was made")
	}

	// The chat request carries the CLI's identity headers.
	if got := chat.headers.Get(freebuffClientHeader); got != "cli" {
		t.Errorf("%s = %q, want cli", freebuffClientHeader, got)
	}
	if got := chat.headers.Get(freebuffClientVersionHeader); got != "0.2.38" {
		t.Errorf("%s = %q, want 0.2.38", freebuffClientVersionHeader, got)
	}
	if got := chat.headers.Get(freebuffEnvHeader); !strings.HasPrefix(got, "v1;") {
		t.Errorf("%s = %q, want a v1 fingerprint", freebuffEnvHeader, got)
	}
	if got := chat.headers.Get("User-Agent"); got != providers.FreebuffChatUserAgent {
		t.Errorf("User-Agent = %q, want %q", got, providers.FreebuffChatUserAgent)
	}
	if got := chat.headers.Get("x-freebuff-sse-gzip-recovery"); got != "1" {
		t.Errorf("x-freebuff-sse-gzip-recovery = %q, want 1", got)
	}

	// The admission carries the same identity headers.
	if got := admission.headers.Get(freebuffClientHeader); got != "cli" {
		t.Errorf("admission %s = %q, want cli", freebuffClientHeader, got)
	}

	// The agent id comes from the catalog.
	if !strings.Contains(agentRun.body, "base3-free-from-catalog") {
		t.Errorf("agent run did not use the catalog handle: %s", agentRun.body)
	}

	// The metadata is nested the way the CLI nests it.
	if strings.Contains(chat.body, "\"codebuff_metadata\":\"") {
		t.Error("codebuff_metadata must not sit at the body root")
	}
	if !strings.Contains(chat.body, "\"codebuff\":{\"codebuff_metadata\":{") {
		t.Errorf("body is missing the nested codebuff.codebuff_metadata: %s", chat.body)
	}
	if !strings.Contains(chat.body, "\"freebuff_instance_id\":\"cli:inst-1\"") {
		t.Errorf("body is missing freebuff_instance_id: %s", chat.body)
	}
	if !strings.Contains(chat.body, "\"surface\":\"cli\"") {
		t.Errorf("body is missing surface: %s", chat.body)
	}
	if !strings.Contains(chat.body, "\"allow_fallbacks\":false") {
		t.Errorf("body is missing the provider block: %s", chat.body)
	}
	if !strings.Contains(chat.body, "\"cost_mode\":\"free\"") {
		t.Errorf("body is missing cost_mode: %s", chat.body)
	}
	if !strings.Contains(chat.body, "\"freebuff_client_env\":\"v1;") {
		t.Errorf("body is missing freebuff_client_env: %s", chat.body)
	}
}
