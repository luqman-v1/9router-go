package tokensaver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	jsonv2 "encoding/json/v2"
)

// dedupBody marshals a request body the way a client sends it.
func dedupBody(t *testing.T, body map[string]any) []byte {
	t.Helper()
	out, err := jsonv2.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return out
}

// dedupLarge builds a payload of the requested size with distinct lines, so
// RTK-style line deduplication has nothing to collapse if a caller runs both.
func dedupLarge(lines int) string {
	var b strings.Builder
	for i := range lines {
		fmt.Fprintf(&b, "build step %d completed with detailed diagnostic output line\n", i)
	}
	return b.String()
}

func dedupChatBody(content string, repeat int) map[string]any {
	msgs := []any{
		map[string]any{"role": "user", "content": "run the build twice"},
	}
	for range repeat {
		msgs = append(msgs,
			map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"id": "call_x", "type": "function", "function": map[string]any{
					"name": "bash", "arguments": `{"command":"make build"}`,
				}},
			}},
			map[string]any{"role": "tool", "tool_call_id": "call_x", "name": "bash", "content": content},
		)
	}
	return map[string]any{"model": "m", "messages": msgs}
}

func TestDedupToolOutputs_FoldsRepeatedToolResult(t *testing.T) {
	content := dedupLarge(60)
	body := dedupBody(t, dedupChatBody(content, 2))

	out, ok := DedupToolOutputs(body)
	if !ok {
		t.Fatal("expected the repeated tool result to be deduplicated")
	}
	if len(out) >= len(body) {
		t.Fatalf("the body did not shrink: %d in, %d out", len(body), len(out))
	}
	var decoded struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("unmarshal deduped body: %v", err)
	}
	var contents []string
	for _, m := range decoded.Messages {
		if m.Role == "tool" {
			contents = append(contents, m.Content)
		}
	}
	if len(contents) != 2 {
		t.Fatalf("expected 2 tool messages, got %d", len(contents))
	}
	if contents[0] != content {
		t.Errorf("the first occurrence must stay byte-for-byte intact")
	}
	if !strings.Contains(contents[1], "duplicate tool output") ||
		!strings.Contains(contents[1], "sha256 ") ||
		!strings.Contains(contents[1], "2 message(s) earlier") {
		t.Errorf("the second occurrence is not a reference to the first: %.160s", contents[1])
	}
	if strings.Contains(contents[1], "build step 5 ") {
		t.Errorf("the stub leaked payload content it should only preview")
	}
}

// The fold must be deterministic: the same conversation folds to the same
// bytes on every turn, or a provider prompt cache misses for no reason.
func TestDedupToolOutputs_Deterministic(t *testing.T) {
	body := dedupBody(t, dedupChatBody(dedupLarge(60), 3))
	first, ok1 := DedupToolOutputs(body)
	second, ok2 := DedupToolOutputs(body)
	if !ok1 || !ok2 {
		t.Fatal("expected both runs to fold")
	}
	if string(first) != string(second) {
		t.Fatal("two folds of the same body produced different bytes")
	}
}

// A folded body folded again is a fixed point: the stub is below the size
// threshold and the first occurrence is still the recorded one.
func TestDedupToolOutputs_FoldIsAFixedPoint(t *testing.T) {
	body := dedupBody(t, dedupChatBody(dedupLarge(60), 2))
	once, ok := DedupToolOutputs(body)
	if !ok {
		t.Fatal("expected the first pass to fold")
	}
	_, ok = DedupToolOutputs(once)
	if ok {
		t.Fatal("a second pass over a folded body folded again")
	}
}

func TestDedupToolOutputs_LeavesDistinctAndSingleOutputsAlone(t *testing.T) {
	t.Run("one large output", func(t *testing.T) {
		body := dedupBody(t, dedupChatBody(dedupLarge(60), 1))
		if out, ok := DedupToolOutputs(body); ok {
			t.Fatalf("a single output must not be rewritten: %.120s", out)
		}
	})
	t.Run("two different outputs", func(t *testing.T) {
		a := dedupLarge(60)
		b := dedupLarge(60) + "\nextra trailing line\n"
		msgs := []any{
			map[string]any{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": a},
			map[string]any{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": b},
		}
		body := dedupBody(t, map[string]any{"messages": msgs})
		if out, ok := DedupToolOutputs(body); ok {
			t.Fatalf("distinct outputs must not be folded: %.120s", out)
		}
	})
}

// A repeat smaller than the threshold is cheaper to resend than to reference.
func TestDedupToolOutputs_LeavesSmallRepeatsAlone(t *testing.T) {
	small := strings.Repeat("short line\n", 20) // ~220 bytes
	msgs := []any{
		map[string]any{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": small},
		map[string]any{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": small},
	}
	body := dedupBody(t, map[string]any{"messages": msgs})
	if out, ok := DedupToolOutputs(body); ok {
		t.Fatalf("a sub-threshold repeat must not be folded: %.120s", out)
	}
}

// The byte-gain guard: a stub that would cost more than half the payload must
// not be written. Sixty CJK runes are 180 bytes, which pushes the stub past
// half of a 501-byte payload.
func TestDedupToolOutputs_ByteGainGuard(t *testing.T) {
	payload := strings.Repeat("处理构建日志的详细信息以压缩上下文窗口", 9) // >500 bytes
	if len(payload) < DedupMinSize || len(payload) > DedupMinSize+100 {
		t.Fatalf("payload must sit just above the threshold: %d bytes", len(payload))
	}
	msgs := []any{
		map[string]any{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": payload},
		map[string]any{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": payload},
	}
	body := dedupBody(t, map[string]any{"messages": msgs})
	if out, ok := DedupToolOutputs(body); ok {
		t.Fatalf("a reference that costs over half the payload must not be written: %.160s", out)
	}
}

func TestDedupToolOutputs_SkipsErrorsAndProtectedTools(t *testing.T) {
	content := dedupLarge(60)
	dup := func(name string, isError bool) []any {
		msgs := []any{}
		for i, id := range []string{"c1", "c2"} {
			msgs = append(msgs,
				map[string]any{"role": "assistant", "tool_calls": []any{
					map[string]any{"id": id, "type": "function", "function": map[string]any{
						"name": name, "arguments": "{}",
					}},
				}},
				map[string]any{"role": "tool", "tool_call_id": id, "name": name,
					"content": content, "is_error": isError},
			)
			_ = i
		}
		return msgs
	}
	t.Run("error results are never folded", func(t *testing.T) {
		body := dedupBody(t, map[string]any{"messages": dup("bash", true)})
		if out, ok := DedupToolOutputs(body); ok {
			t.Fatalf("an error result was folded: %.120s", out)
		}
	})
	t.Run("protected tools are never folded", func(t *testing.T) {
		for _, name := range []string{"read", "Read", "grep", "edit", "write", "patch"} {
			body := dedupBody(t, map[string]any{"messages": dup(name, false)})
			if out, ok := DedupToolOutputs(body); ok {
				t.Fatalf("protected tool %q was folded: %.120s", name, out)
			}
		}
	})
}

// Every wire shape the RTK path walks must be folded the same way.
func TestDedupToolOutputs_AllShapes(t *testing.T) {
	content := dedupLarge(60)
	stubMark := "duplicate tool output"

	t.Run("Responses function_call_output", func(t *testing.T) {
		body := dedupBody(t, map[string]any{"input": []any{
			map[string]any{"type": "function_call", "call_id": "f1", "name": "shell"},
			map[string]any{"type": "function_call_output", "call_id": "f1", "output": content},
			map[string]any{"type": "function_call", "call_id": "f2", "name": "shell"},
			map[string]any{"type": "function_call_output", "call_id": "f2", "output": content},
		}})
		out, ok := DedupToolOutputs(body)
		if !ok {
			t.Fatal("expected the repeated function_call_output to fold")
		}
		if !strings.Contains(string(out), stubMark) {
			t.Fatalf("no stub in the folded body: %.200s", out)
		}
		if strings.Count(string(out), stubMark) != 1 {
			t.Fatalf("expected exactly one stub, got %d", strings.Count(string(out), stubMark))
		}
	})

	t.Run("Claude tool_result blocks", func(t *testing.T) {
		body := dedupBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "tu1", "name": "terminal", "input": map[string]any{}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": content},
			}},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "tu2", "name": "terminal", "input": map[string]any{}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "tu2", "content": content},
			}},
		}})
		out, ok := DedupToolOutputs(body)
		if !ok {
			t.Fatal("expected the repeated Claude tool_result to fold")
		}
		if !strings.Contains(string(out), stubMark) {
			t.Fatalf("no stub in the folded body: %.200s", out)
		}
	})

	t.Run("array content blocks", func(t *testing.T) {
		part := func() []any {
			return []any{map[string]any{"type": "text", "text": content}}
		}
		msgs := []any{
			map[string]any{"role": "tool", "tool_call_id": "c1", "name": "bash", "content": part()},
			map[string]any{"role": "tool", "tool_call_id": "c2", "name": "bash", "content": part()},
		}
		body := dedupBody(t, map[string]any{"messages": msgs})
		out, ok := DedupToolOutputs(body)
		if !ok {
			t.Fatal("expected the repeated array content to fold")
		}
		if !strings.Contains(string(out), stubMark) {
			t.Fatalf("no stub in the folded body: %.200s", out)
		}
	})
}
