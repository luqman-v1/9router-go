//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// Issue #2789: agent clients stop after the first response because tool calls
// "never reach the client" through a model combo, reportedly on both the
// OpenAI and Claude lanes. This probe drives both lanes against a combo whose
// only member is an OpenAI-compatible upstream that answers with tool_calls.
// It names the lane and the exact response shape, so a red proves WHERE the
// calls drop.
func toolCallCompletionResponder() http.HandlerFunc {
	body := `{"id":"chatcmpl-probe","object":"chat.completion","created":1791132819,"model":"fake-model",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"list_files","arguments":"{\"path\":\".\"}"}}]},"finish_reason":"tool_calls"}],` +
		`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}
}

func TestProbe2789_ToolCallsThroughCombo(t *testing.T) {
	env := newEnv(t)
	up := env.NewUpstream(t, toolCallCompletionResponder())
	env.AddConnection(t, "conn-a", "deepseek", "Probe Account", up, "sk-probe")
	env.AddCombo(t, "combo-probe", "probe-combo", []string{"deepseek/fake-model"})

	t.Run("openai lane", func(t *testing.T) {
		res := env.Post(t, "/v1/chat/completions", map[string]any{
			"model":  "probe-combo",
			"stream": false,
			"messages": []map[string]any{
				{"role": "user", "content": "list the files"},
			},
		})
		if res.Status != http.StatusOK {
			t.Fatalf("status = %d, body: %s", res.Status, truncate(res.Body))
		}
		var out struct {
			Choices []struct {
				Message struct {
					ToolCalls []json.RawMessage `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(res.Body, &out); err != nil {
			t.Fatalf("decode: %v; body: %s", err, truncate(res.Body))
		}
		if len(out.Choices) == 0 || len(out.Choices[0].Message.ToolCalls) == 0 {
			t.Fatalf("openai lane: tool_calls missing from the combo response: %s", truncate(res.Body))
		}
	})

	t.Run("claude lane", func(t *testing.T) {
		res := env.Post(t, "/v1/messages", map[string]any{
			"model":      "probe-combo",
			"max_tokens": 256,
			"messages": []map[string]any{
				{"role": "user", "content": "list the files"},
			},
			"tools": []map[string]any{
				{"name": "list_files", "description": "List files in a path", "input_schema": map[string]any{
					"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}},
				}},
			},
		})
		if res.Status != http.StatusOK {
			t.Fatalf("status = %d, body: %s", res.Status, truncate(res.Body))
		}
		body := string(res.Body)
		if !strings.Contains(body, `"type":"tool_use"`) {
			t.Fatalf("claude lane: tool_use block missing from the combo response: %s", body)
		}
		if !strings.Contains(body, "list_files") {
			t.Fatalf("claude lane: tool name lost in translation: %s", body)
		}
	})
}
