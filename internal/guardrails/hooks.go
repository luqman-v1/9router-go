package guardrails

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
)

// Operator HTTP hooks (issue #2715): the LiteLLM custom-callback surface
// adapted to a single Go binary. LiteLLM loads embedded Python callbacks;
// here the operator names URLs in settings, and the gateway POSTs the request
// (or response) JSON to them around every dispatch.
//
// Contract: a pre-call hook may reject (its 4xx status and body are relayed to
// the client, the upstream is never dialed) or pass through (200, optionally
// rewriting the request body); a post-call hook may observe or rewrite the
// buffered response. Every call is timeout-bounded. Hooks fail open by
// default — a dead endpoint never breaks a request — and a hook marked
// blocking turns its own infrastructure failure into a 503 instead.
//
// The stage travels on the context the way the resolved policy does, so the
// request side runs it before dispatch and the executor picks the post-call
// stage up where it writes (openai_response.go), covering every provider lane
// without threading config through each writer.

const (
	hookStagePreCall  = "pre_call"
	hookStagePostCall = "post_call"

	defaultHookTimeoutMs = 5000
	maxHookTimeoutMs     = 30000
)

// hookHTTPClient is shared by every hook call: one pooled transport, no
// client-level timeout because each call bounds itself with its own context.
var hookHTTPClient = &http.Client{Transport: proxy.NewSafeTransport()}

// hookContextKey carries the request's resolved hook stage.
type hookContextKey struct{}

// HookStage is one request's resolved hook configuration: the two operator
// lists plus the correlation fields every payload carries. Chat resolves it
// once per attempt and installs it here; the executor reads it back where it
// writes the answer.
type HookStage struct {
	Pre, Post []db.HookConfig
	// Model is the resolved wire model of this attempt; RequestID and
	// APIKeyID correlate the payload with the request's logs.
	Model, RequestID, APIKeyID string
}

// WithHookStage installs the stage on the request context.
func WithHookStage(ctx context.Context, stage *HookStage) context.Context {
	return context.WithValue(ctx, hookContextKey{}, stage)
}

// HookStageFromContext returns the request's hook stage, or nil when the
// caller resolved none (no hooks configured). A nil context — executor tests
// pass them — resolves to nil the same way.
func HookStageFromContext(ctx context.Context) *HookStage {
	if ctx == nil {
		return nil
	}
	stage, _ := ctx.Value(hookContextKey{}).(*HookStage)
	return stage
}

// empty reports whether the stage has any hook to call.
func (s *HookStage) empty() bool {
	return s == nil || (len(s.Pre) == 0 && len(s.Post) == 0)
}

// RunPre applies the pre-call stage to the body about to be dispatched. Hooks
// run in settings order and each sees the previous one's mutation. The error
// is a *HookRejection when the stage refused the request.
func (s *HookStage) RunPre(ctx context.Context, body []byte) ([]byte, error) {
	if s.empty() || len(s.Pre) == 0 {
		return body, nil
	}
	return s.runStage(ctx, hookStagePreCall, s.Pre, body)
}

// RunPost applies the post-call stage to the buffered response body. It sits
// after the guardrail pass, so a hook sees the model's own words, and before
// the client dialect is rendered.
func (s *HookStage) RunPost(ctx context.Context, body []byte) ([]byte, error) {
	if s.empty() || len(s.Post) == 0 {
		return body, nil
	}
	return s.runStage(ctx, hookStagePostCall, s.Post, body)
}

// HookRejection marks an answer the hook stage produced: either the hook's
// own 4xx verdict or a blocking hook's failure. It unwraps to a
// *proxy.UpstreamError so every existing writer relays the status and body
// unchanged, and the fallback loops treat it as terminal (IsHookRejection) so
// a hook verdict neither parks accounts nor replays the request at the next
// member — the hook already said no.
type HookRejection struct {
	ue *proxy.UpstreamError
}

func (e *HookRejection) Error() string { return e.ue.Error() }

func (e *HookRejection) Unwrap() error { return e.ue }

// IsHookRejection reports whether err is a hook stage's answer, which is
// final for the whole turn the way a guardrail block is.
func IsHookRejection(err error) bool {
	var hr *HookRejection
	return errors.As(err, &hr)
}

// hookEnvelope is the JSON a hook endpoint receives. The body rides as raw
// JSON — the hook inspects exactly what would be dispatched (or answered),
// and a mutation is its own body back.
type hookEnvelope struct {
	Stage     string         `json:"stage"`
	RequestID string         `json:"request_id"`
	APIKeyID  string         `json:"api_key_id"`
	Model     string         `json:"model,omitempty"`
	Body      jsontext.Value `json:"body"`
}

// runStage posts the envelope to every hook in order, chaining each hook's
// accepted mutation into the next payload.
func (s *HookStage) runStage(ctx context.Context, stage string, hooks []db.HookConfig, body []byte) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	env := hookEnvelope{
		Stage:     stage,
		RequestID: s.RequestID,
		APIKeyID:  s.APIKeyID,
		Model:     s.Model,
		Body:      jsontext.Value(body),
	}
	payload, err := json.Marshal(env)
	if err != nil {
		// The stage cannot send a body that is not JSON. Failing open keeps
		// the request alive; the log names the stage so the operator sees
		// their hooks never ran.
		log.Warn("hooks", "hook payload is not valid JSON, stage skipped", "stage", stage)
		return body, nil
	}

	for i, hook := range hooks {
		respBody, status, callErr := callHook(ctx, hook, payload)
		switch {
		case callErr != nil:
			if hook.Blocking {
				return body, hookFailureRejection(stage, i, callErr)
			}
			log.Warn("hooks", "hook failed, failing open", "stage", stage, "index", i, "error", callErr)
		case stage == hookStagePreCall && status >= 400 && status < 500:
			// The hook's own verdict: relay its status and body and stop the
			// turn before anything is dialed.
			return body, &HookRejection{ue: &proxy.UpstreamError{StatusCode: status, Body: respBody, Local: true}}
		case status >= 200 && status < 300:
			if len(respBody) == 0 {
				continue // observe-only: the bytes pass through unchanged
			}
			var mutated map[string]any
			if json.Unmarshal(respBody, &mutated) != nil || mutated == nil {
				// A mutation that is not a JSON object would corrupt the
				// pipeline downstream, so it is refused and the original
				// body stands.
				log.Warn("hooks", "hook mutation is not a JSON object, ignored", "stage", stage, "index", i, "status", status)
				continue
			}
			body = respBody
			env.Body = jsontext.Value(body)
			if payload, err = json.Marshal(env); err != nil {
				log.Warn("hooks", "hook payload re-marshal failed, stage stopped", "stage", stage, "index", i)
				return body, nil
			}
		default:
			// 5xx (or anything else) is an infrastructure failure, judged by
			// the same fail-open/blocking rule as a transport error.
			callErr = fmt.Errorf("hook answered %d", status)
			if hook.Blocking {
				return body, hookFailureRejection(stage, i, callErr)
			}
			log.Warn("hooks", "hook answered with an error status, failing open", "stage", stage, "index", i, "status", status)
		}
	}
	return body, nil
}

// callHook posts the envelope to one hook endpoint. A timeout, a refused
// connection or a mid-body failure is an error, never a verdict.
func callHook(ctx context.Context, hook db.HookConfig, payload []byte) ([]byte, int, error) {
	timeoutMs := hook.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = defaultHookTimeoutMs
	}
	if timeoutMs > maxHookTimeoutMs {
		timeoutMs = maxHookTimeoutMs
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, hook.URL, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, fmt.Errorf("build hook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hookHTTPClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("call hook: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read hook response: %w", err)
	}
	return respBody, resp.StatusCode, nil
}

// hookFailureRejection is the 503 a blocking hook's failure reports. It names
// the hook by its list index, never by URL: operator hook URLs routinely
// carry tokens, and the body goes to the client.
func hookFailureRejection(stage string, index int, cause error) error {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": fmt.Sprintf("%s hook #%d failed: %v", stage, index, cause),
			"type":    "hook_error",
			"code":    http.StatusServiceUnavailable,
		},
	})
	if err != nil {
		body = []byte(`{"error":{"message":"hook failed","type":"hook_error","code":503}}`)
	}
	return &HookRejection{ue: &proxy.UpstreamError{StatusCode: http.StatusServiceUnavailable, Body: body, Local: true}}
}
