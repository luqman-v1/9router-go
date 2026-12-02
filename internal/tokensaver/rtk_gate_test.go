package tokensaver

import (
	json "encoding/json/v2"
	"fmt"
	"testing"
)

// bodyMentionsToolOutput gates the RTK stage's decode. Every compressible
// shape must gate true — a shape gated off would silently lose its
// compression — and every shape must still compress through the walk.
func TestRTKGateMatchesEveryCompressibleShape(t *testing.T) {
	diff := longGitDiff()
	bodies := map[string][]byte{
		"openai tool role": mustMarshalBody(t, map[string]any{
			"messages": []any{map[string]any{"role": "tool", "content": diff}},
		}),
		"responses function_call_output": mustMarshalBody(t, map[string]any{
			"messages": []any{map[string]any{"type": "function_call_output", "output": diff}},
		}),
		"claude tool_result": mustMarshalBody(t, map[string]any{
			"messages": []any{map[string]any{
				"content": []any{map[string]any{"type": "tool_result", "text": diff}},
			}},
		}),
	}
	for name, body := range bodies {
		if !bodyMentionsToolOutput(body) {
			t.Errorf("%s gates false — RTK would skip a compressible body", name)
			continue
		}
		out, ok := CompressMessages(body)
		if !ok {
			t.Errorf("%s: CompressMessages = false, want true", name)
			continue
		}
		if string(out) == string(body) {
			t.Errorf("%s: body unchanged, want compression", name)
		}
	}
}

// A plain chat turn carries no tool output: the gate must fire, the walk must
// be skipped, and the caller's exact slice must come back unchanged.
func TestRTKGateSkipsPlainChatBody(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"system","content":"You are a helpful assistant."},{"role":"user","content":"Explain how a B-tree keeps its height logarithmic, and when a B+ tree is the better choice."}],"temperature":0.7}`)
	if bodyMentionsToolOutput(body) {
		t.Fatal("plain chat body gated true — the fast path is unreachable")
	}
	out, ok := CompressMessages(body)
	if ok {
		t.Error("changed = true, want false")
	}
	if &out[0] != &body[0] {
		t.Error("skip path returned a different slice; it must return the caller's exact bytes")
	}
}

// The escape corner: a role spelled with a \u escape decodes to "tool" but
// carries a backslash byte, so the body must take the walk — and the walk
// must still compress it. A gate without the backslash rule would silently
// skip this body.
func TestRTKGateSkipsEscapeSpelling(t *testing.T) {
	diff := longGitDiff()
	body := []byte(fmt.Sprintf(`{"messages":[{"role":"\u0074ool","content":%q}]}`, diff))
	if !bodyMentionsToolOutput(body) {
		t.Fatal("escaped-spelling body gated false — the backslash rule did not fire")
	}
	out, ok := CompressMessages(body)
	if !ok {
		t.Fatal("CompressMessages = false, want true (the walk must run and compress)")
	}
	if string(out) == string(body) {
		t.Error("body unchanged, want compression")
	}
}

// The allowed over-approximation: a request describing tools in a "tools"
// array carries the "tool" bytes without any tool output, so it walks — and
// the walk finds nothing to compress.
func TestRTKGateOverApproximatesToolsArray(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":"what is the weather?"}],"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]}`)
	if !bodyMentionsToolOutput(body) {
		t.Skip("body carries no gate literal; the over-approximation case is not exercised")
	}
	out, ok := CompressMessages(body)
	if ok {
		t.Error("changed = true on a body with no tool output, want false")
	}
	if string(out) != string(body) {
		t.Error("body changed on the walk path, want it byte-identical")
	}
}

func BenchmarkCompressMessagesPlainBody(b *testing.B) {
	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"system","content":"You are a helpful assistant."},{"role":"user","content":"Explain how a B-tree keeps its height logarithmic, and when a B+ tree is the better choice."},{"role":"assistant","content":"A B-tree keeps height logarithmic by splitting nodes when they overflow, so every leaf stays at the same depth."},{"role":"user","content":"Show the split step for a node with 5 keys inserting a 6th."}],"temperature":0.7}`)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		_, _ = CompressMessages(body)
	}
}

func mustMarshalBody(t *testing.T, v any) []byte {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return out
}
