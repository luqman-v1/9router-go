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

func TestHandleClaudeMessagesStream_ClaudeClientCapturesUsage(t *testing.T) {
	sseData := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"usage\":{\"input_tokens\":100,\"cache_creation_input_tokens\":20,\"cache_read_input_tokens\":500}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":25}}\n\n"

	ctx := context.Background()
	req := &Request{
		Ctx:          ctx,
		ClaudeClient: true,
	}
	rec := httptest.NewRecorder()
	if err := handleClaudeMessagesStream(rec, req, strings.NewReader(sseData)); err != nil {
		t.Fatalf("handleClaudeMessagesStream: %v", err)
	}

	usage := translator.GetAndClearUsage(ctx)
	if usage == nil {
		t.Fatal("expected usage in context, got nil")
	}
	if usage.PromptTokens != 620 {
		t.Errorf("PromptTokens = %d, want 620 (100 + 500 + 20)", usage.PromptTokens)
	}
	if usage.CachedTokens != 500 {
		t.Errorf("CachedTokens = %d, want 500", usage.CachedTokens)
	}
	if usage.CacheCreationInputTokens != 20 {
		t.Errorf("CacheCreationInputTokens = %d, want 20", usage.CacheCreationInputTokens)
	}
	if usage.CompletionTokens != 25 {
		t.Errorf("CompletionTokens = %d, want 25", usage.CompletionTokens)
	}
}

// Some Messages-compatible upstreams (commandcode-goat) append an OpenAI
// `data: [DONE]` after message_stop. It is not an Anthropic event, and Claude
// Code reports the stream as malformed when it arrives.
func TestHandleClaudeMessagesStream_ClaudeClientDropsDoneSentinel(t *testing.T) {
	sseData := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\"}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n" +
		"data: [DONE]\n\n"
	rec := httptest.NewRecorder()
	req := &Request{Ctx: context.Background(), ClaudeClient: true}
	if err := handleClaudeMessagesStream(rec, req, strings.NewReader(sseData)); err != nil {
		t.Fatalf("handleClaudeMessagesStream: %v", err)
	}
	body := rec.Body.String()
	if strings.Contains(body, "[DONE]") {
		t.Errorf("[DONE] forwarded to a Claude client:\n%s", body)
	}
	if strings.Contains(body, "event: error") {
		t.Errorf("a complete stream must not get an error event:\n%s", body)
	}
}

// An upstream read failing after message_stop is a client disconnect after
// the terminal frame, not a truncated stream: the client already has the
// full answer, so the handler must return success without appending an error
// event.
func TestHandleClaudeMessagesStream_ClaudeClientErrorAfterMessageStopStaysSuccess(t *testing.T) {
	sseData := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\"}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &cancelAfterBytesReader{data: []byte(sseData), cancel: cancel}
	rec := httptest.NewRecorder()
	req := &Request{Ctx: ctx, ClaudeClient: true}
	if err := handleClaudeMessagesStream(rec, req, reader); err != nil {
		t.Fatalf("handleClaudeMessagesStream after message_stop = %v, want nil", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: message_stop") {
		t.Errorf("message_stop missing from client stream:\n%s", body)
	}
	if strings.Contains(body, "event: error") {
		t.Errorf("a complete stream must not get an error event:\n%s", body)
	}
}

type cancelAfterBytesReader struct {
	data   []byte
	cancel context.CancelFunc
}

func (r *cancelAfterBytesReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	return 0, context.Canceled
}

// An upstream that ends mid-turn (no message_stop) answered 200, so the
// failure must be reported in-band as an Anthropic error event instead of a
// silently truncated stream.
func TestHandleClaudeMessagesStream_ClaudeClientReportsTruncatedStream(t *testing.T) {
	sseData := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"half\"}}\n\n"
	rec := httptest.NewRecorder()
	req := &Request{Ctx: context.Background(), ClaudeClient: true}
	_ = handleClaudeMessagesStream(rec, req, strings.NewReader(sseData))
	if body := rec.Body.String(); !strings.Contains(body, "event: error") {
		t.Errorf("truncated stream ended without an error event:\n%s", body)
	}
}

func TestSSEStream_TranslatedClaudeErrorAfterMessageStopStaysSuccess(t *testing.T) {
	sseData := "data: {\"id\":\"msg_1\",\"model\":\"deepseek/deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hello\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"msg_1\",\"model\":\"deepseek/deepseek-v4.1-flash\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":3}}\n\n"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := httptest.NewRecorder()
	err := sseStream(sseStreamOpts{
		W:         rec,
		Upstream:  &cancelAfterBytesReader{data: []byte(sseData), cancel: cancel},
		Translate: true,
		StartTime: time.Now(),
		Ctx:       ctx,
	})
	if err != nil {
		t.Fatalf("sseStream after message_stop = %v, want nil", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: message_stop") {
		t.Errorf("message_stop missing from client stream:\n%s", body)
	}
	if strings.Contains(body, "event: error") {
		t.Errorf("a complete stream must not get an error event:\n%s", body)
	}
}

// TestSSEStream_ClaudePassthroughWithToolMapCapturesUsage covers the other
// passthrough branch: translate=false with a decloaker tool map, i.e. a
// Claude-native combo member whose tool names were fitted. That branch used to
// skip usage capture entirely, so every such turn logged cached_tokens=0.
func TestSSEStream_ClaudePassthroughWithToolMapCapturesUsage(t *testing.T) {
	sseData := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"usage\":{\"input_tokens\":100,\"cache_creation_input_tokens\":20,\"cache_read_input_tokens\":500}}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":25}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	ctx := translator.WithUsageCapture(context.Background())
	rec := httptest.NewRecorder()
	var ttft int64
	err := sseStream(sseStreamOpts{
		W:           rec,
		Upstream:    strings.NewReader(sseData),
		Translate:   false,
		StartTime:   time.Now(),
		TTFT:        &ttft,
		Ctx:         ctx,
		ToolNameMap: map[string]string{"Read": "Read"},
	})
	if err != nil {
		t.Fatalf("sseStream: %v", err)
	}

	usage := translator.GetAndClearUsage(ctx)
	if usage == nil {
		t.Fatal("expected usage in context, got nil")
	}
	if usage.PromptTokens != 620 {
		t.Errorf("PromptTokens = %d, want 620 (100 + 500 + 20)", usage.PromptTokens)
	}
	if usage.CachedTokens != 500 {
		t.Errorf("CachedTokens = %d, want 500", usage.CachedTokens)
	}
	if usage.CacheCreationInputTokens != 20 {
		t.Errorf("CacheCreationInputTokens = %d, want 20", usage.CacheCreationInputTokens)
	}
	if usage.CompletionTokens != 25 {
		t.Errorf("CompletionTokens = %d, want 25", usage.CompletionTokens)
	}
}

// Upstream 85e9243f: top_k is deprecated on current Claude models and never
// sent by Claude Code, and Anthropic answers HTTP 400 when a client forwards
// it through the gateway.
func TestEnsureClaudeMessages_DropsTopK(t *testing.T) {
	in := `{"model":"claude-sonnet-4-5","top_k":40,"top_p":0.9,"messages":[{"role":"user","content":"hi"}]}`
	out := string(EnsureClaudeMessages([]byte(in), "claude-sonnet-4-5"))
	if strings.Contains(out, "top_k") {
		t.Fatalf("top_k leaked to Claude: %s", out)
	}
	if !strings.Contains(out, `"top_p":0.9`) {
		t.Errorf("top_p must survive: %s", out)
	}
}

func TestSSEStream_ClaudeDecloakingTerminal(t *testing.T) {
	start := "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":500}}}\n\n"
	delta := "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"
	for _, tc := range []struct {
		name, tail        string
		cancel, wantError bool
	}{
		{"disconnect after message_stop", delta + "data: {\"type\":\"message_stop\"}\n\n", true, false},
		{"EOF before message_stop", delta, false, true},
		{"nested tool input is not terminal", "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"Read\",\"input\":{\"marker\":\"message_stop\"}}}\n\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(translator.WithUsageCapture(context.Background()))
			defer cancel()
			sse := start + tc.tail
			var upstream io.Reader = strings.NewReader(sse)
			if tc.cancel {
				upstream = &cancelAfterBytesReader{data: []byte(sse), cancel: cancel}
			}
			rec := httptest.NewRecorder()
			err := sseStream(sseStreamOpts{W: rec, Upstream: upstream, StartTime: time.Now(), Ctx: ctx, ToolNameMap: map[string]string{"Read": "Read"}})
			if !tc.wantError && err != nil {
				t.Errorf("complete stream returned %v", err)
			}
			if got := strings.Contains(rec.Body.String(), "event: error\n"); got != tc.wantError {
				t.Errorf("in-band error = %v, want %v; stream: %s", got, tc.wantError, rec.Body.String())
			}
			if usage := translator.GetAndClearUsage(ctx); usage == nil || usage.GetCachedTokens() != 500 {
				t.Errorf("expected 500 cached tokens, got %+v", usage)
			}
		})
	}
}
