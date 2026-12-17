package proxy

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

// ForwardGemini sends an OpenAI-format request to a Gemini-native endpoint.
// projectID is non-empty for antigravity (cloudcode-pa.googleapis.com).
// apiKeyID scopes bare-key thought signatures when no session header is sent.
func ForwardGemini(ctx context.Context, client *http.Client, cfg *providers.ProviderConfig, apiKey, bodyStr string, isStream bool, projectID, modelName string, apiKeyID string) (*http.Response, error) {
	body := []byte(bodyStr)
	sendBody, isStream, err := geminiNativeRequestBody(ctx, cfg, apiKey, body, isStream, projectID, modelName, apiKeyID)
	if err != nil {
		return nil, err
	}
	return sendGeminiNative(ctx, client, cfg, apiKey, body, sendBody, isStream, projectID, modelName, apiKeyID)
}

// geminiNativeRequestBody translates an OpenAI-format body into the
// Gemini-native body the lane sends — the plain request, the Cloud Code
// envelope or the Antigravity envelope — and reports whether the request still
// streams after the lane's own rewrite (an image request never does).
func geminiNativeRequestBody(ctx context.Context, cfg *providers.ProviderConfig, apiKey string, body []byte, isStream bool, projectID, modelName, apiKeyID string) ([]byte, bool, error) {
	if projectID != "" {
		// Body-inspecting tier resolution (upstream getModelUpstreamId): an
		// unadorned id follows the client's reasoning effort when the catalog
		// has that variant.
		modelName = translator.AntigravityTieredModel(modelName, body)
	}

	var sendBody []byte
	if projectID != "" && translator.IsAntigravityImageModel(modelName) {
		isStream = false
		cleanModel, aspectRatio := translator.ParseImageConfig(modelName)

		var oreq struct {
			Prompt   string `json:"prompt"`
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		prompt := ""
		if err := json.Unmarshal(body, &oreq); err == nil {
			if oreq.Prompt != "" {
				prompt = oreq.Prompt
			} else {
				for _, m := range oreq.Messages {
					if s, ok := m.Content.(string); ok && s != "" {
						prompt = s
					}
				}
			}
		}

		sessID := handlerutil.GetSessionID(ctx)
		wrapped, err := translator.WrapAntigravityImageRequest(prompt, "", projectID, cleanModel, aspectRatio, sessID)
		if err != nil {
			return nil, isStream, fmt.Errorf("wrap antigravity image: %w", err)
		}
		sendBody = wrapped
	} else {
		// Translate OpenAI → Gemini native
		geminiBody, err := translator.TranslateOpenAIToGeminiWithSession(body, handlerutil.GetSessionID(ctx), apiKeyID)
		if err != nil {
			return nil, isStream, fmt.Errorf("translate to Gemini: %w", err)
		}
		if translator.GeminiSafetyRequested(ctx) {
			geminiBody, err = translator.ApplyGeminiSafetySettings(geminiBody)
			if err != nil {
				return nil, isStream, fmt.Errorf("apply safetySettings: %w", err)
			}
		}

		// Wrap for the lane that needs an envelope.
		sendBody = geminiBody
		switch {
		case cfg.Format == "gemini-cli":
			// Cloud Code Assist: {project, model, request} with no userId,
			// requestType or requestId — the CLI's own shape.
			wrapped, err := translator.WrapForGeminiCLI(geminiBody, projectID, modelName)
			if err != nil {
				return nil, isStream, fmt.Errorf("wrap for gemini-cli: %w", err)
			}
			sendBody = wrapped
		case projectID != "":
			sessID := handlerutil.GetSessionID(ctx)
			wrapped, err := translator.WrapForAntigravity(geminiBody, projectID, modelName, sessID)
			if err != nil {
				return nil, isStream, fmt.Errorf("wrap for antigravity: %w", err)
			}
			sendBody = wrapped
		}
	}

	return sendBody, isStream, nil
}

// geminiErrorLogBody trims an upstream error body for logging. A structured
// Antigravity ToS verdict is replaced so an appeal token cannot reach logs.
func geminiErrorLogBody(status int, body []byte, limit int) string {
	if providers.IsAntigravityStructuredTOS(status, body) {
		return "Antigravity account unavailable due to a terms of service violation"
	}
	return string(body[:min(limit, len(body))])
}

// sendGeminiNative posts an already-translated Gemini-native body (the plain
// request, the Cloud Code envelope or the Antigravity envelope) and runs the
// lane's error handling: the bare-429 re-send, the thought-signature fallbacks
// and the UpstreamError translation. openaiBody is the untranslated request,
// which the bare-429 re-send re-translates when it moves the
// systemInstruction into contents[0].
func sendGeminiNative(
	ctx context.Context,
	client *http.Client,
	cfg *providers.ProviderConfig,
	apiKey string,
	openaiBody, sendBody []byte,
	isStream bool,
	projectID, modelName, apiKeyID string,
) (*http.Response, error) {
	// Build URL
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if idx := strings.Index(baseURL, "/v1beta/openai"); idx != -1 {
		baseURL = baseURL[:idx]
	} else if idx := strings.Index(baseURL, "/v1/"); idx != -1 {
		baseURL = baseURL[:idx]
	}

	action := "generateContent"
	if isStream {
		action = "streamGenerateContent?alt=sse"
	}
	var requestURL string
	switch {
	case cfg.Format == "gemini-cli":
		// The v1internal root takes the action directly; the model rides in
		// the envelope, not the path.
		requestURL = fmt.Sprintf("%s:%s", baseURL, action)
	case projectID != "":
		requestURL = fmt.Sprintf("%s/v1internal:%s", baseURL, action)
	default:
		modelSeg, segErr := ModelURLSegment(modelName)
		if segErr != nil {
			return nil, &UpstreamError{
				StatusCode: http.StatusUnprocessableEntity,
				Body:       []byte(`{"error":{"message":"` + segErr.Error() + `","type":"invalid_request_error","code":422}}`),
				Local:      true,
			}
		}
		requestURL = fmt.Sprintf("%s/v1beta/models/%s:%s", baseURL, modelSeg, action)
	}

	accept := "application/json"
	if isStream {
		accept = "text/event-stream"
	}

	headers := map[string]string{
		"Content-Type":  "application/json",
		"Authorization": "Bearer " + apiKey,
		"User-Agent":    providers.AntigravityCLIUserAgent,
		"Accept":        accept,
	}
	if isStream {
		headers["Accept-Encoding"] = "identity"
	}
	if cfg.Format == "gemini-cli" {
		// Cloud Code Assist identifies the CLI in two more headers and answers
		// 403 without them.
		headers["User-Agent"] = translator.GeminiCLIUserAgent(modelName)
		headers["X-Goog-Api-Client"] = translator.GeminiCLIApiClient
	}
	// The operator's Custom Headers are applied last, after every default and
	// after the gemini-cli identity pair, so an override always wins. This is
	// the same order ForwardOpenAI uses (open-sse/executors/base.js:132).
	// Without this the dashboard accepted an override for antigravity and the
	// request went out without it, because this forwarder assembles its own
	// header map and never reads cfg.StaticHeaders.
	headers = providers.ApplyHeaderOverrides(headers, cfg.HeaderOverrides)

	// Antigravity lane: upstream 2ed59a16 mirrors the native request identity
	// (the translator adds the labels) and bounds 429 re-sends. An identical
	// re-send of a request the upstream already refused with a bare 429 is
	// answered here — zero upstream calls.
	antigravityLane := projectID != "" && cfg.Format != "gemini-cli"
	var budget429 antigravity429Budget
	if antigravityLane {
		budget429.max = antigravity429AttemptBudget()
		if replay := antigravityRefusalReplay(ctx, sendBody); replay != nil {
			return nil, replay
		}
	}

	req, err := http.NewRequestWithContext(ctx, "POST", requestURL, bytes.NewReader(sendBody))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		if isTransientGeminiTransportError(err) {
			return nil, UpstreamFailure(http.StatusBadGateway, fmt.Sprintf("ForwardGemini antigravity transport: %v", err))
		}
		return nil, fmt.Errorf("upstream request: %w", err)
	}
	UnwrapIdentityGzip(req, resp)

	// 429 fallback: when the Antigravity backend answers a bare
	// RESOURCE_EXHAUSTED (no QUOTA_EXHAUSTED / RATE_LIMIT_EXCEEDED /
	// "Individual quota reached" marker), the backend flagged the
	// systemInstruction shape itself. Retry once with the
	// systemInstruction folded into contents[0].
	if resp.StatusCode == http.StatusTooManyRequests && antigravityLane {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, constants.UpstreamErrLimit))
		_ = resp.Body.Close()
		// Upstream 2ed59a16: every upstream 429 spends the request's budget,
		// and a bare one is remembered so the identical re-send is answered
		// locally instead of reaching Google again.
		retryAllowed := budget429.spend()
		if isBareResourceExhausted(errBody) {
			antigravityRememberBare429Refusal(ctx, sendBody, resp)
			// The re-send only happens while the request still has budget:
			// once it is gone the 429 goes back to the caller as-is.
			if retryAllowed {
				// Translate the OpenAI body to Gemini, move the systemInstruction,
				// then re-wrap for Antigravity.
				geminiBody, terr := translator.TranslateOpenAIToGeminiWithSession(openaiBody, handlerutil.GetSessionID(ctx), apiKeyID)
				if terr == nil {
					if rewritten, ok := translator.MoveSystemInstructionToContents(geminiBody); ok {
						sessID := handlerutil.GetSessionID(ctx)
						rewrapped, werr := translator.WrapForAntigravity(rewritten, projectID, modelName, sessID)
						if werr == nil {
							log.Warn("gemini", "retrying with systemInstruction moved to contents[0]", "model", modelName)
							reqRetry, rerr := http.NewRequestWithContext(ctx, "POST", requestURL, bytes.NewReader(rewrapped))
							if rerr == nil {
								for k, v := range headers {
									reqRetry.Header.Set(k, v)
								}
								if respRetry, derr := client.Do(reqRetry); derr == nil {
									UnwrapIdentityGzip(reqRetry, respRetry)
									if respRetry.StatusCode == http.StatusOK {
										return respRetry, nil
									}
									errBodyRetry, _ := io.ReadAll(io.LimitReader(respRetry.Body, constants.UpstreamErrLimit))
									_ = respRetry.Body.Close()
									// The re-send's own bare 429 is remembered too,
									// so a client that repeats it hits the local
									// block with a doubled wait.
									if respRetry.StatusCode == http.StatusTooManyRequests && isBareResourceExhausted(errBodyRetry) {
										antigravityRememberBare429Refusal(ctx, rewrapped, respRetry)
									}
									if providers.IsAntigravityStructuredTOS(respRetry.StatusCode, errBodyRetry) {
										// The retry produced an account verdict, not another quota error.
										// Never log its body: an appeal link can contain a token.
										log.Warn("gemini", "retry returned account ToS verdict", "status", respRetry.StatusCode)
										return nil, &UpstreamError{StatusCode: respRetry.StatusCode, Body: errBodyRetry, Header: respRetry.Header}
									}
									log.Warn("gemini", "retry with moved systemInstruction also failed", "status", respRetry.StatusCode, "body", string(errBodyRetry[:min(500, len(errBodyRetry))]))
									// Return the original 429 so the combo loop can rotate.
									return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
								}
							}
						}
					}
				}
			}
		}
		// Not a bare 429 or retry didn't apply: re-create the body for the
		// regular error handling below.
		resp.Body = io.NopCloser(bytes.NewReader(errBody))
	}
	if resp.StatusCode != http.StatusOK {
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, constants.UpstreamErrLimit))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("upstream returned %d and body read failed: %w", resp.StatusCode, readErr)
		}
		// A 400 payload goes to the log only, never to disk: sendBody carries
		// the user's prompts, and a request body must never reach a shared path
		// (issue #2034). The truncated preview below is the post-mortem record.
		if resp.StatusCode == http.StatusBadRequest {
			preview := sendBody
			if len(preview) > 8000 {
				preview = preview[:8000]
			}
			log.Warn("gemini", "upstream 400 request", "model", modelName, "bytes", len(sendBody), "error", string(errBody[:min(500, len(errBody))]), "preview", string(preview))
		}
		if bytes.Contains(errBody, []byte("thought signature")) || bytes.Contains(errBody, []byte("Thought signature")) {
			if providers.IsAntigravityStructuredTOS(resp.StatusCode, errBody) {
				// The original answer was already an account verdict; signature
				// recovery must not replace it.
				return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
			}
			log.Warn("gemini", "thought-signature request", "model", modelName, "bytes", len(sendBody), "error", geminiErrorLogBody(resp.StatusCode, errBody, 200))
			preview := sendBody
			if len(preview) > 4000 {
				preview = preview[:4000]
			}
			log.Warn("gemini", "thought-signature preview", "preview", string(preview))

			// Retry with a known-valid default signature. Stripping makes
			// Gemini 3 complain about missing signature; replacing with the
			// default (same as Next.js backfill) gives the backend a
			// signature it accepts for the cloaked tool history.
			replaced := translator.ReplaceThoughtSignatures(sendBody, translator.DefaultThinkingSignature)
			if !bytes.Equal(replaced, sendBody) {
				log.Warn("gemini", "retrying with default thoughtSignature", "model", modelName)
				req2, err := http.NewRequestWithContext(ctx, "POST", requestURL, bytes.NewReader(replaced))
				if err == nil {
					for k, v := range headers {
						req2.Header.Set(k, v)
					}
					if resp2, err := client.Do(req2); err == nil {
						UnwrapIdentityGzip(req2, resp2)
						if resp2.StatusCode == http.StatusOK {
							if sessID := handlerutil.GetSessionID(ctx); sessID != "" {
								translator.PurgeSessionThoughtSignatures(sessID)
							}
							return resp2, nil
						}
						errBody2, _ := io.ReadAll(io.LimitReader(resp2.Body, constants.UpstreamErrLimit))
						_ = resp2.Body.Close()
						log.Warn("gemini", "retry with default thoughtSignature also failed", "status", resp2.StatusCode, "body", geminiErrorLogBody(resp2.StatusCode, errBody2, 500))
						// Fall through to try stripping as last resort
						if bytes.Contains(errBody2, []byte("thought signature")) || bytes.Contains(errBody2, []byte("Thought signature")) {
							stripped := translator.StripThoughtSignatures(replaced)
							if !bytes.Equal(stripped, replaced) {
								log.Warn("gemini", "retrying without thoughtSignature", "model", modelName)
								req3, err := http.NewRequestWithContext(ctx, "POST", requestURL, bytes.NewReader(stripped))
								if err == nil {
									for k, v := range headers {
										req3.Header.Set(k, v)
									}
									if resp3, err := client.Do(req3); err == nil {
										UnwrapIdentityGzip(req3, resp3)
										if resp3.StatusCode == http.StatusOK {
											if sessID := handlerutil.GetSessionID(ctx); sessID != "" {
												translator.PurgeSessionThoughtSignatures(sessID)
											}
											return resp3, nil
										}
										errBody3, _ := io.ReadAll(io.LimitReader(resp3.Body, constants.UpstreamErrLimit))
										_ = resp3.Body.Close()
										log.Warn("gemini", "retry without thoughtSignature also failed", "status", resp3.StatusCode, "body", geminiErrorLogBody(resp3.StatusCode, errBody3, 500))
										return nil, &UpstreamError{StatusCode: resp3.StatusCode, Body: errBody3, Header: resp3.Header}
									}
								}
							}
						}
						return nil, &UpstreamError{StatusCode: resp2.StatusCode, Body: errBody2, Header: resp2.Header}
					}
				}
			}
		}
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header}
	}
	return resp, nil
}

// ForwardGeminiContinuation is the next-hop hook of the Gemini 4 long-decode
// loop: it re-sends the identical request (rebuilt from the same OpenAI body,
// so every lane transform is applied again) carrying continuationToken inside
// the Cloud Code envelope's request member — the top level for a plain Gemini
// body. isStream mirrors ForwardGemini's: the hop keeps the request's own
// streaming choice.
func ForwardGeminiContinuation(ctx context.Context, client *http.Client, cfg *providers.ProviderConfig, apiKey, bodyStr, continuationToken string, isStream bool, projectID, modelName, apiKeyID string) (*http.Response, error) {
	body := []byte(bodyStr)
	sendBody, isStream, err := geminiNativeRequestBody(ctx, cfg, apiKey, body, isStream, projectID, modelName, apiKeyID)
	if err != nil {
		return nil, err
	}
	return sendGeminiNative(ctx, client, cfg, apiKey, body, injectGeminiContinuationToken(sendBody, continuationToken), isStream, projectID, modelName, apiKeyID)
}

// injectGeminiContinuationToken adds continuationToken to a Gemini-native body:
// inside request for the Cloud Code / Antigravity envelopes, at the top level
// for a plain Gemini body. Every other member keeps its original bytes — a
// thought signature must never be re-encoded.
func injectGeminiContinuationToken(geminiBody []byte, token string) []byte {
	if token == "" {
		return geminiBody
	}
	quoted, err := json.Marshal(token)
	if err != nil {
		return geminiBody
	}
	var envelope map[string]jsontext.Value
	if err := json.Unmarshal(geminiBody, &envelope); err != nil || envelope == nil {
		return geminiBody
	}
	if raw, ok := envelope["request"]; ok && len(raw) > 0 && raw.Kind() == '{' {
		var request map[string]jsontext.Value
		if err := json.Unmarshal(raw, &request); err != nil || request == nil {
			return geminiBody
		}
		request["continuationToken"] = jsontext.Value(quoted)
		encoded, encErr := json.Marshal(request, json.Deterministic(true))
		if encErr != nil {
			return geminiBody
		}
		envelope["request"] = jsontext.Value(encoded)
	} else {
		envelope["continuationToken"] = jsontext.Value(quoted)
	}
	out, err := json.Marshal(envelope, json.Deterministic(true))
	if err != nil {
		return geminiBody
	}
	return out
}

// isBareResourceExhausted reports whether a 429 error body is a bare
// RESOURCE_EXHAUSTED status with no explicit quota markers (QUOTA_EXHAUSTED,
// RATE_LIMIT_EXCEEDED, "Individual quota reached"). Such a response means
// the Antigravity backend flagged the request content itself — typically
// the systemInstruction shape — and moving the systemInstruction into
// contents[0] is the upstream fix.
func isBareResourceExhausted(body []byte) bool {
	s := string(body)
	if !strings.Contains(s, "RESOURCE_EXHAUSTED") {
		return false
	}
	for _, marker := range []string{"QUOTA_EXHAUSTED", "RATE_LIMIT_EXCEEDED", "Individual quota reached"} {
		if strings.Contains(s, marker) {
			return false
		}
	}
	return true
}

// isTransientGeminiTransportError reports whether a client.Do failure is a
// transient upstream fault (header timeout, HTTP/2 stream timeout, EOF)
// that the combo layer should fail over on — mirroring upstream's
// ANTIGRAVITY_TRANSIENT_ERROR_PATTERNS (/timeout/i) and DEFAULT_RETRY_CONFIG
// 502 handling. A plain error here is not UpstreamError, so the combo loop
// treats it as a terminal 502 without the RetryableStatusCodes lock/
// exclusion path and without retrying.
func isTransientGeminiTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"http2: timeo",
		"timeout awaiting response headers",
		"awaiting response headers",
		"server closed idle connection",
		"eof",
		"connection reset by peer",
		"connection refused",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}
