//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/app"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers"
)

// Cross-turn tool-output deduplication, driven through the real router: a
// conversation whose history repeats an identical tool result must reach the
// upstream with the repeat replaced by a reference to the first copy, and the
// default (saver off) must forward the history untouched.

// dedupSaver boots the gateway with every other saver pinned off and only the
// dedup stage on, so the outbound body differs from the client's by the fold.
func dedupSaver(repo *db.Repo) *handlers.TokenSaverConfig {
	ts := app.ProvideTokenSaverConfig(repo, app.CLIParams{
		RTK: false, RTKSet: true,
		Caveman: false, CavemanSet: true,
		Ponytail: false, PonytailSet: true,
	})
	ts.SetDedup(true)
	return ts
}

// dedupUpstreamBody is a chat request whose history carries the same large
// build log twice — the shape an agent re-sends every turn after re-running a
// command.
func dedupUpstreamBody() map[string]any {
	var sb strings.Builder
	for i := range 60 {
		fmt.Fprintf(&sb, "build step %d completed with detailed diagnostic output line\n", i)
	}
	content := sb.String()
	return map[string]any{
		"model":  "deepseek/deepseek-chat",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "user", "content": "run the build twice"},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "call_1", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "name": "bash", "content": content},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "call_2", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "call_2", "name": "bash", "content": content},
		},
	}
}

// dedupToolContents pulls the tool-message contents out of an upstream body.
func dedupToolContents(t *testing.T, body []byte) []string {
	t.Helper()
	var decoded struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode upstream body %q: %v", truncate(body), err)
	}
	var contents []string
	for _, m := range decoded.Messages {
		if m.Role == "tool" {
			contents = append(contents, m.Content)
		}
	}
	if len(contents) != 2 {
		t.Fatalf("upstream body carried %d tool messages, want 2: %s", len(contents), truncate(body))
	}
	return contents
}

// The control: with the saver off the repeats are forwarded byte for byte, so
// the assertion in the saver case below can only be failing because of what
// the fold wrote.
func TestChatWithoutToolDedupForwardsRepeatsIntact(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Integration", upstream, "sk-upstream")

	res := env.Post(t, "/v1/chat/completions", dedupUpstreamBody())
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	sent := upstream.Last(t)
	if sent.Path != "/chat/completions" {
		t.Errorf("upstream path = %q, want /chat/completions", sent.Path)
	}
	contents := dedupToolContents(t, sent.Body)
	if contents[0] != contents[1] {
		t.Errorf("with the saver off both repeats must reach the upstream intact")
	}
	if strings.Contains(string(sent.Body), "duplicate tool output") {
		t.Errorf("no stub may appear with the saver off: %s", truncate(sent.Body))
	}
}

func TestChatWithToolDedupFoldsRepeats(t *testing.T) {
	env := newEnvWithTokenSaver(t, dedupSaver)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Integration", upstream, "sk-upstream")

	res := env.Post(t, "/v1/chat/completions", dedupUpstreamBody())
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	sent := upstream.Last(t)
	contents := dedupToolContents(t, sent.Body)
	if strings.Contains(contents[0], "duplicate tool output") {
		t.Errorf("the first occurrence must stay intact: %.120s", contents[0])
	}
	if !strings.Contains(contents[1], "duplicate tool output") ||
		!strings.Contains(contents[1], "sha256 ") {
		t.Errorf("the repeat was not replaced by a reference: %.160s", contents[1])
	}
	if len(contents[1]) >= len(contents[0])/2 {
		t.Errorf("the reference must be meaningfully smaller than the payload it replaces: %d vs %d",
			len(contents[1]), len(contents[0]))
	}
	// Message count and roles must survive the fold: the client and the
	// provider both validate the envelope.
	var decoded struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(sent.Body, &decoded); err != nil {
		t.Fatalf("decode upstream body: %v", err)
	}
	if len(decoded.Messages) != 5 {
		t.Errorf("upstream received %d messages, want the original 5", len(decoded.Messages))
	}
	if !strings.Contains(string(res.Body), "upstream reply") {
		t.Errorf("client must still receive the completion, got %s", truncate(res.Body))
	}
}
