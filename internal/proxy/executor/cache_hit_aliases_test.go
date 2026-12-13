package executor

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/translator"
)

func chatCtx() context.Context {
	return translator.WithClientFormat(context.Background(), translator.ClientFormatChat)
}

// responsesCtx is the context a native /v1/responses relay runs with.
func responsesCtx() context.Context {
	return translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
}

// TestNormalizeFlatCacheHitPayload pins the OmniRoute cacheHitTokens.ts
// prior art (main@332e93b95) on the outbound Chat SSE seam: the flat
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
			name:     "lone zero cache_read alias adds no nested count",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"cache_read_input_tokens":0}}`,
			wantSame: true,
		},
		{
			name:     "non-object details untouched",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":40,"prompt_tokens_details":"opaque"}}`,
			wantSame: true,
		},
		{
			name:     "null details untouched",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":40,"prompt_tokens_details":null}}`,
			wantSame: true,
		},
		{
			name:     "numeric details untouched",
			payload:  `{"id":"x","choices":[],"usage":{"prompt_tokens":100,"cache_read_input_tokens":25,"prompt_tokens_details":7}}`,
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

// TestNormalizeFlatCacheHitPayloadRawNumbers pins that opaque numbers keep
// their raw bytes: a large created/id-style field is not re-encoded through
// float64, and unrelated string fields are untouched.
func TestNormalizeFlatCacheHitPayloadRawNumbers(t *testing.T) {
	payload := `{"id":"x","created":1700000000123456789,"model":"deepseek-chat","choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":40,"cost":0.12345678901234567}}`
	got := string(normalizeFlatCacheHitPayload([]byte(payload)))
	if !strings.Contains(got, `"created":1700000000123456789`) {
		t.Errorf("large integer re-encoded: %s", got)
	}
	if !strings.Contains(got, `"cost":0.12345678901234567`) {
		t.Errorf("float precision lost: %s", got)
	}
	if !strings.Contains(got, `"cached_tokens":40`) {
		t.Errorf("nested count missing: %s", got)
	}
}

// TestSSEStreamChatNormalized drives the real sseStream seam for a Chat
// client: client bytes carry nested cached_tokens, flat fields survive, and
// the accounting parser fed the ORIGINAL read resolves the unchanged base
// value (flat alias alone => 0 cached).
func TestSSEStreamChatNormalized(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hi"}}]}`, "",
		`data: {"id":"x","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":40,"prompt_cache_hit_tokens":40}}`, "",
		`data: [DONE]`, "",
	}, "\n")
	rec := httptest.NewRecorder()
	var accounting *translator.OpenAIUsage
	req := &Request{
		Ctx: chatCtx(), TTFT: new(int64), ResponseBuf: nil,
	}
	err := sseStream(sseStreamOpts{
		W: rec, Upstream: strings.NewReader(upstream), Translate: false,
		StartTime: time.Now(), TTFT: req.TTFT, Ctx: req.Ctx,
		Buf: accountingBuf{fn: func(chunk []byte) {
			accounting = captureUsageFromSSEChunk(req.Ctx, accounting, chunk)
		}},
	})
	if err != nil {
		t.Fatalf("sseStream: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"cached_tokens":40`) {
		t.Fatalf("Chat client bytes missing nested cached_tokens: %s", body)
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

// TestSSEStreamResponsesNativeUntouched drives the same sseStream seam for a
// native Responses client (passthroughResponses path): the frame is relayed
// byte for byte — no nested count added, no re-encoding.
func TestSSEStreamResponsesNativeUntouched(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":100,"output_tokens":40,"prompt_cache_hit_tokens":40}}}`, "",
		`data: [DONE]`, "",
	}, "\n")
	rec := httptest.NewRecorder()
	req := &Request{Ctx: responsesCtx(), TTFT: new(int64)}
	err := sseStream(sseStreamOpts{
		W: rec, Upstream: strings.NewReader(upstream), Translate: false,
		StartTime: time.Now(), TTFT: req.TTFT, Ctx: req.Ctx,
	})
	if err != nil {
		t.Fatalf("sseStream: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"prompt_cache_hit_tokens":40`) {
		t.Fatalf("native Responses frame lost the flat field: %s", body)
	}
	if strings.Contains(body, "cached_tokens") {
		t.Fatalf("native Responses frame must not gain nested cached_tokens: %s", body)
	}
}

// accountingBuf captures raw reads on the sseStream accounting seam.
type accountingBuf struct{ fn func([]byte) }

func (b accountingBuf) Write(p []byte) (int, error) { b.fn(p); return len(p), nil }

var _ io.Writer = accountingBuf{}
