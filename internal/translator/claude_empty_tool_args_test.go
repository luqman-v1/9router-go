package translator

import (
	"encoding/json"
	"strings"
	"testing"
)

// A Claude tool call for a tool that takes no input streams no
// input_json_delta, so the OpenAI-format stream carried arguments "" and
// nothing else. OpenAI-compatible clients parse the accumulated arguments as
// JSON and reject "" (the non-streaming path already sends "{}"). Mirrors
// upstream decolua/9router f597cd2d.
func TestTranslateClaudeChunkToOpenAI_EmptyToolArguments(t *testing.T) {
	newState := func() *ClaudeToOpenAIStreamState {
		state := &ClaudeToOpenAIStreamState{}
		if _, err := TranslateClaudeChunkToOpenAI(
			[]byte(`{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":10}}}`),
			state,
		); err != nil {
			t.Fatalf("message_start: %v", err)
		}
		return state
	}

	translate := func(state *ClaudeToOpenAIStreamState, payloads ...string) string {
		var out strings.Builder
		for _, p := range payloads {
			chunk, err := TranslateClaudeChunkToOpenAI([]byte(p), state)
			if err != nil {
				t.Fatalf("translate %s: %v", p, err)
			}
			out.Write(chunk)
		}
		return out.String()
	}

	// argumentsByIndex joins every streamed argument fragment per tool-call
	// index, the way an OpenAI client accumulates them.
	argumentsByIndex := func(body string) map[int]string {
		args := make(map[int]string)
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
				continue
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						ToolCalls []struct {
							Index    int `json:"index"`
							Function struct {
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk); err != nil {
				t.Fatalf("parse chunk %q: %v", line, err)
			}
			for _, choice := range chunk.Choices {
				for _, call := range choice.Delta.ToolCalls {
					args[call.Index] += call.Function.Arguments
				}
			}
		}
		return args
	}

	toolStart := func(index int, id, name string) string {
		block := map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}
		payload, _ := json.Marshal(map[string]any{"type": "content_block_start", "index": index, "content_block": block})
		return string(payload)
	}
	inputJSON := func(index int, partial string) string {
		payload, _ := json.Marshal(map[string]any{
			"type":  "content_block_delta",
			"index": index,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": partial},
		})
		return string(payload)
	}
	stop := func(index int) string {
		payload, _ := json.Marshal(map[string]any{"type": "content_block_stop", "index": index})
		return string(payload)
	}

	t.Run("closes a tool call that streamed no input with {}", func(t *testing.T) {
		state := newState()
		args := argumentsByIndex(translate(state, toolStart(0, "toolu_1", "ping"), stop(0)))
		if args[0] != "{}" {
			t.Fatalf("arguments = %q, want %q", args[0], "{}")
		}
	})

	t.Run("leaves a tool call that streamed input unchanged", func(t *testing.T) {
		state := newState()
		args := argumentsByIndex(translate(state,
			toolStart(0, "toolu_1", "read"),
			inputJSON(0, `{"path":`),
			inputJSON(0, `"a.txt"}`),
			stop(0),
		))
		if args[0] != `{"path":"a.txt"}` {
			t.Fatalf("arguments = %q, want %q", args[0], `{"path":"a.txt"}`)
		}
	})

	t.Run("fixes only the empty call when a turn has both kinds", func(t *testing.T) {
		state := newState()
		args := argumentsByIndex(translate(state,
			toolStart(0, "toolu_1", "ping"),
			stop(0),
			toolStart(1, "toolu_2", "read"),
			inputJSON(1, `{"path":"a.txt"}`),
			stop(1),
		))
		if args[0] != "{}" {
			t.Fatalf("call 0 arguments = %q, want %q", args[0], "{}")
		}
		if args[1] != `{"path":"a.txt"}` {
			t.Fatalf("call 1 arguments = %q, want %q", args[1], `{"path":"a.txt"}`)
		}
	})

	t.Run("closes only once when the stop event repeats", func(t *testing.T) {
		state := newState()
		args := argumentsByIndex(translate(state,
			toolStart(0, "toolu_1", "ping"),
			stop(0),
			stop(0),
		))
		if args[0] != "{}" {
			t.Fatalf("arguments = %q, want %q", args[0], "{}")
		}
	})
}
