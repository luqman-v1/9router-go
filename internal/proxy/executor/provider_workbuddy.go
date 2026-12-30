package executor

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"

	"9router/proxy/internal/proxy"
)

// WorkBuddy (Tencent) chat lane (upstream decolua/9router 91c02d64,
// open-sse/executors/workbuddy.js).
//
// WorkBuddy is OpenAI-compatible but rejects the shapes the generic pipeline
// produces: channel-attribution headers, non-streaming requests, and agent
// client identities/sequences. The lane wraps the standard forward with the
// gateway's body repairs (workbuddy_history.go, workbuddy_schema.go), the
// derived attribution headers (workbuddy_headers.go) and stream=true, so
// reasoning replay and the standard SSE handling still run.
func ForwardWorkBuddy(w http.ResponseWriter, req *Request) error {
	var envelope map[string]any
	if err := json.Unmarshal(req.Body, &envelope); err != nil {
		return fmt.Errorf("transform workbuddy body: %w", err)
	}
	repaired := repairWorkbuddyHistory(sanitizeWorkbuddyBody(envelope))
	// ForwardOpenAI only selects Accept; the body is sent unchanged.
	repaired["stream"] = true
	body, err := marshalStable(repaired)
	if err != nil {
		return fmt.Errorf("marshal workbuddy body: %w", err)
	}

	cfg := req.Config
	if cfg != nil {
		headers := make(map[string]string, len(cfg.StaticHeaders)+6)
		for k, v := range cfg.StaticHeaders {
			headers[k] = v
		}
		// The registry map carries the per-request attribution values as
		// placeholders-free entries already; the derived ones ride here.
		derived := map[string]any{}
		withWorkbuddyHeaders(derived, repaired)
		for k, v := range derived {
			if s, ok := v.(string); ok {
				headers[k] = s
			}
		}
		cfgCopy := *cfg
		cfgCopy.StaticHeaders = headers
		cfg = &cfgCopy
	}

	// WorkBuddy is streaming-only: a non-stream request is rejected upstream.
	resp, err := proxy.ForwardOpenAI(req.Ctx, req.Client, cfg, req.APIKey, body, true)
	if err != nil {
		return fmt.Errorf("ForwardWorkBuddy: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := upstreamStatusError(resp); err != nil {
		return err
	}
	if req.IsStream {
		return execSSEStream(w, resp.Body, req)
	}
	// A non-streaming client still gets its document: the upstream stream is
	// aggregated by the same reader the streaming path uses.
	return jsonResponse(req.Ctx, w, resp.Body, req.TranslateResp, req.ResponseBuf)
}
