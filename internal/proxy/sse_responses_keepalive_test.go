package proxy

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/translator"
)

// keepAliveEvent is one decoded keep-alive frame: the SSE event name plus the
// JSON of its data line.
type keepAliveEvent struct {
	Type     string `json:"type"`
	Sequence int64  `json:"sequence_number"`
	Response struct {
		ID        string  `json:"id"`
		CreatedAt float64 `json:"created_at"`
		Model     string  `json:"model"`
	} `json:"response"`
}

// lastKeepAliveFrame decodes the most recent frame the writer emitted, so a
// test sees the identity in force at that moment rather than the first tick's.
func lastKeepAliveFrame(t *testing.T, out string) keepAliveEvent {
	t.Helper()
	frames := strings.Split(strings.TrimRight(out, "\n"), "\n\n")
	frame := frames[len(frames)-1]
	if !strings.HasPrefix(frame, "event: ") {
		t.Fatalf("keep-alive is not an SSE event: %q", out)
	}
	lines := strings.SplitN(frame, "\n", 3)
	if len(lines) < 2 || !strings.HasPrefix(lines[1], "data: ") {
		t.Fatalf("keep-alive frame carries no data line: %q", frame)
	}
	var ev keepAliveEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &ev); err != nil {
		t.Fatalf("keep-alive is not a decodable Responses event: %v", err)
	}
	return ev
}

// A /v1/responses client parses SSE events only: the Vercel AI SDK
// (@ai-sdk/openai) requires response.id (string), response.created_at
// (number) and response.model (string) on a response.in_progress event and
// aborts the stream on a ": keep-alive" comment. Before the stream names a
// response, the keep-alive carries a per-stream synthetic identity so the
// frame still decodes.
func TestResponsesKeepAlive_SyntheticIdentityBeforeCreated(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	ctx = translator.WithRequestedModel(ctx, "gpt-5-codex")
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriter(ctx, rec, 20*time.Millisecond)
	defer hw.Close()

	time.Sleep(70 * time.Millisecond)

	ev := lastKeepAliveFrame(t, rec.String())
	if ev.Type != "response.in_progress" {
		t.Errorf("event type = %q, want response.in_progress", ev.Type)
	}
	if !strings.HasPrefix(ev.Response.ID, "resp_keepalive_") {
		t.Errorf("response.id = %q, want a synthetic resp_keepalive_ identity", ev.Response.ID)
	}
	if ev.Response.CreatedAt <= 0 {
		t.Errorf("response.created_at = %v, want a positive number", ev.Response.CreatedAt)
	}
	if ev.Response.Model != "gpt-5-codex" {
		t.Errorf("response.model = %q, want gpt-5-codex", ev.Response.Model)
	}
	if ev.Sequence != 1 {
		t.Errorf("sequence_number = %d, want 1", ev.Sequence)
	}
}

// Once a whole response.created data line has been written downstream, the
// keep-alive reuses that response's identity instead of inventing a second
// one. A line that carries no identity (a content delta) rewrites nothing.
func TestResponsesKeepAlive_ReusesIdentityFromWholeDataLine(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	ctx = translator.WithRequestedModel(ctx, "gpt-5-codex")
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriter(ctx, rec, 20*time.Millisecond)
	defer hw.Close()

	delta := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":2,\"delta\":\"hi\"}\n\n"
	if _, err := hw.Write([]byte(delta)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	time.Sleep(70 * time.Millisecond)

	if ev := lastKeepAliveFrame(t, rec.String()); !strings.HasPrefix(ev.Response.ID, "resp_keepalive_") {
		t.Errorf("identity-less delta rewrote the keep-alive identity: %q", ev.Response.ID)
	}

	created := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":9,\"response\":{\"id\":\"resp_upstream_1\",\"object\":\"response\",\"created_at\":1767000000,\"status\":\"in_progress\",\"model\":\"gpt-5-codex\"}}\n\n"
	if _, err := hw.Write([]byte(created)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	time.Sleep(70 * time.Millisecond)

	ev := lastKeepAliveFrame(t, rec.String())
	if ev.Response.ID != "resp_upstream_1" {
		t.Errorf("response.id = %q, want resp_upstream_1", ev.Response.ID)
	}
	if ev.Response.CreatedAt != 1767000000 {
		t.Errorf("response.created_at = %v, want 1767000000", ev.Response.CreatedAt)
	}
	if ev.Response.Model != "gpt-5-codex" {
		t.Errorf("response.model = %q, want gpt-5-codex", ev.Response.Model)
	}
	if ev.Sequence != 9 {
		t.Errorf("sequence_number = %d, want 9", ev.Sequence)
	}
}

// The identity is only taken from a whole data: line. A frame split across
// writes must never be spliced or half-read: the keep-alive stays synthetic
// until the line completes, and no malformed frame reaches the client.
func TestResponsesKeepAlive_SplitFrameIsNeverHalfRead(t *testing.T) {
	ctx := translator.WithClientFormat(context.Background(), translator.ClientFormatResponses)
	ctx = translator.WithRequestedModel(ctx, "gpt-5-codex")
	rec := &mockResponseWriter{}
	hw := NewHeartbeatWriter(ctx, rec, 20*time.Millisecond)
	defer hw.Close()

	created := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":3,\"response\":{\"id\":\"resp_split\",\"object\":\"response\",\"created_at\":1767000001,\"status\":\"in_progress\",\"model\":\"gpt-5-codex\"}}\n\n"
	cut := len(created) / 2
	if _, err := hw.Write([]byte(created[:cut])); err != nil {
		t.Fatalf("Write first half: %v", err)
	}
	time.Sleep(70 * time.Millisecond)

	if ev := lastKeepAliveFrame(t, rec.String()); !strings.HasPrefix(ev.Response.ID, "resp_keepalive_") {
		t.Errorf("half-written line adopted an identity: %q", ev.Response.ID)
	}

	if _, err := hw.Write([]byte(created[cut:])); err != nil {
		t.Fatalf("Write second half: %v", err)
	}
	time.Sleep(70 * time.Millisecond)

	ev := lastKeepAliveFrame(t, rec.String())
	if ev.Response.ID != "resp_split" {
		t.Errorf("response.id = %q, want resp_split", ev.Response.ID)
	}
	if ev.Response.CreatedAt != 1767000001 {
		t.Errorf("response.created_at = %v, want 1767000001", ev.Response.CreatedAt)
	}
	// The client-visible bytes are the two writes plus the keep-alives; no
	// frame reordering or splicing of the split line is allowed.
	out := rec.String()
	if !strings.HasPrefix(out, created[:cut]) {
		t.Errorf("client stream does not start with the first half verbatim: %q", out[:min(len(out), 64)])
	}
	if !strings.Contains(out, created[cut:]) {
		t.Errorf("client stream is missing the second half verbatim: %q", out)
	}
}

// Negative control: every lane that is not /v1/responses — Chat Completions
// and the Claude Messages lanes alike — keeps the byte-identical
// ": keep-alive" comment heartbeat.
func TestHeartbeatWriter_NonResponsesLanesKeepComment(t *testing.T) {
	contexts := map[string]context.Context{
		"chat default":  context.Background(),
		"chat explicit": translator.WithClientFormat(context.Background(), translator.ClientFormatChat),
	}
	for name, ctx := range contexts {
		t.Run(name, func(t *testing.T) {
			rec := &mockResponseWriter{}
			hw := NewHeartbeatWriter(ctx, rec, 20*time.Millisecond)
			defer hw.Close()

			time.Sleep(60 * time.Millisecond)

			out := rec.String()
			frame, _, _ := strings.Cut(out, "\n\n")
			if frame != ": keep-alive" {
				t.Errorf("keep-alive frame = %q, want \": keep-alive\"", frame)
			}
			if strings.Contains(out, "event:") {
				t.Errorf("non-Responses lane must not emit an SSE event: %q", out)
			}
		})
	}
}
