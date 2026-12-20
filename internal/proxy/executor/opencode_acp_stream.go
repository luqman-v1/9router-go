package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"9router/proxy/internal/acp"
	"9router/proxy/internal/acp/opencode"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// opencodeACPStream holds the state of one streamed opencode-acp turn.
type opencodeACPStream struct {
	req        *Request
	opts       opencode.TurnOptions
	model      string
	prompt     []acp.PromptBlock
	responseID string
	created    int64

	hw      *proxy.HeartbeatWriter
	flusher http.Flusher
	opened  bool

	sessionKey string
	claude     bool
	bridge     *ResponsesBridge

	text      string
	thinking  string
	toolCalls []map[string]any
}

// open writes the SSE headers once, on the first frame.
func (s *opencodeACPStream) open() {
	if !s.opened {
		s.opened = true
		s.flusher = proxy.WriteSSEHeaders(s.hw)
	}
}

// emit writes one OpenAI chunk, translating it for a Claude client and
// feeding the Responses bridge when the client speaks that shape.
func (s *opencodeACPStream) emit(chunk map[string]any) error {
	markTTFT(s.req.TTFT, s.req.StartTime)
	b, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	if s.bridge != nil {
		s.bridge.Feed(b)
		return s.bridge.Err()
	}
	frame := fmt.Appendf(nil, "data: %s\n\n", b)
	if s.claude {
		translated, terr := translator.TranslateOpenAIToClaudeStreamSession(s.sessionKey, b)
		if terr != nil {
			return terr
		}
		if translated != nil {
			frame = translated
		}
	}
	s.open()
	if _, werr := s.hw.Write(frame); werr != nil {
		return werr
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
	return nil
}

// base builds one chat.completion.chunk envelope.
func (s *opencodeACPStream) base(choices []map[string]any) map[string]any {
	return map[string]any{
		"id": s.responseID, "object": "chat.completion.chunk",
		"created": s.created, "model": s.model, "choices": choices,
	}
}

// pump runs the turn, emitting the answer as it arrives, and closes the
// stream.
func (s *opencodeACPStream) pump(ctx context.Context) error {
	first := true
	streamErr := opencode.RunTurn(ctx, s.opts, s.model, s.prompt, func(ev opencode.TurnEvent) {
		s.onEvent(ev, &first)
	})
	if streamErr != nil {
		return s.fail(streamErr)
	}
	return s.finish()
}

// onEvent mirrors one turn event into the stream.
func (s *opencodeACPStream) onEvent(ev opencode.TurnEvent, first *bool) {
	switch ev.Kind {
	case acp.UpdateText:
		s.text += ev.Text
		if ev.Text != "" {
			if *first {
				markTTFT(s.req.TTFT, s.req.StartTime)
			}
			*first = false
			_ = s.emit(s.base([]map[string]any{{"index": 0, "delta": map[string]any{"content": ev.Text}, "finish_reason": nil}}))
		}
	case acp.UpdateThinking:
		s.thinking += ev.Text
		if ev.Text != "" {
			_ = s.emit(s.base([]map[string]any{{"index": 0, "delta": map[string]any{"reasoning_content": ev.Text}, "finish_reason": nil}}))
			*first = false
		}
	case acp.UpdateToolCall:
		if ev.ToolCall != nil {
			s.toolCalls = append(s.toolCalls, map[string]any{
				"id":   ev.ToolCall.ID,
				"type": "function",
				"function": map[string]any{
					"name":      ev.ToolCall.Name,
					"arguments": string(ev.ToolCall.Input),
				},
			})
		}
	}
	if s.req.ResponseBuf != nil && ev.Text != "" {
		_, _ = s.req.ResponseBuf.Write([]byte(ev.Text))
	}
}

// fail reports a turn failure. Nothing on the wire yet means the failure can
// still be a status the router can act on; once a frame is out, the error
// travels in-band.
func (s *opencodeACPStream) fail(err error) error {
	if !s.opened {
		_ = s.hw.Close()
		return opencodeACPError(err)
	}
	status, message := proxy.ClassifyStreamAbort(err)
	format := proxy.SSEFormatOpenAI
	if s.claude {
		format = proxy.SSEFormatClaude
	}
	_, _ = s.hw.Write(proxy.BuildStreamErrorBytes(status, message, format))
	if s.claude {
		translator.ClearStreamState(s.sessionKey)
	}
	_ = s.hw.Close()
	return nil // error already delivered in-band
}

// finish emits the tool calls and the finish reason, then closes the stream.
func (s *opencodeACPStream) finish() error {
	finish := "stop"
	if len(s.toolCalls) > 0 {
		finish = "tool_calls"
		// Emit one delta per call with a stable index.
		for i, tc := range s.toolCalls {
			item := map[string]any{"index": i, "id": tc["id"], "type": "function", "function": tc["function"]}
			if err := s.emit(s.base([]map[string]any{{"index": 0, "delta": map[string]any{"tool_calls": []map[string]any{item}}, "finish_reason": nil}})); err != nil {
				return err
			}
		}
	}
	if err := s.emit(s.base([]map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": finish}})); err != nil {
		return err
	}
	if s.bridge != nil {
		// A Responses client waits for response.completed, not [DONE].
		s.bridge.StopCompletionWatchdog()
		s.bridge.Close()
		return s.hw.Close()
	}
	if s.claude {
		// The Claude stream ends with message_delta and message_stop, which
		// the translator emits with the finish reason. Ensure closure even
		// if no finish chunk carried one, or the client waits forever.
		if end := translator.EnsureStreamClosed(s.sessionKey); len(end) > 0 {
			if _, err := s.hw.Write(end); err != nil {
				return err
			}
		}
		translator.ClearStreamState(s.sessionKey)
		return s.hw.Close()
	}
	if _, err := s.hw.Write([]byte("data: [DONE]\n\n")); err != nil {
		return err
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
	return s.hw.Close()
}
