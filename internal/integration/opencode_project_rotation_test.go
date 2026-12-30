//go:build integration

package integration

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"9router/proxy/internal/proxy/executor"
)

// The gate accounts free quota per x-opencode-project as well as per session:
// when the installation project is spent, a fresh session alone is refused
// again (measured live 2026-12-24), while the same request shape on a fresh
// project answers 200. The spent-session replay must therefore rotate the
// project too, and the rotated project must stick for later requests on the
// fresh session instead of reverting to the spent installation project.
func TestOpenCodeFreeProjectRotatesOnUsageLimit(t *testing.T) {
	executor.ResetOpenCodeRetryCooldownForTesting()
	t.Cleanup(executor.ResetOpenCodeRetryCooldownForTesting)

	var mu sync.Mutex
	var projects []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		projects = append(projects, r.Header.Get("x-opencode-project"))
		attempt := len(projects)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if attempt == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Free usage limit reached. Free models work in OpenCode (https://opencode.ai)"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4-flash-free\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
			"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-v4-flash-free\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n" +
			"data: [DONE]\n\n"))
	}))
	t.Cleanup(up.Close)

	env := newEnv(t)
	addOpenCodeConnection(t, env, "conn-proj-rotate", up)

	body := map[string]any{
		"model":    "oc/deepseek-v4-flash-free",
		"stream":   false,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}
	res := env.Post(t, "/v1/chat/completions", body)
	if res.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200 after the project rotation replay; body: %s", res.Status, truncate(res.Body))
	}

	// A later request on the rotated session keeps the rotated project.
	res = env.Post(t, "/v1/chat/completions", body)
	if res.Status != http.StatusOK {
		t.Fatalf("second request status = %d, want 200; body: %s", res.Status, truncate(res.Body))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(projects) != 3 {
		t.Fatalf("upstream saw %d attempts, want 3 (initial refused, rotated replay, second request): %v", len(projects), projects)
	}
	if projects[0] == "" || projects[1] == "" {
		t.Fatalf("both attempts must carry an x-opencode-project, got %v", projects[:2])
	}
	if projects[1] == projects[0] {
		t.Errorf("the replay reused the spent project %q; rotation must mint a fresh one", projects[0])
	}
	if projects[2] != projects[1] {
		t.Errorf("second request project = %q, want the rotated %q to stick, not the spent %q", projects[2], projects[1], projects[0])
	}
}
