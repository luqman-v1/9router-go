package executor

import (
	"context"
	"net/http"

	"9router/proxy/internal/acp"
	"9router/proxy/internal/acp/opencode"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// runOpenCodeACPStream runs the turn and writes it to the client as an OpenAI
// stream.
func runOpenCodeACPStream(
	ctx context.Context,
	w http.ResponseWriter,
	req *Request,
	opts opencode.TurnOptions,
	model string,
	prompt []acp.PromptBlock,
	responseID string,
	created int64,
) error {
	s := &opencodeACPStream{
		req:        req,
		opts:       opts,
		model:      model,
		prompt:     prompt,
		responseID: responseID,
		created:    created,
		hw:         proxy.NewHeartbeatWriter(ctx, w, 0),
		sessionKey: translator.NewSessionKey("opencode-acp-stream"),
		claude:     req.TranslateResp,
	}
	if translator.NeedsResponsesBridge(ctx) {
		s.bridge = NewResponsesBridge(
			translator.RequestedModelFromContext(ctx),
			translator.CustomToolNamesFrom(ctx),
			func(frame []byte) error {
				s.open()
				if req.ResponseBuf != nil {
					_, _ = req.ResponseBuf.Write(frame)
				}
				if _, err := s.hw.Write(frame); err != nil {
					return err
				}
				if s.flusher != nil {
					s.flusher.Flush()
				}
				return nil
			},
		)
	}
	if err := s.emit(s.base([]map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil}})); err != nil {
		return err
	}
	return s.pump(ctx)
}
