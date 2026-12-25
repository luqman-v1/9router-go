package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
)

// ForwardCommandCodeGo serves the Command Code Go provider: the OAuth sign-in
// at commandcode.ai/studio issues an API key (user_...), and the CLI's own
// /v1/generate lane is dialled with the CLI identity headers of
// command-code@1.100.1 (the current npm-published CLI build). The request envelope, NDJSON→SSE translation and retry policy are
// shared with the `commandcode` executor, because both lanes speak the same
// Command Code wire; only the endpoint and the CLI version differ. The
// per-provider split stays in this file so neither lane's headers leak into
// the other (AGENTS.md §3.C).
func ForwardCommandCodeGo(w http.ResponseWriter, req *Request) error {
	var oreq struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(req.Body, &oreq); err != nil {
		log.Warn("executor", "commandcode-go unmarshal body", "error", err)
	}
	body := InjectReasoningContent(req.Body, "commandcode-go")
	// The same conversation-stable session key as the /alpha lane: the
	// upstream prompt cache is keyed on threadId/x-session-id, and a random
	// per-request id re-caches the whole prefix every turn
	// (decolua/9router#5006).
	reqBody, err := buildCommandcodeBodyForSession(body, oreq.Model,
		commandcodeSessionKey(body, req.SessionID, req.ConnectionID))
	if err != nil {
		return fmt.Errorf("marshal commandcode-go body: %w", err)
	}
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	var envelope struct {
		ThreadID string `json:"threadId"`
	}
	_ = json.Unmarshal(reqBody, &envelope)
	// Clients without a threadId must not send an empty Session-Id (review
	// #3018); mirror the goat lane's deterministic-UUID fallback.
	threadID := envelope.ThreadID
	if !validCommandcodeSessionID(threadID) {
		if rawKey := commandcodeSessionKey(reqBody, "", req.ConnectionID); rawKey != "" {
			threadID = commandcodeSessionUUID(rawKey)
		}
	}
	for attempt := 0; ; attempt++ {
		err = forwardCommandCodeGoOnce(ctx, w, req, reqBody, threadID, oreq.Model)
		if attempt >= commandcodeMaxRetries || !isCommandcodeRetryable(err) {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func forwardCommandCodeGoOnce(ctx context.Context, w http.ResponseWriter, req *Request, reqBody []byte, threadID, model string) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, req.Config.BaseURL, bytes.NewReader(reqBody))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	setCommandCodeGoHeaders(r.Header, req.APIKey, threadID)
	if req.Config != nil && req.Config.StaticHeaders != nil {
		for k, v := range req.Config.StaticHeaders {
			r.Header.Set(k, v)
		}
	}
	r.Header.Set("Accept", "text/event-stream")
	if r.Header.Get("Accept-Encoding") == "" {
		r.Header.Set("Accept-Encoding", "identity")
	}
	resp, err := req.Client.Do(r)
	if err != nil {
		return fmt.Errorf("upstream request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	proxy.UnwrapIdentityGzip(r, resp)
	if resp.StatusCode != http.StatusOK {
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		if readErr != nil {
			return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: []byte("failed to read error body")}
		}
		return &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody}
	}
	if !req.IsStream {
		return handleCommandcodeNonStream(w, req, resp.Body, model)
	}
	return handleCommandcodeStream(w, req, resp.Body, model)
}

// commandCodeGoCLIVersion is the CLI version reported to the /v1/generate lane.
// It stays at 1.96.2, the version the cmdcode2api reference was verified
// against; the alpha lane (provider_commandcode.go) tracks the npm-published
// CLI 1.100.1. Review #3018: the generate-lane bump lacks live verification.
const commandCodeGoCLIVersion = "1.96.2"

// setCommandCodeGoHeaders applies the identity headers command-code@1.96.2
// sends on /v1/generate: the bearer key, the CLI user agent and version, the
// environment, and the per-conversation routing/caching headers.
func setCommandCodeGoHeaders(h http.Header, apiKey, sessionID string) {
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Bearer "+apiKey)
	h.Set("User-Agent", "cli")
	h.Set("x-command-code-version", commandCodeGoCLIVersion)
	h.Set("x-cli-environment", "production")
	h.Set("x-project-slug", commandcodeProjectSlug)
	h.Set("x-taste-learning", "false")
	if sessionID != "" {
		h.Set("x-session-id", sessionID)
	}
}
