package executor

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

func geminiStoreScope(ctx context.Context, req *Request, wireModel string) (sessionID, sigModel, apiKeyID string) {
	sigModel = wireModel
	if req != nil {
		sessionID, apiKeyID = req.SessionID, req.APIKeyID
		if sigModel == "" {
			sigModel = req.ModelName
		}
	}
	if ctx != nil {
		if s := handlerutil.GetSessionID(ctx); s != "" {
			sessionID = s
		}
		if apiKeyID == "" {
			if k := middleware.AuthenticatedApiKeyFromContext(ctx); k != nil {
				apiKeyID = k.ID
			}
		}
		if sigModel == "" {
			sigModel = translator.RequestedModelFromContext(ctx)
		}
	}
	return sessionID, sigModel, apiKeyID
}

func geminiStream(w http.ResponseWriter, upstream io.Reader, ctx context.Context, req *Request, wireModel ...string) error {
	hw := proxy.NewHeartbeatWriter(ctx, w, 0)
	defer hw.Close()
	flusher := proxy.WriteSSEHeaders(hw)
	startTime := time.Time{}
	if req != nil && !req.StartTime.IsZero() {
		startTime = req.StartTime
	}
	var resolved string
	if len(wireModel) > 0 {
		resolved = wireModel[0]
	}
	sessionID, sigModel, apiKeyID := geminiStoreScope(ctx, req, resolved)
	state := &translator.GeminiStreamState{SessionID: sessionID, SignatureModel: sigModel, APIKeyId: apiKeyID}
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
		if req != nil {
			markTTFT(req.TTFT, startTime)
			if req.ResponseBuf != nil {
				_, _ = req.ResponseBuf.Write(oc)
			}
		}
		hw.Write(oc)
		hw.Write([]byte("\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	})
}

func geminiNonStream(ctx context.Context, w http.ResponseWriter, upstream io.Reader) error {
	return geminiNonStreamWithRequest(ctx, w, upstream, nil, "")
}

func geminiNonStreamWithRequest(ctx context.Context, w http.ResponseWriter, upstream io.Reader, req *Request, wireModel string) error {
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
	sessionID, sigModel, apiKeyID := geminiStoreScope(ctx, req, wireModel)
	converted, _, err := translator.TranslateGeminiResponseToOpenAIWithSession(body, sessionID, sigModel, apiKeyID)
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
