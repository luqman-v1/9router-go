package executor

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// geminiStream replays a live Gemini-native SSE body as OpenAI chunks.
// Served from here by ForwardOpencodeGo's gemini route; the antigravity path
// streams through the chat handler instead (forwardGeminiNativeRequest),
// which unwraps the {"response": ...} envelope per frame.
func geminiStream(w http.ResponseWriter, upstream io.Reader, ctx context.Context, req *Request) error {
	hw := proxy.NewHeartbeatWriter(ctx, w, 0)
	defer hw.Close()
	flusher := proxy.WriteSSEHeaders(hw)
	startTime := time.Time{}
	if req != nil && !req.StartTime.IsZero() {
		startTime = req.StartTime
	}
	state := &translator.GeminiStreamState{SessionID: handlerutil.GetSessionID(ctx), APIKeyId: req.APIKeyID}
	return proxy.ScanStream(upstream, func(chunk []byte) {
		cs := strings.TrimSpace(string(chunk))
		if cs == "" || cs == "[DONE]" || cs == "data: [DONE]" {
			return
		}
		body := chunk
		if strings.HasPrefix(cs, "data:") {
			body = []byte(strings.TrimSpace(strings.TrimPrefix(cs, "data:")))
		}
		oc, err := translator.TranslateGeminiChunkToOpenAI(body, state)
		if err != nil || oc == nil {
			return
		}
		if startTime.IsZero() {
			startTime = time.Now()
		}
		markTTFT(req.TTFT, startTime)
		if req != nil && req.ResponseBuf != nil {
			_, _ = req.ResponseBuf.Write(oc)
		}
		hw.Write(oc)
		hw.Write([]byte("\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	})
}

func geminiNonStream(ctx context.Context, w http.ResponseWriter, upstream io.Reader) error {
	body, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return err
	}
	// A provider that answers 200 with its own error envelope must reach the
	// fallback layer as a failure carrying the provider's reason, not as an
	// empty completion (an unusable body is the only thing this lane can
	// report, and the message is what makes it diagnosable).
	if err := proxy.InbandErrorFailure(body); err != nil {
		return err
	}
	// The shared converter is the one the streaming lane and every other
	// Gemini lane use, so finishReason rides geminiFinishToOpenAI and tool
	// calls survive the hop instead of being dropped as blank text.
	converted, _, err := translator.TranslateGeminiResponseToOpenAI(body)
	if err != nil {
		return proxy.UpstreamFailure(http.StatusBadGateway,
			"upstream returned an unusable Gemini response with status 200: "+err.Error())
	}
	// Same gate jsonResponse and handleJSONResponse run: an empty, unparseable
	// or answer-less 200 body becomes the 502 the combo loop rotates on, so
	// this lane no longer writes a 200 the client reads as an empty answer.
	if err := proxy.EmptyUpstreamError(converted); err != nil && !proxy.EmptyCompletionAllowed(ctx) {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(converted)
	return nil
}
