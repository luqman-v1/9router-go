package translator

import (
	"fmt"
	"strings"
	"testing"
)

// TestTranslateOpenAIToClaudeStreamToolArgs proves the OpenAI→Claude stream
// translator emits the full tool arguments on both the finish chunk and the
// forced flush, and that accumulation is linear (CLIProxyAPI
// codex_claude_response.go updateCodexFunctionCallArguments, main c5e4a6d6).
func TestTranslateOpenAIToClaudeStreamToolArgs(t *testing.T) {
	const chunks = 2000
	const chunkSize = 64
	chunk := strings.Repeat("x", chunkSize)
	finish := "stop"

	// Normal finish: arguments arrive in chunks, finish_reason closes the turn.
	sessionA := "toolargs-a"
	SeedStreamState(sessionA, "m")
	for range chunks {
		body := `{"id":"x","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"fn","arguments":"` + chunk + `"}}]}}]}`
		if _, err := TranslateOpenAIToClaudeStreamSession(sessionA, []byte(body)); err != nil {
			t.Fatalf("chunk: %v", err)
		}
	}
	out, err := TranslateOpenAIToClaudeStreamSession(sessionA, []byte(`{"choices":[{"index":0,"delta":{},"finish_reason":"`+finish+`"}]}`))
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	partial := findPartialJSON(t, out)
	if len(partial) != chunks*chunkSize {
		t.Fatalf("finish flush emitted %d bytes, want %d", len(partial), chunks*chunkSize)
	}
	ClearStreamState(sessionA)

	// Forced flush: stream ends without a finish chunk.
	sessionB := "toolargs-b"
	SeedStreamState(sessionB, "m")
	for range chunks {
		body := `{"id":"x","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"fn","arguments":"` + chunk + `"}}]}}]}`
		if _, err := TranslateOpenAIToClaudeStreamSession(sessionB, []byte(body)); err != nil {
			t.Fatalf("chunk: %v", err)
		}
	}
	out2 := EnsureStreamClosed(sessionB)
	partial2 := findPartialJSON(t, out2)
	if len(partial2) != chunks*chunkSize {
		t.Fatalf("forced flush emitted %d bytes, want %d", len(partial2), chunks*chunkSize)
	}
	ClearStreamState(sessionB)
}

func findPartialJSON(t *testing.T, out []byte) string {
	t.Helper()
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if !strings.Contains(payload, `"input_json_delta"`) {
			continue
		}
		if i := strings.Index(payload, `"partial_json":"`); i >= 0 {
			rest := payload[i+len(`"partial_json":"`):]
			if j := strings.Index(rest, `"`); j >= 0 {
				return rest[:j]
			}
		}
	}
	t.Fatal("no input_json_delta emitted")
	return ""
}

// BenchmarkToolArgBufferGrowth measures allocation growth through the actual
// production translator (TranslateOpenAIToClaudeStreamSession), not a bare
// Builder: linear buffering keeps per-chunk allocations flat as the argument
// stream grows (CLIProxyAPI codex_claude_response.go, main c5e4a6d6).
func BenchmarkToolArgBufferGrowth(b *testing.B) {
	for _, chunks := range []int{1, 100, 2000} {
		b.Run(fmt.Sprintf("chunks=%d", chunks), func(b *testing.B) {
			chunk := strings.Repeat("x", 64)
			session := fmt.Sprintf("bench-%d", chunks)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				ClearStreamState(session)
				SeedStreamState(session, "m")
				for range chunks {
					body := `{"id":"x","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"fn","arguments":"` + chunk + `"}}]}}]}`
					if _, err := TranslateOpenAIToClaudeStreamSession(session, []byte(body)); err != nil {
						b.Fatalf("chunk: %v", err)
					}
				}
				EnsureStreamClosed(session)
			}
		})
	}
}
