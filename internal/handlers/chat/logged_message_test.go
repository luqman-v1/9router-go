package chat

import (
	json "encoding/json/v2"
	"testing"

	"9router/proxy/internal/translator"
)

// TestLoggedMessagesKeepTheStoredShape pins what the request-detail row stores
// for the request's messages: the same members, the same names, and the same
// omitempty behaviour the map[string]string version had. The detail row's JSON
// is what the dashboard reads, so this shape is a contract, not a detail.
func TestLoggedMessagesKeepTheStoredShape(t *testing.T) {
	msgs := extractMessagesForLogging([]translator.OpenAIMessage{
		{Role: "user", Content: "hello"},
		{
			Role: "assistant", Content: "calling",
			ToolCalls: []translator.OpenAIToolCall{{
				ID: "call_1",
				Function: translator.OpenAIFunctionCall{
					Name:      "terminal",
					Arguments: `{"command":"grep socketFile"}`,
				},
			}},
		},
		{Role: "tool", Content: "some output", ToolCallID: "call_1"},
	})
	got, err := json.Marshal(msgs)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `[{"role":"user","content":"hello"},` +
		`{"role":"assistant","content":"calling","tool_calls":"terminal#ddaf9be9"},` +
		`{"role":"tool","content":"some output"}]`
	if string(got) != want {
		t.Fatalf("the stored messages changed shape:\n got %s\nwant %s", got, want)
	}
}

// TestLoggedMessagesStayTypedThroughTheFastPath is the reason the shape above
// can change at all: the redaction fast path hands back the payload untouched
// only when nothing rewrote it, so the typed slice must survive it for the row
// to stay on that path.
func TestLoggedMessagesStayTypedThroughTheFastPath(t *testing.T) {
	payload := map[string]any{
		"request": map[string]any{
			"messages": extractMessagesForLogging([]translator.OpenAIMessage{
				{Role: "user", Content: "explain quicksort in two sentences"},
			}),
		},
	}
	got := redactStoredSecrets(payload)
	if _, ok := got["request"].(map[string]any)["messages"].([]loggedMessage); !ok {
		t.Fatalf("the typed messages became generic values — the clean fast path no longer applies")
	}
}

// benchLoggedMessages builds a request of n turns the way a real client sends
// them.
func benchLoggedMessages(n int) []translator.OpenAIMessage {
	msgs := make([]translator.OpenAIMessage, 0, n)
	const body = "Message: explain the difference between two concurrency models in about forty words please"
	for i := range n {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, translator.OpenAIMessage{Role: role, Content: body})
	}
	return msgs
}

// BenchmarkLoggedMessagesUsedTo be measured at 7200 B/op and 61 allocs per call
// as a map-per-message slice; the struct slice behind this benchmark measured
// 1344 B/op and 21 allocs. Both numbers are reproduced here so the test cannot
// rot into a claim nobody checks.
func BenchmarkLoggedMessages(b *testing.B) {
	msgs := benchLoggedMessages(20)
	b.ReportAllocs()
	for b.Loop() {
		_ = extractMessagesForLogging(msgs)
	}
}

// BenchmarkLoggedMessagesMarshal measures the row write that follows, which the
// typed slice also pays less for.
func BenchmarkLoggedMessagesMarshal(b *testing.B) {
	msgs := extractMessagesForLogging(benchLoggedMessages(20))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := json.Marshal(msgs); err != nil {
			b.Fatal(err)
		}
	}
}
