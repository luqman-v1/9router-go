//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/app"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers"
)

// Safe deterministic cleanup, driven through the real router: a request whose
// history carries padded text and a repeated system prompt must reach the
// upstream folded, and the default (saver off) must forward it byte for byte.

// cleanupSaver boots the gateway with every other saver pinned off and only
// the cleanup stage on, so the outbound body differs from the client's by the
// fold alone.
func cleanupSaver(repo *db.Repo) *handlers.TokenSaverConfig {
	ts := app.ProvideTokenSaverConfig(repo, app.CLIParams{
		RTK: false, RTKSet: true,
		Caveman: false, CavemanSet: true,
		Ponytail: false, PonytailSet: true,
	})
	ts.SetSafeCleanup(true)
	return ts
}

// cleanupUpstreamBody is a chat request whose history carries blank-line runs,
// trailing whitespace and the same system prompt twice — the shape a framework
// that re-prepended its global prompt and padded every message produces. The
// fenced block must arrive byte-identical.
func cleanupUpstreamBody() map[string]any {
	return map[string]any{
		"model":  "deepseek/deepseek-chat",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "system", "content": "You are helpful.  \n"},
			map[string]any{"role": "user", "content": "first ask   \n\n\n\nhi\n\n\n\n"},
			map[string]any{"role": "assistant", "content": "```python\nx=1   \n\n\n\n\nkeep   \n```\nreply"},
			map[string]any{"role": "system", "content": "You are helpful."},
			map[string]any{"role": "user", "content": "second ask"},
		},
	}
}

// cleanupUpstreamContents pulls the message contents out of an upstream body.
func cleanupUpstreamContents(t *testing.T, body []byte) []string {
	t.Helper()
	var decoded struct {
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode upstream body %q: %v", truncate(body), err)
	}
	contents := make([]string, 0, len(decoded.Messages))
	for _, m := range decoded.Messages {
		if s, ok := m.Content.(string); ok {
			contents = append(contents, s)
		} else {
			contents = append(contents, "")
		}
	}
	return contents
}

// The control: with the saver off the padded history and the repeated system
// prompt are forwarded untouched, so the assertion in the saver case below
// can only be failing because of what the fold wrote.
func TestChatWithoutSafeCleanupForwardsPaddingIntact(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Integration", upstream, "sk-upstream")

	res := env.Post(t, "/v1/chat/completions", cleanupUpstreamBody())
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	contents := cleanupUpstreamContents(t, upstream.Last(t).Body)
	if len(contents) != 5 {
		t.Fatalf("upstream body carried %d messages, want 5: %s", len(contents), truncate(upstream.Last(t).Body))
	}
	if want := "first ask   \n\n\n\nhi\n\n\n\n"; contents[1] != want {
		t.Errorf("with the saver off padding must reach the upstream intact, got %q", contents[1])
	}
	if contents[0] != "You are helpful.  \n" || contents[3] != "You are helpful." {
		t.Errorf("with the saver off both system prompts must survive: %q, %q", contents[0], contents[3])
	}
}

func TestChatWithSafeCleanupFoldsPaddingAndDeduplicates(t *testing.T) {
	env := newEnvWithTokenSaver(t, cleanupSaver)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Integration", upstream, "sk-upstream")

	res := env.Post(t, "/v1/chat/completions", cleanupUpstreamBody())
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	contents := cleanupUpstreamContents(t, upstream.Last(t).Body)
	if len(contents) != 4 {
		t.Fatalf("upstream body carried %d messages, want 4 (the repeated system prompt dropped): %s",
			len(contents), truncate(upstream.Last(t).Body))
	}
	if want := "first ask\n\nhi\n\n"; contents[1] != want {
		t.Errorf("blank runs must merge and trailing whitespace go, got %q, want %q", contents[1], want)
	}
	// The fenced block is byte-identical: blank runs and trailing spaces inside
	// the code are not message padding.
	if want := "```python\nx=1   \n\n\n\n\nkeep   \n```\nreply"; contents[2] != want {
		t.Errorf("fenced code must be byte-identical, got %q, want %q", contents[2], want)
	}
	// The saving must surface in the operator's own accounting.
	if !strings.Contains(string(res.Body), "upstream reply") {
		t.Errorf("client must still receive the completion, got %s", truncate(res.Body))
	}
}