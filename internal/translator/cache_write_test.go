package translator

import (
	json "encoding/json/v2"
	"testing"
)

// TestCacheCreationTokensFromUsage covers every container shape a provider
// reports a cache write in. Reading only the flat Anthropic key dropped the
// value on every OpenAI-shaped path, so a model reporting a real count natively
// showed "Cache Write: N/A". Mirrors pickCacheCreationTokens() in OmniRoute
// open-sse/utils/pickCacheCreationTokens.ts (main 332e93b95).
func TestCacheCreationTokensFromUsage(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    int
		wantSet bool
	}{
		{
			name:    "flat anthropic key",
			raw:     `{"prompt_tokens":5000,"cache_creation_input_tokens":1911}`,
			want:    1911,
			wantSet: true,
		},
		{
			name:    "nested prompt cache_creation_input_tokens",
			raw:     `{"prompt_tokens":5000,"prompt_tokens_details":{"cached_tokens":0,"cache_creation_input_tokens":1911}}`,
			want:    1911,
			wantSet: true,
		},
		{
			name:    "nested input cache_creation_input_tokens",
			raw:     `{"input_tokens":5000,"input_tokens_details":{"cached_tokens":0,"cache_creation_input_tokens":1911}}`,
			want:    1911,
			wantSet: true,
		},
		{
			name:    "prompt details win over input details",
			raw:     `{"prompt_tokens_details":{"cache_creation_tokens":7},"input_tokens_details":{"cache_creation_tokens":9}}`,
			want:    7,
			wantSet: true,
		},
		{
			name:    "named write beats input alias",
			raw:     `{"prompt_tokens_details":{"cache_creation_tokens":7},"input_tokens_details":{"cache_write_tokens":9}}`,
			want:    7,
			wantSet: true,
		},
		{
			name:    "nested alias cache_write_tokens",
			raw:     `{"input_tokens_details":{"cache_write_tokens":1911}}`,
			want:    1911,
			wantSet: true,
		},
		{
			name:    "top level alias cache_write_tokens",
			raw:     `{"cache_write_tokens":1911}`,
			want:    1911,
			wantSet: true,
		},
		{
			name:    "flat key wins over every nested spelling",
			raw:     `{"cache_creation_input_tokens":10,"prompt_tokens_details":{"cache_creation_tokens":7},"input_tokens_details":{"cache_write_tokens":9}}`,
			want:    10,
			wantSet: true,
		},
		{
			name:    "explicit zero is a reported value",
			raw:     `{"prompt_tokens":5,"cache_creation_input_tokens":0}`,
			want:    0,
			wantSet: true,
		},
		{
			name:    "nothing reported",
			raw:     `{"prompt_tokens":5}`,
			want:    0,
			wantSet: false,
		},
		{
			name:    "nested prompt alias cache_write_tokens",
			raw:     `{"prompt_tokens":5000,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":1911}}`,
			want:    1911,
			wantSet: true,
		},
		{
			name:    "nested input alias cache_write_tokens",
			raw:     `{"input_tokens":5000,"input_tokens_details":{"cache_write_tokens":1911}}`,
			want:    1911,
			wantSet: true,
		},
		{
			name:    "empty payload",
			raw:     ``,
			want:    0,
			wantSet: false,
		},
		{
			name:    "not json",
			raw:     `null`,
			want:    0,
			wantSet: false,
		},
		{
			name:    "explicit nested zero is a reported value",
			raw:     `{"prompt_tokens_details":{"cache_creation_tokens":0}}`,
			want:    0,
			wantSet: true,
		},
		{
			name:    "explicit nested alias zero is a reported value",
			raw:     `{"input_tokens_details":{"cache_write_tokens":0}}`,
			want:    0,
			wantSet: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := cacheCreationTokensFromUsage([]byte(tt.raw))
			if ok != tt.wantSet {
				t.Fatalf("reported = %v, want %v", ok, tt.wantSet)
			}
			if got != tt.want {
				t.Errorf("cache creation tokens = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestCacheCreationInPrompt covers the inclusion contract. Only nested details
// carry it: a top-level alias has no verified semantics and stays unmarked.
func TestCacheCreationInPrompt(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want *bool
	}{
		{
			name: "explicit false is preserved",
			raw:  `{"prompt_tokens_details":{"cache_creation_tokens":20,"cache_creation_in_prompt":false}}`,
			want: new(false),
		},
		{
			name: "explicit true is preserved",
			raw:  `{"prompt_tokens_details":{"cache_creation_tokens":20,"cache_creation_in_prompt":true}}`,
			want: new(true),
		},
		{
			name: "nested alias is inclusive",
			raw:  `{"input_tokens_details":{"cache_write_tokens":20}}`,
			want: new(true),
		},
		{
			name: "flat key states no contract",
			raw:  `{"cache_creation_input_tokens":20}`,
			want: nil,
		},
		{
			name: "named write states no contract",
			raw:  `{"prompt_tokens_details":{"cache_creation_tokens":20}}`,
			want: nil,
		},
		{
			name: "nested prompt alias is inclusive",
			raw:  `{"prompt_tokens_details":{"cache_write_tokens":20}}`,
			want: new(true),
		},
		{
			name: "nested input alias is inclusive",
			raw:  `{"input_tokens_details":{"cache_write_tokens":20}}`,
			want: new(true),
		},
		{
			name: "top level alias states no contract",
			raw:  `{"cache_write_tokens":20}`,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usage := &OpenAIUsage{}
			if err := json.Unmarshal([]byte(tt.raw), usage); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got := cacheCreationInPrompt(usage)
			switch {
			case tt.want == nil && got != nil:
				t.Errorf("in prompt = %v, want nil", *got)
			case tt.want != nil && got == nil:
				t.Errorf("in prompt = nil, want %v", *tt.want)
			case tt.want != nil && *got != *tt.want:
				t.Errorf("in prompt = %v, want %v", *got, *tt.want)
			}
		})
	}
}

// TestNormalizeResponsesContextUsage covers the exactly-once fold at the
// Responses boundary. Mirrors normalizeResponsesContextUsage() in OmniRoute
// open-sse/utils/normalizeResponsesContextUsage.ts (main 332e93b95) and the
// fixtures in tests/unit/responses-context-cache-creation.test.ts.
func TestNormalizeResponsesContextUsage(t *testing.T) {
	tests := []struct {
		name      string
		usage     *ResponsesUsage
		wantInput int
		wantTotal int
		wantMark  *bool
	}{
		{
			name: "cold cache write is folded in once",
			usage: &ResponsesUsage{
				InputTokens:  769,
				OutputTokens: 1120,
				TotalTokens:  1889,
				InputTokensDetails: &ResponsesInputDetails{
					CacheCreationTokens:   170215,
					CacheCreationInPrompt: new(false),
				},
			},
			wantInput: 170984,
			wantTotal: 172104,
			wantMark:  new(true),
		},
		{
			name: "mixed reads and writes include the write exactly once",
			usage: &ResponsesUsage{
				InputTokens:  110,
				OutputTokens: 7,
				TotalTokens:  117,
				InputTokensDetails: &ResponsesInputDetails{
					CachedTokens:          100,
					CacheCreationTokens:   20,
					CacheCreationInPrompt: new(false),
				},
			},
			wantInput: 130,
			wantTotal: 137,
			wantMark:  new(true),
		},
		{
			name: "inclusive write is not counted twice",
			usage: &ResponsesUsage{
				InputTokens:  130,
				OutputTokens: 7,
				TotalTokens:  137,
				InputTokensDetails: &ResponsesInputDetails{
					CacheCreationTokens:   20,
					CacheCreationInPrompt: new(true),
				},
			},
			wantInput: 130,
			wantTotal: 137,
			wantMark:  new(true),
		},
		{
			name: "unmarked write keeps the upstream contract",
			usage: &ResponsesUsage{
				InputTokens:  130,
				OutputTokens: 7,
				TotalTokens:  137,
				InputTokensDetails: &ResponsesInputDetails{
					CacheCreationTokens: 20,
				},
			},
			wantInput: 130,
			wantTotal: 137,
			wantMark:  nil,
		},
		{
			name: "zero write changes nothing",
			usage: &ResponsesUsage{
				InputTokens:  130,
				OutputTokens: 7,
				TotalTokens:  137,
				InputTokensDetails: &ResponsesInputDetails{
					CacheCreationTokens:   0,
					CacheCreationInPrompt: new(false),
				},
			},
			wantInput: 130,
			wantTotal: 137,
			wantMark:  new(false),
		},
		{
			name: "missing total is derived from input plus output",
			usage: &ResponsesUsage{
				InputTokens:  110,
				OutputTokens: 7,
				InputTokensDetails: &ResponsesInputDetails{
					CacheCreationTokens:   20,
					CacheCreationInPrompt: new(false),
				},
			},
			wantInput: 130,
			wantTotal: 137,
			wantMark:  new(true),
		},
		{
			name:      "no details is untouched",
			usage:     &ResponsesUsage{InputTokens: 130, OutputTokens: 7, TotalTokens: 137},
			wantInput: 130,
			wantTotal: 137,
			wantMark:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeResponsesContextUsage(tt.usage)
			if got.InputTokens != tt.wantInput {
				t.Errorf("input_tokens = %d, want %d", got.InputTokens, tt.wantInput)
			}
			if got.TotalTokens != tt.wantTotal {
				t.Errorf("total_tokens = %d, want %d", got.TotalTokens, tt.wantTotal)
			}
			if got.InputTokensDetails == nil {
				if tt.wantMark != nil {
					t.Fatalf("input details = nil, want mark %v", *tt.wantMark)
				}
				return
			}
			mark := got.InputTokensDetails.CacheCreationInPrompt
			switch {
			case tt.wantMark == nil && mark != nil:
				t.Errorf("in prompt = %v, want nil", *mark)
			case tt.wantMark != nil && mark == nil:
				t.Errorf("in prompt = nil, want %v", *tt.wantMark)
			case tt.wantMark != nil && *mark != *tt.wantMark:
				t.Errorf("in prompt = %v, want %v", *mark, *tt.wantMark)
			}
		})
	}
}

// TestNormalizeResponsesContextUsageIdempotent is the exactly-once guarantee: a
// second pass over an already-folded usage must not add the write again.
func TestNormalizeResponsesContextUsageIdempotent(t *testing.T) {
	usage := &ResponsesUsage{
		InputTokens:  110,
		OutputTokens: 7,
		TotalTokens:  117,
		InputTokensDetails: &ResponsesInputDetails{
			CachedTokens:          100,
			CacheCreationTokens:   20,
			CacheCreationInPrompt: new(false),
		},
	}
	once := normalizeResponsesContextUsage(usage)
	if once.InputTokens != 130 || once.TotalTokens != 137 {
		t.Fatalf("first fold = %d/%d, want 130/137", once.InputTokens, once.TotalTokens)
	}
	twice := normalizeResponsesContextUsage(once)
	if twice.InputTokens != 130 || twice.TotalTokens != 137 {
		t.Errorf("second fold = %d/%d, want 130/137", twice.InputTokens, twice.TotalTokens)
	}
}

// TestParseResponseUsageNestedCacheWrite pins the write on the Chat-shaped parse
// path, which is what feeds usage logging, cost and the cache analytics.
func TestParseResponseUsageNestedCacheWrite(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "nested prompt cache_creation_tokens",
			body: `{"usage":{"prompt_tokens":5000,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":0,"cache_creation_tokens":4800}}}`,
			want: 4800,
		},
		{
			name: "nested prompt alias",
			body: `{"usage":{"prompt_tokens":5000,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":4800}}}`,
			want: 4800,
		},
		{
			name: "nested input alias",
			body: `{"usage":{"prompt_tokens":5000,"completion_tokens":20,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":4800}}}`,
			want: 4800,
		},
		{
			name: "nested input cache_creation_input_tokens",
			body: `{"usage":{"input_tokens":5000,"output_tokens":20,"input_tokens_details":{"cached_tokens":0,"cache_creation_input_tokens":1911}}}`,
			want: 1911,
		},
		{
			name: "top level alias",
			body: `{"usage":{"prompt_tokens":5000,"cache_write_tokens":1911}}`,
			want: 1911,
		},
		{
			name: "flat key still wins",
			body: `{"usage":{"prompt_tokens":5000,"cache_creation_input_tokens":10,"prompt_tokens_details":{"cache_creation_tokens":4800}}}`,
			want: 10,
		},
		{
			name: "no write reported",
			body: `{"usage":{"prompt_tokens":5000,"completion_tokens":20}}`,
			want: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usage := ParseResponseUsage([]byte(tt.body))
			if usage == nil {
				t.Fatalf("ParseResponseUsage returned nil")
			}
			if usage.CacheCreationInputTokens != tt.want {
				t.Errorf("cache_creation_input_tokens = %d, want %d", usage.CacheCreationInputTokens, tt.want)
			}
		})
	}
}

// TestParseResponsesUsageNestedCacheWrite pins the write on the Responses-native
// parse path, including the streaming envelope that nests usage under response.
func TestParseResponsesUsageNestedCacheWrite(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "top level usage",
			body: `{"usage":{"input_tokens":5000,"output_tokens":20,"input_tokens_details":{"cached_tokens":0,"cache_creation_tokens":4800}}}`,
			want: 4800,
		},
		{
			name: "streaming response envelope",
			body: `{"type":"response.completed","response":{"usage":{"input_tokens":5000,"output_tokens":20,"input_tokens_details":{"cache_creation_tokens":4800}}}}`,
			want: 4800,
		},
		{
			name: "nested alias",
			body: `{"usage":{"input_tokens":5000,"input_tokens_details":{"cache_write_tokens":1911}}}`,
			want: 1911,
		},
		{
			name: "no write reported",
			body: `{"usage":{"input_tokens":5000,"output_tokens":20}}`,
			want: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usage := ParseResponsesUsage([]byte(tt.body))
			if usage == nil {
				t.Fatalf("ParseResponsesUsage returned nil")
			}
			if usage.CacheCreationInputTokens != tt.want {
				t.Errorf("cache_creation_input_tokens = %d, want %d", usage.CacheCreationInputTokens, tt.want)
			}
		})
	}
}

// TestToResponsesUsageFoldsCacheWriteOnce pins the whole hop: a Chat-shaped
// upstream that excludes the write from the prompt total reaches the Responses
// client with the write folded into the context size, marked inclusive.
func TestToResponsesUsageFoldsCacheWriteOnce(t *testing.T) {
	usage := &OpenAIUsage{
		PromptTokens:             110,
		CompletionTokens:         7,
		CachedTokens:             100,
		CacheCreationInputTokens: 20,
		PromptTokensDetails: &PromptTokensDetails{
			CachedTokens:          100,
			CacheCreationTokens:   20,
			CacheCreationInPrompt: new(false),
		},
	}
	out := toResponsesUsage(usage)
	if out.InputTokens != 130 {
		t.Errorf("input_tokens = %d, want 130", out.InputTokens)
	}
	if out.TotalTokens != 137 {
		t.Errorf("total_tokens = %d, want 137", out.TotalTokens)
	}
	if out.InputTokensDetails == nil {
		t.Fatalf("input details = nil")
	}
	if out.InputTokensDetails.CacheCreationTokens != 20 {
		t.Errorf("cache_creation_tokens = %d, want 20", out.InputTokensDetails.CacheCreationTokens)
	}
	if out.InputTokensDetails.CacheCreationInPrompt == nil || !*out.InputTokensDetails.CacheCreationInPrompt {
		t.Errorf("cache_creation_in_prompt = %v, want true", out.InputTokensDetails.CacheCreationInPrompt)
	}
	// The Chat-shaped accounting the gateway logs and bills from keeps the
	// upstream units: only the Responses projection folds the write in.
	if usage.PromptTokens != 110 {
		t.Errorf("source prompt_tokens = %d, want 110", usage.PromptTokens)
	}
}

// TestToResponsesUsageKeepsInclusiveWrite pins that a write already inside the
// prompt total is relayed unchanged rather than counted twice.
func TestToResponsesUsageKeepsInclusiveWrite(t *testing.T) {
	usage := &OpenAIUsage{
		PromptTokens:             130,
		CompletionTokens:         7,
		CacheCreationInputTokens: 20,
		PromptTokensDetails: &PromptTokensDetails{
			CacheCreationTokens:   20,
			CacheCreationInPrompt: new(true),
		},
	}
	out := toResponsesUsage(usage)
	if out.InputTokens != 130 || out.TotalTokens != 137 {
		t.Errorf("usage = %d/%d, want 130/137", out.InputTokens, out.TotalTokens)
	}
}

// TestParseClaudeUsageNestedCacheWriteFold verifies Blocker 2: nested writes
// are resolved before NormalizeClaudeUsage so prompt_tokens is cache-inclusive.
func TestParseClaudeUsageNestedCacheWriteFold(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantPrompt int
		wantCreate int
		wantCached int
	}{
		{
			name:       "nested prompt cache_creation_tokens folded into prompt_tokens",
			body:       `{"usage":{"input_tokens":1000,"output_tokens":50,"prompt_tokens_details":{"cached_tokens":200,"cache_creation_tokens":5000}}}`,
			wantPrompt: 6200,
			wantCreate: 5000,
			wantCached: 200,
		},
		{
			name:       "nested input alias folded into prompt_tokens",
			body:       `{"usage":{"input_tokens":1000,"output_tokens":50,"input_tokens_details":{"cached_tokens":200,"cache_write_tokens":5000}}}`,
			wantPrompt: 6200,
			wantCreate: 5000,
			wantCached: 200,
		},
		{
			name:       "flat key still folds into prompt_tokens",
			body:       `{"usage":{"input_tokens":1000,"output_tokens":50,"cache_creation_input_tokens":5000,"cache_read_input_tokens":200}}`,
			wantPrompt: 6200,
			wantCreate: 5000,
			wantCached: 200,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := ParseClaudeUsage([]byte(tt.body))
			if u == nil {
				t.Fatal("ParseClaudeUsage returned nil")
			}
			if u.PromptTokens != tt.wantPrompt {
				t.Errorf("PromptTokens = %d, want %d", u.PromptTokens, tt.wantPrompt)
			}
			if u.CacheCreationInputTokens != tt.wantCreate {
				t.Errorf("CacheCreationInputTokens = %d, want %d", u.CacheCreationInputTokens, tt.wantCreate)
			}
			if u.CachedTokens != tt.wantCached {
				t.Errorf("CachedTokens = %d, want %d", u.CachedTokens, tt.wantCached)
			}
		})
	}
}

// TestParseResponsesUsageMalformedReturnsNil verifies Suggestion 4: malformed
// usage payloads return nil instead of a zero-valued usage record.
func TestParseResponsesUsageMalformedReturnsNil(t *testing.T) {
	bodies := []string{
		`{"usage":5}`,
		`{"usage":"abc"}`,
		`{"usage":{"input_tokens":"abc"}}`,
		`{"usage":{}}`,
	}
	for _, b := range bodies {
		if u := ParseResponsesUsage([]byte(b)); u != nil {
			t.Errorf("ParseResponsesUsage(%q) = %+v, want nil", b, u)
		}
	}
}

// TestParseResponsesUsageAllZeroDetails pins that a present usage object whose
// counters are all zero is still returned, matching base 469edcfa5. The
// dashboard bills an explicit cached_tokens: 0 and a details-only reasoning
// count; an over-eager all-zero guard dropped both.
func TestParseResponsesUsageAllZeroDetails(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantCached  int
		wantDetails bool
		wantReason  int
	}{
		{
			name:        "explicit cached_tokens zero under input details",
			body:        `{"usage":{"input_tokens":0,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}}`,
			wantCached:  0,
			wantDetails: true,
		},
		{
			name:       "details-only reasoning with zero tokens",
			body:       `{"usage":{"input_tokens":0,"output_tokens":0,"output_tokens_details":{"reasoning_tokens":7}}}`,
			wantReason: 7,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := ParseResponsesUsage([]byte(tt.body))
			if u == nil {
				t.Fatal("expected usage, got nil")
			}
			if u.CachedTokens != tt.wantCached {
				t.Errorf("CachedTokens = %d, want %d", u.CachedTokens, tt.wantCached)
			}
			if tt.wantDetails && u.PromptTokensDetails == nil {
				t.Error("expected PromptTokensDetails populated, got nil")
			}
			if u.ReasoningTokens() != tt.wantReason {
				t.Errorf("ReasoningTokens() = %d, want %d", u.ReasoningTokens(), tt.wantReason)
			}
		})
	}
}

// TestAccumulateClaudeStreamUsageNested verifies Suggestion 5: message_start
// resolves nested cache-write containers before computing PromptTokens.
func TestAccumulateClaudeStreamUsageNested(t *testing.T) {
	payload := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":1000,"cache_read_input_tokens":200,"prompt_tokens_details":{"cache_creation_tokens":5000}}}}`)
	u := AccumulateClaudeStreamUsage(nil, payload)
	if u == nil {
		t.Fatal("expected non-nil usage")
	}
	if u.PromptTokens != 6200 {
		t.Errorf("PromptTokens = %d, want 6200", u.PromptTokens)
	}
	if u.CacheCreationInputTokens != 5000 {
		t.Errorf("CacheCreationInputTokens = %d, want 5000", u.CacheCreationInputTokens)
	}
	if u.CachedTokens != 200 {
		t.Errorf("CachedTokens = %d, want 200", u.CachedTokens)
	}
}
