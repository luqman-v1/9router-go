package executor

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/translator"
)

// chunkedReader delivers predetermined byte slices one Read at a time so tests
// can deterministically split a single SSE data line across Read boundaries.
type chunkedReader struct {
	chunks [][]byte
	idx    int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[r.idx])
	if n < len(r.chunks[r.idx]) {
		r.chunks[r.idx] = r.chunks[r.idx][n:]
	} else {
		r.idx++
	}
	return n, nil
}

func TestPassthroughResponses_CapturesUsageWhenResponseCompletedSplitsAcrossReads(t *testing.T) {
	ctx := translator.WithUsageCapture(translator.WithClientFormat(context.Background(), translator.ClientFormatResponses))

	fullEvent := "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_split","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` +
		strings.Repeat("x", 2048) +
		`"}]}],"usage":{"input_tokens":129157,"output_tokens":312,"total_tokens":129469,"input_tokens_details":{"cached_tokens":124800},"output_tokens_details":{"reasoning_tokens":88}}}}` + "\n\n"

	// Split right inside the JSON payload before the "usage" block, reproducing
	// a multi-Read response.completed frame from Codex /responses.
	splitAt := strings.Index(fullEvent, `"usage":`) + 4
	reader := &chunkedReader{
		chunks: [][]byte{
			[]byte(fullEvent[:splitAt]),
			[]byte(fullEvent[splitAt:]),
		},
	}

	rec := httptest.NewRecorder()
	req := &Request{Ctx: ctx, IsStream: true}
	if err := passthroughResponses(rec, req, reader); err != nil {
		t.Fatalf("passthroughResponses() error = %v", err)
	}

	usage := translator.GetAndClearUsage(ctx)
	if usage == nil {
		t.Fatal("expected usage to be captured across split Read chunks, got nil")
	}
	if usage.PromptTokens != 129157 {
		t.Errorf("PromptTokens = %d, want 129157", usage.PromptTokens)
	}
	if usage.CompletionTokens != 312 {
		t.Errorf("CompletionTokens = %d, want 312", usage.CompletionTokens)
	}
	if usage.GetCachedTokens() != 124800 {
		t.Errorf("CachedTokens = %d, want 124800", usage.GetCachedTokens())
	}
	if usage.ReasoningTokens() != 88 {
		t.Errorf("ReasoningTokens = %d, want 88", usage.ReasoningTokens())
	}
}

func TestPassthroughResponses_CapturesUsageWithToolNameMap(t *testing.T) {
	ctx := translator.WithUsageCapture(translator.WithClientFormat(context.Background(), translator.ClientFormatResponses))

	sse := "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_tools","status":"completed","output":[],"usage":{"input_tokens":85000,"output_tokens":210,"total_tokens":85210,"input_tokens_details":{"cached_tokens":82000}}}}` + "\n\n"

	rec := httptest.NewRecorder()
	req := &Request{
		Ctx:         ctx,
		IsStream:    true,
		ToolNameMap: map[string]string{"short_tool": "very_long_mcp_tool_name"},
	}
	if err := passthroughResponses(rec, req, strings.NewReader(sse)); err != nil {
		t.Fatalf("passthroughResponses() error = %v", err)
	}

	usage := translator.GetAndClearUsage(ctx)
	if usage == nil {
		t.Fatal("expected usage to be captured when ToolNameMap is set, got nil")
	}
	if usage.PromptTokens != 85000 {
		t.Errorf("PromptTokens = %d, want 85000", usage.PromptTokens)
	}
	if usage.CompletionTokens != 210 {
		t.Errorf("CompletionTokens = %d, want 210", usage.CompletionTokens)
	}
	if usage.GetCachedTokens() != 82000 {
		t.Errorf("CachedTokens = %d, want 82000", usage.GetCachedTokens())
	}
	if strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Errorf("unexpected synthetic stream error on completed Responses stream:\n%s", rec.Body.String())
	}
}
