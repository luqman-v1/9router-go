package proxy

import (
	"strings"
	"testing"
)

func TestIsFlakyResponse_EmptyBodies(t *testing.T) {
	for _, body := range []string{
		`{"choices":[]}`,
		`{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"incomplete"}]}`,
		`{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"in_progress"}]}`,
	} {
		if !IsFlakyResponse([]byte(body)) {
			t.Errorf("IsFlakyResponse(%s) = false, want flaky (empty)", body)
		}
	}
}

func TestIsFlakyResponse_DegenerateRepetitionLoops(t *testing.T) {
	cases := map[string]string{
		"OK. repeated":              strings.Repeat("OK.", 40),
		"OK. repeated no final dot": strings.TrimSuffix(strings.Repeat("OK.", 30), "."),
		"single-char run":           strings.Repeat("a", 48),
		"period run":                strings.Repeat(".", 30),
		"repeated identical chunks": strings.Repeat("Error 500: internal error. ", 12),
		"repeated sentence":         strings.Repeat("I cannot help with that. ", 6),
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			body := `{"choices":[{"message":{"role":"assistant","content":` + jsonString(text) + `},"finish_reason":"stop"}]}`
			if !IsFlakyResponse([]byte(body)) {
				t.Errorf("IsFlakyResponse() = false, want flaky (degenerate loop)")
			}
		})
	}
}

func TestIsFlakyResponse_ToolCallsNeverFlaky(t *testing.T) {
	bodies := []string{
		`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_1","function":{"name":"get_weather","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		// A degenerate content string does not change the verdict when a
		// tool call is present: the call is the answer.
		`{"choices":[{"message":{"role":"assistant","content":"` + "OK.OK.OK.OK.OK.OK.OK.OK.OK.OK." + `","tool_calls":[{"id":"call_1","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
	}
	for _, body := range bodies {
		if IsFlakyResponse([]byte(body)) {
			t.Errorf("IsFlakyResponse(%s) = true, want healthy (tool call)", body)
		}
	}
}

func TestIsFlakyResponse_ReasoningOnlyNeverFlaky(t *testing.T) {
	bodies := []string{
		`{"choices":[{"message":{"role":"assistant","content":"","reasoning_content":"thinking through the problem step by step"},"finish_reason":"stop"}]}`,
		`{"choices":[{"message":{"role":"assistant","reasoning_details":[{"type":"thinking","text":"planning"}]},"finish_reason":"stop"}]}`,
	}
	for _, body := range bodies {
		if IsFlakyResponse([]byte(body)) {
			t.Errorf("IsFlakyResponse(%s) = true, want healthy (reasoning-only)", body)
		}
	}
}

func TestIsFlakyResponse_HealthyAnswers(t *testing.T) {
	bodies := []string{
		`{"choices":[{"message":{"role":"assistant","content":"The capital of France is Paris."},"finish_reason":"stop"}]}`,
		`{"choices":[{"message":{"role":"assistant","content":"yes no yes no"},"finish_reason":"stop"}]}`,
		`{"choices":[{"message":{"role":"assistant","content":"OK OK"},"finish_reason":"stop"}]}`,
	}
	for _, body := range bodies {
		if IsFlakyResponse([]byte(body)) {
			t.Errorf("IsFlakyResponse(%s) = true, want healthy", body)
		}
	}
}

func TestIsFlakyResponse_ClaudeShapes(t *testing.T) {
	if !IsFlakyResponse([]byte(`{"content":[{"type":"text","text":"` + strings.Repeat("OK.", 20) + `"}],"stop_reason":"stop"}`)) {
		t.Error("Claude text block repetition loop = healthy, want flaky")
	}
	if IsFlakyResponse([]byte(`{"content":[{"type":"text","text":"Hello there."}],"stop_reason":"stop"}`)) {
		t.Error("healthy Claude text block = flaky")
	}
	toolUse := `{"content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}],"stop_reason":"tool_use"}`
	if IsFlakyResponse([]byte(toolUse)) {
		t.Error("Claude tool_use turn = flaky, want healthy")
	}
}

func TestIsFlakyResponse_UnshapedBodiesPass(t *testing.T) {
	for _, body := range []string{
		``,
		`not json at all`,
		`data: {"choices":[]}` + "\n\n",
		`{"output":[{"content":[{"type":"output_text","text":"` + strings.Repeat("OK.", 20) + `"}]}]}`,
		`{"id":"resp_1","status":"completed"}`,
	} {
		if IsFlakyResponse([]byte(body)) {
			t.Errorf("IsFlakyResponse(%q) = true, want the verifier to stay silent on shapes it does not inspect", body)
		}
	}
}

func TestFlakyResponseErrorReason(t *testing.T) {
	empty := FlakyResponseError([]byte(`{"choices":[]}`))
	if empty.Reason != "zero-content" {
		t.Errorf("empty body reason = %q, want zero-content", empty.Reason)
	}
	if !strings.Contains(empty.Error(), "zero usable content") {
		t.Errorf("empty body error = %q", empty.Error())
	}
	degenerate := FlakyResponseError([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + strings.Repeat("OK.", 20) + `"}}]}`))
	if degenerate.Reason != "degenerate-content" {
		t.Errorf("degenerate body reason = %q, want degenerate-content", degenerate.Reason)
	}
	if !strings.Contains(degenerate.Error(), "degenerate repeated content") {
		t.Errorf("degenerate body error = %q", degenerate.Error())
	}
}

// jsonString quotes text as a JSON string literal for a test body.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
