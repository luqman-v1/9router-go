package tokensaver

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

// Upstream parity (decolua/9router cadef6c4): system prompt injection is
// format-safe (dispatch by wire shape, not by a substring sniff of the prompt)
// and idempotent by EXACT segment match. Two forks bugs follow from the
// substring check Go carried: a prompt that appears inside a longer sentence
// is treated as already injected, and a body carrying both messages[] and
// input[] is routed to the Responses injector instead of the Chat one.
func TestInjectSystemPromptExactSegmentIdempotency(t *testing.T) {
	prompt := "be terse"

	// The prompt is a substring of the existing system text but not its own
	// "\n\n"-delimited segment: the persona was never injected, so it must be
	// appended now.
	body := []byte(`{"messages":[{"role":"system","content":"Always be terse and exact."},{"role":"user","content":"hi"}]}`)
	out, did := InjectSystemPrompt(body, prompt)
	if !did {
		t.Fatal("expected injection: the prompt is not its own segment of the existing system content")
	}
	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	msgs, _ := req["messages"].([]any)
	sys, _ := msgs[0].(map[string]any)["content"].(string)
	if want := "Always be terse and exact.\n\n" + prompt; sys != want {
		t.Fatalf("system content = %q, want %q", sys, want)
	}

	// A second pass is an exact no-op.
	out2, did2 := InjectSystemPrompt(out, prompt)
	if did2 || string(out2) != string(out) {
		t.Fatalf("expected exact idempotent no-op, did=%v", did2)
	}
}

func TestInjectSystemPromptDispatchesChatBeforeResponses(t *testing.T) {
	prompt := "be terse"

	// Upstream decides by shape in this order: instructions > messages[] >
	// input[]. Go checked input[] first, so a Chat body that also carries an
	// input field got a Responses item written instead of a Chat system turn.
	body := []byte(`{"messages":[{"role":"system","content":"base"},{"role":"user","content":"hi"}],"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`)
	out, did := InjectSystemPrompt(body, prompt)
	if !did {
		t.Fatal("expected injection")
	}
	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	msgs, _ := req["messages"].([]any)
	sysMap, _ := msgs[0].(map[string]any)
	sys, _ := sysMap["content"].(string)
	if want := "base\n\n" + prompt; sys != want {
		t.Fatalf("messages[0].content = %q, want the Chat append %q (input[] must not win over messages[]", sys, want)
	}
	input, _ := req["input"].([]any)
	if len(input) != 1 {
		t.Fatalf("input[] must be untouched, got %d items", len(input))
	}
}

func TestInjectSystemPromptClaudeExactSegmentIdempotency(t *testing.T) {
	prompt := "be terse"

	// Same substring trap on the Claude injector: "terse" inside a longer
	// sentence is not the persona prompt.
	body := []byte(`{"messages":[{"role":"user","content":"hi"}],"system":"Stay terse, not rude."}`)
	out, did := InjectSystemPromptClaude(body, prompt)
	if !did {
		t.Fatal("expected injection: the prompt is not its own segment of the system string")
	}
	var req map[string]any
	if err := json.Unmarshal(out, &req); err != nil {
		t.Fatal(err)
	}
	sys, _ := req["system"].(string)
	if want := "Stay terse, not rude.\n\n" + prompt; sys != want {
		t.Fatalf("system = %q, want %q", sys, want)
	}
	out2, did2 := InjectSystemPromptClaude(out, prompt)
	if did2 || string(out2) != string(out) {
		t.Fatalf("expected exact idempotent no-op, did=%v", did2)
	}

	// A prompt that is neither the whole string nor a segment still injects
	// even when the existing system ends with the prompt as a substring.
	body3 := []byte(`{"messages":[{"role":"user","content":"hi"}],"system":"prefix be terse"}`)
	out3, did3 := InjectSystemPromptClaude(body3, prompt)
	if !did3 {
		t.Fatal("expected injection for a non-segment occurrence")
	}
	var req3 map[string]any
	if err := json.Unmarshal(out3, &req3); err != nil {
		t.Fatal(err)
	}
	sys3, _ := req3["system"].(string)
	if !strings.HasSuffix(sys3, prompt) {
		t.Fatalf("system = %q, want the prompt appended", sys3)
	}
}
