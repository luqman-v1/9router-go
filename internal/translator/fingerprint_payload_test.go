package translator

import (
	"bytes"
	json "encoding/json/v2"
	"strings"
	"testing"
)

func TestRestoreToolNamesInPayload_JSONContainingDataPrefix(t *testing.T) {
	toolMap := map[string]string{
		"run_command": "terminal",
		"bash":        "Bash",
	}

	t.Run("OpenAI JSON with data URI restores tool_calls", func(t *testing.T) {
		body := []byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"data:image/png;base64,iVBORw0KGgo=","tool_calls":[{"id":"call_1","type":"function","function":{"name":"run_command","arguments":"{}"}}]}}]}`)
		got := RestoreToolNamesInPayload(body, toolMap)

		var parsed struct {
			Choices []struct {
				Message struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Function struct {
							Name string `json:"name"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(got, &parsed); err != nil {
			t.Fatalf("unmarshal restored body: %v\nbody: %s", err, got)
		}
		if len(parsed.Choices) != 1 || len(parsed.Choices[0].Message.ToolCalls) != 1 {
			t.Fatalf("unexpected choices shape: %s", got)
		}
		if name := parsed.Choices[0].Message.ToolCalls[0].Function.Name; name != "terminal" {
			t.Fatalf("tool name = %q, want %q (body: %s)", name, "terminal", got)
		}
		if parsed.Choices[0].Message.Content != "data:image/png;base64,iVBORw0KGgo=" {
			t.Fatalf("content corrupted: %q", parsed.Choices[0].Message.Content)
		}
	})

	t.Run("Claude pretty-printed JSON with data substring restores tool_use", func(t *testing.T) {
		body := []byte("  {\n  \"id\": \"msg_1\",\n  \"type\": \"message\",\n  \"content\": [\n    {\"type\": \"text\", \"text\": \"see data: payload\"},\n    {\"type\": \"tool_use\", \"id\": \"toolu_1\", \"name\": \"bash\", \"input\": {\"cmd\": \"ls\"}}\n  ]\n}")
		got := RestoreToolNamesInPayload(body, toolMap)

		var parsed struct {
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
		}
		if err := json.Unmarshal(got, &parsed); err != nil {
			t.Fatalf("unmarshal restored body: %v\nbody: %s", err, got)
		}
		if len(parsed.Content) != 2 || parsed.Content[1].Name != "Bash" {
			t.Fatalf("tool_use name = %q, want %q (body: %s)", parsed.Content[1].Name, "Bash", got)
		}
	})

	t.Run("SSE chunk still restores tool name per data frame", func(t *testing.T) {
		sse := []byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"bash\"}}\n\n")
		got := RestoreToolNamesInPayload(sse, toolMap)
		if !strings.Contains(string(got), `"name":"Bash"`) {
			t.Fatalf("SSE tool name not restored:\n%s", got)
		}
		if !bytes.HasPrefix(got, []byte("event: content_block_start\ndata: ")) {
			t.Fatalf("SSE framing was altered:\n%s", got)
		}
	})

	t.Run("empty and non-JSON chunks pass through untouched", func(t *testing.T) {
		if got := RestoreToolNamesInPayload(nil, toolMap); len(got) != 0 {
			t.Fatalf("expected empty slice, got %q", got)
		}
		raw := []byte("event: ping\n\n")
		if got := RestoreToolNamesInPayload(raw, toolMap); !bytes.Equal(got, raw) {
			t.Fatalf("expected untouched passthrough, got %q", got)
		}
	})
}
