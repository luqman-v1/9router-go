package executor

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/proxy"
)

// codexHandshakeEventTypes are Responses stream events that carry no generated
// output. Holding them keeps the downstream stream uncommitted, so an overload
// rejection inside the HTTP 200 handshake can still fail over to another
// account before any byte reaches the client — upstream decolua/9router
// 6677f5ab (CODEX_SSE_BOOTSTRAP_MAX_EVENTS).
var codexHandshakeEventTypes = map[string]bool{
	"response.created":        true,
	"response.in_progress":    true,
	"codex.rate_limits":       true,
	"codex.response.metadata": true,
}

const (
	maxCodexBootstrapEvents = 16
	maxCodexBootstrapBytes  = 64 * 1024
)

// codexOverloadPayload reports whether a lowercased SSE payload is an
// overload/capacity rejection worth failing over on: upstream's retry set
// (server_is_overloaded / service_unavailable_error) plus its account-fallback
// set (model_at_capacity / "selected model is at capacity" / overloaded).
func codexOverloadPayload(lower string) bool {
	return strings.Contains(lower, "server_is_overloaded") ||
		strings.Contains(lower, "service_unavailable_error") ||
		strings.Contains(lower, "model_at_capacity") ||
		strings.Contains(lower, "at capacity") ||
		strings.Contains(lower, "overloaded")
}

// peekCodexBootstrap reads upstream until the first Responses event that can
// carry generated output (or the handshake window is exhausted) and returns a
// reader replaying every byte consumed. An overload error inside the window
// returns a 503 UpstreamError so the account loop rotates before the client
// stream is committed; any other in-band failure releases the stream untouched
// and is forwarded in-band by the normal handler.
func peekCodexBootstrap(r io.Reader) (io.Reader, error) {
	var held bytes.Buffer
	tee := io.TeeReader(r, &held)
	handshakes := 0
	var refusal error
	err := proxy.ScanStreamEvents(tee, func(ev proxy.SSEEvent) bool {
		if _, msg, found := proxy.DetectInbandSSEError(ev.Data); found || ev.Event == "error" {
			if codexOverloadPayload(strings.ToLower(string(ev.Data))) {
				if msg == "" {
					msg = proxy.InbandStreamErrorMessage
				}
				refusal = &proxy.UpstreamError{StatusCode: http.StatusServiceUnavailable, Body: []byte(msg)}
			}
			// Overload refuses (fail over); anything else releases untouched.
			return false
		}
		if ev.Event == "" {
			// Unlabelled frames carry the event type in the payload.
			var head struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(ev.Data, &head); err == nil {
				ev.Event = head.Type
			}
		}
		if codexHandshakeEventTypes[ev.Event] && handshakes < maxCodexBootstrapEvents && held.Len() < maxCodexBootstrapBytes {
			handshakes++
			return true // handshake carries no output: keep the peek open
		}
		return false // first output-carrying event (or bound reached): release
	})
	if refusal != nil {
		return nil, refusal
	}
	if err != nil {
		return nil, err
	}
	return io.MultiReader(bytes.NewReader(held.Bytes()), r), nil
}
