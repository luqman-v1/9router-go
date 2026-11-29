//go:build integration

package integration

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"9router/proxy/internal/app"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers"
)

// The two token-saver wiring defects, driven through the real router: the
// context-compaction stage that shipped without a switch, and the exact-match
// response cache that was reachable only through the semantic cache's switch.

// compactSaver boots the gateway with every saver pinned off and only the
// compaction stage on, so the outbound body differs from the client's by the
// fold alone.
func compactSaver(repo *db.Repo) *handlers.TokenSaverConfig {
	ts := app.ProvideTokenSaverConfig(repo, app.CLIParams{
		RTK: false, RTKSet: true,
		Caveman: false, CavemanSet: true,
		Ponytail: false, PonytailSet: true,
	})
	ts.SetCompact(true)
	return ts
}

// promptCacheOnlySaver boots the gateway with the exact-match response cache
// on and the semantic cache off — the combination that was unreachable
// before, and the whole point of its own switch.
func promptCacheOnlySaver(repo *db.Repo) *handlers.TokenSaverConfig {
	ts := app.ProvideTokenSaverConfig(repo, app.CLIParams{
		RTK: false, RTKSet: true,
		Caveman: false, CavemanSet: true,
		Ponytail: false, PonytailSet: true,
	})
	ts.SetPromptCache(true)
	return ts
}

// compactWindow is the declared context window of the custom model the
// compaction cases post to. Small on purpose: 85% of it is a body the test
// can build in memory, and a body that crosses it must fold.
const compactWindow = 8000

// addCompactConnection registers a provider node and connection serving a
// custom model whose declared window is compactWindow, plus the upstream that
// records what the gateway forwarded.
func addCompactConnection(t *testing.T, env *Env) *Upstream {
	t.Helper()
	upstream := env.NewUpstream(t, chatCompletionResponder())
	if _, err := env.Repo.CreateProviderNode("node-compact", "openai-compatible", "Compact Node",
		`{"prefix":"cmp","apiType":"openai-compatible"}`); err != nil {
		t.Fatalf("create provider node: %v", err)
	}
	priority := 1
	connData := fmt.Sprintf(`{"apiKey":"sk-compact","baseUrl":%q}`, upstream.URL+"/chat/completions")
	if err := env.Repo.CreateProviderConnectionFull(context.Background(), "conn-compact", "node-compact", "apikey", "Compact",
		&priority, connData); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	declared := fmt.Sprintf(`{"providerAlias":"node-compact","id":"small-window","type":"llm","name":"small-window","contextWindow":%d,"maxOutput":1024}`, compactWindow)
	if err := env.Repo.SetKV("customModels", "node-compact|small-window|llm", declared); err != nil {
		t.Fatalf("declare custom model: %v", err)
	}
	// Serving /v1/models is what registers a custom model's declared window
	// into the capability lookup the saver reads; without it the model routes
	// (the connection has a baseUrl) but resolves to no budget.
	if listed := env.Get(t, "/v1/models"); listed.Status != http.StatusOK {
		t.Fatalf("GET /v1/models = %d, want 200 (body: %s)", listed.Status, truncate(listed.Body))
	}
	return upstream
}

// compactUpstreamBody builds a conversation that outgrows the declared window:
// two large tool outputs sit behind the protected tail, so only the older one
// is eligible for the fold.
func compactUpstreamBody() map[string]any {
	var sb strings.Builder
	for range 700 {
		sb.WriteString("diagnostic line from the old build log, padded to be a real payload\n")
	}
	big := sb.String()
	return map[string]any{
		"model":  "cmp/small-window",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "user", "content": "run the build twice and compare"},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "c1", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": big},
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "c2", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": big},
			map[string]any{"role": "user", "content": "compare the two runs"},
		},
	}
}

// compactToolContents pulls the tool-message contents out of an upstream body.
func compactToolContents(t *testing.T, body []byte) []string {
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

// The control: with the saver off, the over-budget history is forwarded byte
// for byte, so the assertion in the saver case below can only be failing
// because of what the fold wrote.
func TestChatWithoutCompactForwardsAgedHistoryIntact(t *testing.T) {
	env := newEnv(t)
	upstream := addCompactConnection(t, env)

	res := env.Post(t, "/v1/chat/completions", compactUpstreamBody())
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	sent := upstream.Last(t)
	contents := compactToolContents(t, sent.Body)
	if strings.Contains(contents[0], "output compacted") {
		t.Errorf("no stub may appear with the saver off: %s", truncate(sent.Body))
	}
}

func TestChatWithCompactFoldsAgedHistory(t *testing.T) {
	env := newEnvWithTokenSaver(t, compactSaver)
	upstream := addCompactConnection(t, env)

	res := env.Post(t, "/v1/chat/completions", compactUpstreamBody())
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	sent := upstream.Last(t)
	contents := compactToolContents(t, sent.Body)
	if !strings.Contains(contents[0], "output compacted") {
		t.Errorf("the aged tool output must reach the upstream folded: %.200s", contents[0])
	}
	if contents[1] == contents[0] {
		t.Error("the protected tail must stay byte-for-byte what the client sent")
	}
	if strings.Contains(contents[1], "output compacted") {
		t.Errorf("the recent turn must never be folded: %.200s", contents[1])
	}
}

// The exact-match cache on its own switch: semantic off, prompt cache on. A
// byte-identical second request is answered from the cache without a second
// provider call, and a different request still reaches the upstream.
func TestExactPromptCacheServesRepeatWithoutSemanticCache(t *testing.T) {
	env := newEnvWithTokenSaver(t, promptCacheOnlySaver)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Integration", upstream, "sk-upstream")

	body := map[string]any{
		"model":  "deepseek/deepseek-chat",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "user", "content": "what is the capital of France?"},
		},
	}
	// Byte-identical requests: an exact-match cache keys on the wire bytes,
	// and re-marshaling a Go map per POST can reorder keys, so the body is
	// encoded once here and the same bytes go out every time.
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	first := env.Post(t, "/v1/chat/completions", encoded)
	if first.Status != http.StatusOK {
		t.Fatalf("first POST = %d, want 200 (body: %s)", first.Status, truncate(first.Body))
	}
	if first.Header.Get("X-Prompt-Cache") == "exact" {
		t.Error("the first request cannot be a cache hit")
	}

	second := env.Post(t, "/v1/chat/completions", encoded)
	if second.Status != http.StatusOK {
		t.Fatalf("second POST = %d, want 200 (body: %s)", second.Status, truncate(second.Body))
	}
	if got := second.Header.Get("X-Prompt-Cache"); got != "exact" {
		t.Errorf("X-Prompt-Cache = %q, want %q on the identical repeat", got, "exact")
	}
	if n := upstream.Count(); n != 1 {
		t.Errorf("upstream saw %d requests, want 1 — the identical repeat was not served from the cache", n)
	}

	changedEncoded, err := json.Marshal(map[string]any{
		"model":  "deepseek/deepseek-chat",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "user", "content": "what is the capital of Germany?"},
		},
	})
	if err != nil {
		t.Fatalf("marshal changed body: %v", err)
	}
	third := env.Post(t, "/v1/chat/completions", changedEncoded)
	if third.Status != http.StatusOK {
		t.Fatalf("third POST = %d, want 200 (body: %s)", third.Status, truncate(third.Body))
	}
	if got := third.Header.Get("X-Prompt-Cache"); got == "exact" {
		t.Error("a different request must not be served from the exact cache")
	}
	if n := upstream.Count(); n != 2 {
		t.Errorf("upstream saw %d requests, want 2 — the changed request never reached the provider", n)
	}
}

// The default control: both response caches off, an identical repeat costs a
// second provider call, and no cache marker rides on the response.
func TestNoResponseCacheByDefault(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Integration", upstream, "sk-upstream")

	body := map[string]any{
		"model":  "deepseek/deepseek-chat",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "user", "content": "ping"},
		},
	}
	for range 2 {
		res := env.Post(t, "/v1/chat/completions", body)
		if res.Status != http.StatusOK {
			t.Fatalf("POST = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
		}
		if got := res.Header.Get("X-Prompt-Cache"); got != "" {
			t.Errorf("X-Prompt-Cache = %q with both caches off, want empty", got)
		}
	}
	if n := upstream.Count(); n != 2 {
		t.Errorf("upstream saw %d requests, want 2 with caching off", n)
	}
}

// TestExactPromptCacheActivatesFromDashboardWithoutRestart is the review-round
// regression: the exact-cache switch has to take effect the moment the
// operator saves it, not on the next gateway restart. NewChatHandler builds
// the cache unconditionally now, so flipping the live flag through the
// dashboard's own settings path arms a cache the running process can already
// see. A cache built only when the flag was true at construction times fails
// this: the update lands on the shared TokenSaverConfig, but h.PromptCache is
// nil and the gate cannot fire until the process restarts.
func TestExactPromptCacheActivatesFromDashboardWithoutRestart(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-deepseek", "deepseek", "DeepSeek Integration", upstream, "sk-upstream")

	res := env.Put(t, "/api/settings", map[string]any{"promptCacheEnabled": true})
	if res.Status != http.StatusOK {
		t.Fatalf("PUT /api/settings = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	encoded, err := json.Marshal(map[string]any{
		"model":  "deepseek/deepseek-chat",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "user", "content": "toggle me on, then repeat me"},
		},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	first := env.Post(t, "/v1/chat/completions", encoded)
	if first.Status != http.StatusOK {
		t.Fatalf("first POST = %d, want 200 (body: %s)", first.Status, truncate(first.Body))
	}
	second := env.Post(t, "/v1/chat/completions", encoded)
	if second.Status != http.StatusOK {
		t.Fatalf("second POST = %d, want 200 (body: %s)", second.Status, truncate(second.Body))
	}
	if got := second.Header.Get("X-Prompt-Cache"); got != "exact" {
		t.Errorf("X-Prompt-Cache = %q, want %q — the switch flipped through the dashboard must arm the cache in the running process", got, "exact")
	}
	if n := upstream.Count(); n != 1 {
		t.Errorf("upstream saw %d requests, want 1 — the identical repeat was not served from the cache", n)
	}
}
