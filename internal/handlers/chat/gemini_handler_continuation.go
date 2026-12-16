package chat

import (
	"9router/proxy/internal/log"
	"bufio"
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
)

// isLongDecodeModel reports whether a model supports long-decode
// continuation hops. Currently only Gemini 4 Hydrogen models have the
// continuationToken mechanism.
func isLongDecodeModel(modelName string) bool {
	return strings.Contains(strings.ToLower(modelName), "hydrogen")
}

// followLongDecodeContinuation follows finishReason=CONTINUATION responses by
// chaining requests with continuationToken until the response is complete or
// maxLongDecodeHops is reached. It returns the final *http.Response and an
// error. On error the caller should return the error directly.
func (h *ChatHandler) followLongDecodeContinuation(
	ctx context.Context,
	httpClient *http.Client,
	cfg *providers.ProviderConfig,
	apiKey string,
	body []byte,
	modelName string,
	projectID string,
	resp *http.Response,
	translateResp bool,
	metrics *streamMetrics,
) (*http.Response, error) {
	for hop := 0; hop < maxLongDecodeHops; hop++ {
		// Read the response body.
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("long-decode: read response body: %w", readErr)
		}

		// Unwrap the Antigravity envelope if present.
		inner := translator.UnwrapAntigravityResponse(raw)

		// Check for finishReason CONTINUATION with a continuationToken.
		var geminiResp struct {
			Candidates []struct {
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			ContinuationToken string `json:"continuationToken"`
		}
		if jsonErr := json.Unmarshal(inner, &geminiResp); jsonErr != nil {
			// Cannot parse: treat as complete, return the original body.
			return &http.Response{
				StatusCode: resp.StatusCode,
				Header:     resp.Header,
				Body:       io.NopCloser(bytes.NewReader(raw)),
			}, nil
		}

		finished := false
		for _, c := range geminiResp.Candidates {
			if c.FinishReason != "" && c.FinishReason != "CONTINUATION" {
				finished = true
				break
			}
		}
		if geminiResp.ContinuationToken == "" || finished {
			// No continuation needed: return the response as-is.
			return &http.Response{
				StatusCode: resp.StatusCode,
				Header:     resp.Header,
				Body:       io.NopCloser(bytes.NewReader(raw)),
			}, nil
		}

		log.Info("gemini", "long-decode continuation hop", "hop", hop+1, "model", modelName)

		// Build the continuation request by injecting the continuationToken.
		contReq, buildErr := buildContinuationRequest(body, geminiResp.ContinuationToken)
		if buildErr != nil {
			log.Warn("gemini", "long-decode: build continuation request failed", "error", buildErr)
			return &http.Response{
				StatusCode: resp.StatusCode,
				Header:     resp.Header,
				Body:       io.NopCloser(bytes.NewReader(raw)),
			}, nil
		}

		// Forward the continuation request.
		nextResp, fwdErr := proxy.ForwardGemini(ctx, httpClient, cfg, apiKey, contReq, false, projectID, modelName, func() string {
			if key := requestKeyFromContext(ctx); key != nil {
				return key.ID
			}
			return ""
		}())
		if fwdErr != nil {
			log.Warn("gemini", "long-decode: forward continuation failed", "hop", hop+1, "error", fwdErr)
			return &http.Response{
				StatusCode: resp.StatusCode,
				Header:     resp.Header,
				Body:       io.NopCloser(bytes.NewReader(raw)),
			}, nil
		}

		// Accumulate the response body for the next iteration.
		resp = nextResp

		// Check if this is the last hop.
		if hop == maxLongDecodeHops-1 {
			log.Info("gemini", "long-decode: reached max hops", "hops", maxLongDecodeHops, "model", modelName)
		}
	}

	// We exited the loop without returning; read the final response and return it.
	if resp != nil {
		return resp, nil
	}
	return nil, fmt.Errorf("long-decode: no response after %d hops", maxLongDecodeHops)
}

// buildContinuationRequest injects the continuationToken into the request body
// at the appropriate location. For Gemini native (non-Antigravity) requests
// the token goes at the top level; for Antigravity requests it goes at
// request.continuationToken.
func buildContinuationRequest(body []byte, token string) (string, error) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return "", fmt.Errorf("parse request body: %w", err)
	}

	// Antigravity envelope: {project, model, request: {..., continuationToken}}
	if _, hasRequest := m["request"]; hasRequest {
		if reqMap, ok := m["request"].(map[string]any); ok {
			reqMap["continuationToken"] = token
			m["request"] = reqMap
		}
	} else {
		// Plain Gemini request: continuationToken at top level.
		m["continuationToken"] = token
	}

	out, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("marshal continuation request: %w", err)
	}
	return string(out), nil
}

// longDecodeHopOutputTokens is the output a single generateContent /
// streamGenerateContent call can return (upstream GEMINI_HOP_OUTPUT_TOKENS).
// A caller asking for more than that is the request the continuation hops
// exist for.
const longDecodeHopOutputTokens = 65536

// wantsLongDecodeStream reports whether a streaming request should follow
// continuation hops: the model supports long decode and the caller asked for
// more output than a single hop can return (upstream wantsGeminiLongDecode).
func wantsLongDecodeStream(modelName string, body []byte) bool {
	if !isLongDecodeModel(modelName) {
		return false
	}
	var req struct {
		MaxTokens           *int `json:"max_tokens"`
		MaxCompletionTokens *int `json:"max_completion_tokens"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return false
	}
	for _, budget := range []*int{req.MaxTokens, req.MaxCompletionTokens} {
		if budget != nil && *budget > longDecodeHopOutputTokens {
			return true
		}
	}
	return false
}

// addGeminiUsage sums the numeric usageMetadata fields of a hop onto the totals
// of the hops before it; a non-numeric field keeps the latest value (upstream
// addGeminiUsage). This harness's json decodes every number as float64, so
// float64 is the only spelling a summed field can arrive in.
func addGeminiUsage(total, usage map[string]any) map[string]any {
	if len(usage) == 0 {
		return total
	}
	out := make(map[string]any, len(total)+len(usage))
	for k, v := range total {
		out[k] = v
	}
	for k, v := range usage {
		if n, ok := v.(float64); ok {
			if previous, ok := out[k].(float64); ok {
				out[k] = previous + n
				continue
			}
		}
		out[k] = v
	}
	return out
}

// unwrapGeminiSSEFrame returns the Gemini response inside an Antigravity
// envelope ({"response": {...}}) and reports whether the frame was wrapped.
func unwrapGeminiSSEFrame(frame map[string]any) (map[string]any, bool) {
	if _, ok := frame["candidates"]; ok {
		return frame, false
	}
	if resp, ok := frame["response"].(map[string]any); ok {
		return resp, true
	}
	return frame, false
}

// appendSSELine restores the newline the line reader strips.
func appendSSELine(line []byte) []byte {
	out := make([]byte, 0, len(line)+1)
	out = append(out, line...)
	return append(out, '\n')
}

// longDecodeStream relays one long-decode turn to the client: every hop is its
// own upstream stream, joined into a single model turn (upstream
// continueGeminiStream).
//
//   - A hop ending with finishReason CONTINUATION plus a continuationToken has
//     that finishReason stripped — the translator keeps the turn open — and the
//     token is re-sent as the next hop.
//   - Each hop's usageMetadata is offset by the totals of the hops before it,
//     so the client's final usage frame carries the sum of every hop.
//   - A hop that fails, aborts, or reaches the hop cap closes the turn as a
//     truncated MAX_TOKENS finish carrying the summed usage.
type longDecodeStream struct {
	ctx       context.Context
	client    *http.Client
	cfg       *providers.ProviderConfig
	apiKey    string
	apiKeyID  string
	body      string
	modelName string
	projectID string

	src  io.ReadCloser
	scan *bufio.Reader
	buf  []byte
	eof  bool

	pendingToken string
	usageBase    map[string]any
	hopUsage     map[string]any
	wrapped      bool
	hops         int
}

// newLongDecodeStream starts the follower on the first hop's response body.
func newLongDecodeStream(ctx context.Context, httpClient *http.Client, cfg *providers.ProviderConfig, apiKey, apiKeyID, body, modelName, projectID string, first *http.Response) *longDecodeStream {
	s := &longDecodeStream{
		ctx:       ctx,
		client:    httpClient,
		cfg:       cfg,
		apiKey:    apiKey,
		apiKeyID:  apiKeyID,
		body:      body,
		modelName: modelName,
		projectID: projectID,
		src:       first.Body,
		hops:      1,
	}
	s.scan = bufio.NewReader(s.src)
	return s
}

// Read relays the transformed SSE bytes of the current hop, then the next
// hop's bytes after it.
func (s *longDecodeStream) Read(p []byte) (int, error) {
	for len(s.buf) == 0 {
		if s.eof {
			return 0, io.EOF
		}
		if err := s.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

// fill buffers one transformed line, or advances to the next hop when the
// current hop's stream ended. It returns an error only when it buffered
// nothing.
func (s *longDecodeStream) fill() error {
	for {
		line, err := s.scan.ReadBytes('\n')
		if len(line) > 0 {
			s.buf = append(s.buf, s.transformLine(line)...)
			return nil
		}
		if !errors.Is(err, io.EOF) {
			return err
		}
		_ = s.src.Close()
		if s.pendingToken == "" {
			s.eof = true
			return io.EOF
		}
		token := s.pendingToken
		s.pendingToken = ""
		if s.hops >= maxLongDecodeHops || s.ctx.Err() != nil {
			log.Info("gemini", "long-decode: stream hop cap reached", "hops", s.hops, "model", s.modelName)
			return s.truncated()
		}
		next, fwdErr := proxy.ForwardGeminiContinuation(s.ctx, s.client, s.cfg, s.apiKey, s.body, token, true, s.projectID, s.modelName, s.apiKeyID)
		if fwdErr != nil {
			log.Warn("gemini", "long-decode: stream continuation hop failed", "hop", s.hops+1, "error", fwdErr)
			return s.truncated()
		}
		if !strings.HasPrefix(strings.ToLower(next.Header.Get("Content-Type")), "text/event-stream") {
			log.Warn("gemini", "long-decode: stream continuation hop not an event stream", "hop", s.hops+1, "status", next.StatusCode)
			_ = next.Body.Close()
			return s.truncated()
		}
		// The next hop's usage rides on top of every hop before it.
		s.usageBase = addGeminiUsage(s.usageBase, s.hopUsage)
		s.hopUsage = nil
		s.src = next.Body
		s.scan = bufio.NewReader(s.src)
		s.hops++
	}
}

// transformLine rewrites one SSE line: a data frame is unwrapped, its
// continuationToken stripped, its intermediate CONTINUATION finish hidden, and
// its usageMetadata offset by the hops before it. Anything else — comments,
// blank lines, [DONE], unparseable payloads — passes through untouched.
func (s *longDecodeStream) transformLine(line []byte) []byte {
	trimmed := bytes.TrimRight(line, "\r\n")
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return appendSSELine(trimmed)
	}
	payload := bytes.TrimSpace(trimmed[len("data:"):])
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return appendSSELine(trimmed)
	}
	var frame map[string]any
	if err := json.Unmarshal(payload, &frame); err != nil || frame == nil {
		return appendSSELine(trimmed)
	}
	resp, wrapped := unwrapGeminiSSEFrame(frame)
	if wrapped {
		s.wrapped = true
	}
	if cands, ok := resp["candidates"].([]any); ok && len(cands) > 0 {
		if cand, ok := cands[0].(map[string]any); ok {
			reason, _ := cand["finishReason"].(string)
			// Only a CONTINUATION finish starts the next hop: a mid-hop
			// checkpoint token never does, because its chunks are already
			// forwarded and a gateway cannot rewind to them.
			token := ""
			if reason == "CONTINUATION" {
				token, _ = cand["continuationToken"].(string)
				if token == "" {
					token, _ = resp["continuationToken"].(string)
				}
			}
			switch {
			case token != "":
				s.pendingToken = token
				// Hide the intermediate finish so the translator keeps the turn open.
				delete(cand, "finishReason")
			case reason == "CONTINUATION":
				cand["finishReason"] = "MAX_TOKENS"
			}
			delete(cand, "continuationToken")
		}
	}
	delete(resp, "continuationToken")
	if usage, ok := resp["usageMetadata"].(map[string]any); ok {
		s.hopUsage = usage
		resp["usageMetadata"] = addGeminiUsage(s.usageBase, usage)
	}
	out, err := json.Marshal(frame, json.Deterministic(true))
	if err != nil {
		return appendSSELine(trimmed)
	}
	return append(append([]byte("data: "), out...), '\n')
}

// truncated closes the turn as MAX_TOKENS: a hop that failed, aborted, or hit
// the cap ends the answer truncated rather than silently (upstream
// truncatedFinish).
func (s *longDecodeStream) truncated() error {
	s.eof = true
	resp := map[string]any{"candidates": []any{map[string]any{"finishReason": "MAX_TOKENS", "index": 0}}}
	if usage := addGeminiUsage(s.usageBase, s.hopUsage); len(usage) > 0 {
		resp["usageMetadata"] = usage
	}
	frame := resp
	if s.wrapped {
		frame = map[string]any{"response": resp}
	}
	out, err := json.Marshal(frame, json.Deterministic(true))
	if err != nil {
		return err
	}
	s.buf = append(s.buf, "data: "...)
	s.buf = append(s.buf, out...)
	s.buf = append(s.buf, '\n', '\n')
	return nil
}

// Close releases the current hop's body. The handler's own defer closes the
// first hop's body again, which an http response body makes a no-op.
func (s *longDecodeStream) Close() error {
	if s.src == nil {
		return nil
	}
	return s.src.Close()
}
