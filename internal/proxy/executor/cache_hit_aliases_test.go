package executor

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// contract (main@332e93b95) on the outbound chat-stream seam: the flat
// DeepSeek/MiniMax aliases surface as nested prompt_tokens_details.cached_tokens
// while an explicit nested value (including 0) is preserved, unrelated fields
// survive, and invalid counts leave the payload untouched.
func TestNormalizeFlatCacheHitPayload(t *testing.T) {
	tests := []struct {
		name       string
		payload    string
		wantCached string // substring of prompt_tokens_details, "" = untouched
		wantSame   bool
	}{
		{
			name:       "deepseek flat alias maps to nested",
			payload:    `{"id":"x","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":40,"prompt_cache_hit_tokens":40}}`,
			wantCached: `"cached_tokens":40`,
		},
		{
			name:       "minimax flat alias maps to nested",
			payload:    `{"id":"x","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":100,"cache_read_input_tokens":25}}`,
			wantCached: `"cached_tokens":25`,
		},
		{
			name:       "prompt_cache_hit wins over zero cache_read",
			payload:    `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":40,"cache_read_input_tokens":0}}`,
			wantCached: `"cached_tokens":40`,
		},
		{
			name:       "nonzero cache_read wins over zero prompt_cache_hit",
			payload:    `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":0,"cache_read_input_tokens":25}}`,
			wantCached: `"cached_tokens":25`,
		},
		{
			name:     "nested value wins over flat aliases",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":40,"prompt_tokens_details":{"cached_tokens":10}}}`,
			wantSame: true,
		},
		{
			name:     "explicit nested zero preserved",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"cache_read_input_tokens":25,"prompt_tokens_details":{"cached_tokens":0}}}`,
			wantSame: true,
		},
		{
			name:       "lone zero prompt_cache_hit maps to nested zero",
			payload:    `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":0}}`,
			wantCached: `"cached_tokens":0`,
		},
		{
			name:     "negative alias untouched",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":-5}}`,
			wantSame: true,
		},
		{
			name:     "fractional alias untouched",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"cache_read_input_tokens":2.5}}`,
			wantSame: true,
		},
		{
			name:     "no aliases untouched",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":40}}`,
			wantSame: true,
		},
		{
			name:     "content chunk untouched",
			payload:  `{"id":"x","choices":[{"index":0,"delta":{"content":"hi"}}]}`,
			wantSame: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := string(normalizeFlatCacheHitPayload([]byte(tt.payload)))
			if tt.wantSame {
				if got != tt.payload {
					t.Fatalf("payload changed: %s", got)
				}
				return
			}
			if !strings.Contains(got, tt.wantCached) {
				t.Fatalf("got %s, want substring %s", got, tt.wantCached)
			}
			// The flat fields must survive for the accounting layer.
			if strings.Contains(tt.payload, "prompt_cache_hit_tokens") && !strings.Contains(got, "prompt_cache_hit_tokens") {
				t.Errorf("flat prompt_cache_hit_tokens dropped: %s", got)
			}
			if strings.Contains(tt.payload, "cache_read_input_tokens") && !strings.Contains(got, "cache_read_input_tokens") {
				t.Errorf("flat cache_read_input_tokens dropped: %s", got)
			}
			// Unrelated payload fields must survive the re-marshal.
			if strings.Contains(tt.payload, `"object":"chat.completion.chunk"`) && !strings.Contains(got, `"object":"chat.completion.chunk"`) {
				t.Errorf("unrelated field dropped: %s", got)
			}
		})
	}
}

// TestSSECopyFlatCacheHitOutboundOnly drives the real relay seam: the client
// bytes carry the nested cached_tokens while the accounting parser, fed the
// ORIGINAL chunk by onChunk, resolves the unchanged base value.
func TestSSECopyFlatCacheHitOutboundOnly(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hi"}}]}`, "",
		`data: {"id":"x","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":40,"prompt_cache_hit_tokens":40}}`, "",
		`data: [DONE]`, "",
	}, "\n")
	rec := httptest.NewRecorder()
	var accounting *translator.OpenAIUsage
	err := proxy.SSECopy(rec, strings.NewReader(upstream), rec, func(chunk []byte) {
		// onChunk sees the raw read (with data: framing), exactly what
		// production captureUsageFromSSEChunk parses: accounting input is
		// the original bytes, never the patched payload.
		accounting = captureUsageFromSSEChunk(t.Context(), accounting, chunk)
	}, normalizeFlatCacheHitPayload)
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"cached_tokens":40`) {
		t.Fatalf("client bytes missing nested cached_tokens: %s", body)
	}
	if !strings.Contains(body, "prompt_cache_hit_tokens") {
		t.Errorf("flat field must reach the client too: %s", body)
	}
	// Base accounting: the flat alias alone resolves to 0 cached tokens.
	if accounting == nil {
		t.Fatal("accounting parser saw no usage")
	}
	if accounting.GetCachedTokens() != 0 {
		t.Errorf("accounting input changed: GetCachedTokens() = %d, want 0 (base behavior)", accounting.GetCachedTokens())
	}
}

// TestSSECopyFlatCacheHitExplicitZeroOutbound pins that an explicit nested
// zero is relayed untouched even when a flat alias is present.
func TestSSECopyFlatCacheHitExplicitZeroOutbound(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"id":"x","choices":[],"usage":{"prompt_tokens":100,"cache_read_input_tokens":25,"prompt_tokens_details":{"cached_tokens":0}}}`, "",
		`data: [DONE]`, "",
	}, "\n")
	rec := httptest.NewRecorder()
	err := proxy.SSECopy(rec, strings.NewReader(upstream), rec, nil, normalizeFlatCacheHitPayload)
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	body := rec.Body.String()
	if strings.Contains(body, `"cached_tokens":25`) {
		t.Fatalf("explicit nested zero overwritten: %s", body)
	}
	if !strings.Contains(body, `"cached_tokens":0`) {
		t.Fatalf("explicit nested zero missing: %s", body)
	}
}

// jsonRoundTrip sanity: the patched frame is valid JSON with usage intact.
func TestNormalizeFlatCacheHitPayloadValidJSON(t *testing.T) {
	got := normalizeFlatCacheHitPayload([]byte(`{"usage":{"prompt_tokens":5,"prompt_cache_hit_tokens":3},"extra":{"keep":true}}`))
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatalf("patched payload is not JSON: %v", err)
	}
	if _, ok := m["extra"]; !ok {
		t.Errorf("unrelated top-level field dropped: %s", got)
	}
}
