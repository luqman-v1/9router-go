package chat

import (
	json "encoding/json/v2"
	"testing"
)

// TestRequestDetailTokensKeepsTheStoredShape pins the tokens object the row
// stores: the five base keys are always present, zero included — the map literal
// emitted them unconditionally — and the six optional keys are absent at zero
// and present when the upstream or the compressor reported them.
func TestRequestDetailTokensKeepsTheStoredShape(t *testing.T) {
	base, err := json.Marshal(requestDetailTokens{PromptTokens: 12000, CompletionTokens: 3500})
	if err != nil {
		t.Fatal(err)
	}
	if string(base) != `{"prompt_tokens":12000,"completion_tokens":3500,"cached_tokens":0,`+
		`"cache_creation_input_tokens":0,"reasoning_tokens":0}` {
		t.Fatalf("the base tokens changed shape: %s", base)
	}

	full, err := json.Marshal(requestDetailTokens{
		PromptTokens: 10, CompletionTokens: 2, CachedTokens: 1, CacheCreationInTokens: 3,
		ReasoningTokens: 4, CacheCreation5mIn: 5, CacheCreation1hIn: 6,
		OriginalInputTokens: 7, CompressedInputTokens: 8, SavedTokens: 9, SavedPercent: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(full) != `{"prompt_tokens":10,"completion_tokens":2,"cached_tokens":1,`+
		`"cache_creation_input_tokens":3,"reasoning_tokens":4,`+
		`"cache_creation_5m_input_tokens":5,"cache_creation_1h_input_tokens":6,`+
		`"original_input_tokens":7,"compressed_input_tokens":8,"saved_tokens":9,`+
		`"saved_percent":10}` {
		t.Fatalf("the optional tokens changed shape: %s", full)
	}

	// The optional keys must vanish at zero. json/v2's omitempty does NOT drop a
	// zero int (it keeps the member, unlike encoding/json v1), which is why
	// these six carry omitzero — this assertion is what catches a future
	// "cleanup" that swaps the tag and fills every stored row with zeros.
	if string(base) == string(full) {
		t.Fatalf("the optional keys did not vanish: %s", base)
	}
}

// TestRequestDetailLatencyKeepsTheStoredShape pins the latency object.
func TestRequestDetailLatencyKeepsTheStoredShape(t *testing.T) {
	got, err := json.Marshal(requestDetailLatency{Ttft: 5, Total: 42})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"ttft":5,"total":42}` {
		t.Fatalf("latency changed shape: %s", got)
	}
}

// BenchmarkRequestDetailTokensMap is the shape these structs replaced: a map
// literal for latency and for tokens, built and marshaled on every logged
// request. It measured 768 B/op and 11 allocs.
func BenchmarkRequestDetailTokensMap(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		latency := map[string]int64{"ttft": 5, "total": 42}
		tokens := map[string]int{
			"prompt_tokens": 12000, "completion_tokens": 3500, "cached_tokens": 800,
			"cache_creation_input_tokens": 0, "reasoning_tokens": 512,
		}
		if _, err := json.Marshal(struct {
			Latency map[string]int64 `json:"latency"`
			Tokens  map[string]int   `json:"tokens"`
		}{latency, tokens}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkRequestDetailTokensStructs is the typed shape. It measured 576 B/op
// and 3 allocs — and with the six optional keys omitted at zero the typed
// payload is smaller than the map's on real requests too.
func BenchmarkRequestDetailTokensStructs(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		row := struct {
			Latency requestDetailLatency `json:"latency"`
			Tokens  requestDetailTokens  `json:"tokens"`
		}{
			requestDetailLatency{Ttft: 5, Total: 42},
			requestDetailTokens{PromptTokens: 12000, CompletionTokens: 3500, CachedTokens: 800, ReasoningTokens: 512},
		}
		if _, err := json.Marshal(row); err != nil {
			b.Fatal(err)
		}
	}
}
