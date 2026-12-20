package chat

import (
	"9router/proxy/internal/log"
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/oauth"
	"9router/proxy/internal/translator"
)

// antigravityConnData resolves a connection's data blob for the Antigravity
// onboarding path. The chat lane knows only the connection id, but the
// discovery RPCs must be sent as the client that connection signed in as — see
// antigravityProjectUserAgent for why the identity changes the answer.
//
// A nil result is safe: the caller falls back to the CLI profile, which is the
// identity that keeps working for the Gemini 4 Argon tiers.
func (h *ChatHandler) antigravityConnData(connectionID string) *shared.ConnectionData {
	if connectionID == "" || h.Repo == nil {
		return nil
	}
	conn, err := h.Repo.GetProviderConnectionByID(connectionID)
	if err != nil || conn == nil || strings.TrimSpace(conn.Data) == "" {
		return nil
	}
	var cd shared.ConnectionData
	if err := json.Unmarshal([]byte(conn.Data), &cd); err != nil {
		return nil
	}
	return &cd
}

// maxLongDecodeHops is the maximum number of continuation hops for long
// decode responses (finishReason CONTINUATION with a continuationToken).
// Hydrogen (Gemini 4) models can produce ~1M output tokens; each hop
// continues from the last token until the response is complete or the
// hop limit is reached.
const maxLongDecodeHops = 16

// forwardGeminiNativeRequest handles forwarding for gemini-native providers (antigravity).
func (h *ChatHandler) forwardGeminiNativeRequest(
	ctx context.Context,
	w http.ResponseWriter,
	provider string,
	cfg *providers.ProviderConfig,
	apiKey string,
	connectionID string,
	body []byte,
	isStream bool,
	translateResponse bool,
	metrics *streamMetrics,
	// httpClient is the connection's client, proxy pool included.
	httpClient *http.Client,
	// start is when the request reached the handler; see handleGeminiStream.
	start time.Time,
) error {
	// Extract model
	var reqMeta struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &reqMeta); err != nil {
		log.Warn("gemini", "parse model failed", "error", err)
	}
	modelName := reqMeta.Model
	if modelName == "" {
		modelName = "gemini-3-flash"
	}

	// OAuth refresh for providers using Gemini-native format (antigravity, etc)
	var projectID string
	refreshedKey, pid, err := h.refreshOAuthTokenIfExpired(connectionID, apiKey)
	if err != nil {
		log.Warn("gemini", "token refresh error", "conn", connectionID, "error", err)
	} else {
		apiKey = refreshedKey
		projectID = pid
	}

	if (provider == "antigravity" || provider == "gemini-cli") && projectID == "" && !projectProbeCached(connectionID) {
		pid, authFailed, noProject := fetchAntigravityProjectID(ctx, httpClient, apiKey, h.antigravityConnData(connectionID))
		switch {
		case pid != "":
			projectID = pid
			h.storeAntigravityProjectID(connectionID, pid)
		case authFailed:
			// Upstream rejected the token (401/403) — refresh once and retry.
			// A missing/empty project is NOT an auth failure; refreshing there
			// only hammers the onboarding RPCs (the 429 source) without helping.
			log.Info("gemini", "force refresh OAuth token", "conn", connectionID)
			refreshedKey, pid2, err2 := h.forceRefreshOAuthToken(connectionID)
			if err2 == nil && refreshedKey != "" {
				apiKey = refreshedKey
				if pid2 != "" {
					projectID = pid2
					h.storeAntigravityProjectID(connectionID, pid2)
				} else if pid2, _, _ := fetchAntigravityProjectID(ctx, httpClient, apiKey, h.antigravityConnData(connectionID)); pid2 != "" {
					projectID = pid2
					h.storeAntigravityProjectID(connectionID, pid2)
				}
			}
		case noProject:
			// Google definitively said this token has no project. Cache it so
			// client retries stop re-probing the onboarding RPCs.
			cacheProjectMissing(connectionID)
		}
	}

	if projectID == "" {
		// antigravity has no OpenAI-compatible endpoint without a project ID — a
		// bare POST to cloudcode-pa.googleapis.com is a guaranteed 404. Bail with
		// an error so the fallback chain moves on instead of burning a request on
		// a dead lane.
		if provider == "antigravity" {
			return fmt.Errorf("antigravity: no project ID — onboard the account in Antigravity (antigravity.google) then re-login")
		}
		// gemini-cli keeps its OpenAI-style fallback.
		log.Info("gemini", "no projectID, fallback to OpenAI", "provider", provider)
		return h.forwardRequest(ctx, w, cfg, apiKey, body, isStream, translateResponse, metrics, httpClient, provider, false, false)
	}

	// Fallback session to connectionID when caller provides no session header
	if handlerutil.GetSessionID(ctx) == "" && connectionID != "" {
		ctx = handlerutil.WithSessionID(ctx, connectionID)
	}

	upstreamStarted := time.Now()

	// Per-connection admission: concurrency bound, backoff, circuit breaker.
	// A 403 TOS_VIOLATION bypasses both backoff and breaker (#996 regression
	// pin) — RecordFailure returns early for it.
	release, admErr := admitAntigravity(ctx, connectionID)
	if admErr != nil {
		return admErr
	}
	if release != nil {
		defer release()
	}

	apiKeyID := func() string {
		if key := requestKeyFromContext(ctx); key != nil {
			return key.ID
		}
		return ""
	}()
	resp, err := proxy.ForwardGemini(ctx, httpClient, cfg, apiKey, string(body), isStream, projectID, modelName, apiKeyID)
	// The one number that separates "the model was thinking" from "the
	// gateway was slow": everything this handler does before dialing is
	// milliseconds, so a large value here is the upstream's first-token
	// wait, not the router's.
	log.Info("gemini", "upstream response headers",
		"ms", time.Since(upstreamStarted).Milliseconds(), "provider", provider, "model", modelName)
	if err != nil {
		if uErr, ok := err.(*proxy.UpstreamError); ok {
			recordAntigravityOutcome(connectionID, uErr.StatusCode, uErr.Body)
			if uErr.StatusCode == http.StatusNotFound {
				// The account does not serve this model. Park it: the discovery
				// roster cannot say so (it also omits models the account does
				// serve), so a real 404 is the only evidence worth caching.
				NoteAntigravityModelNotFound(connectionID, modelName)
			}
			if uErr.StatusCode == http.StatusConflict || uErr.StatusCode == http.StatusTooManyRequests {
				if dur, ok := extractResetDuration(uErr.Body); ok {
					BlockAntigravityModelUntil(connectionID, modelName, time.Now().UTC().Add(dur))
				}
				HandleAntigravityQuotaError(AntigravityQuotaError{
					Ctx: ctx, Client: httpClient, ConnectionID: connectionID,
					Status: uErr.StatusCode, Model: modelName, AccessToken: apiKey,
					ProjectID: projectID, ErrorMessage: string(uErr.Body),
				})
			}
		}
		return fmt.Errorf("ForwardGemini (%s/%s): %w", provider, modelName, err)
	}
	recordAntigravityOutcome(connectionID, resp.StatusCode, nil)

	// Long-decode continuation hops: when the model is Hydrogen and the
	// response carries a finishReason CONTINUATION with a continuationToken,
	// chain requests to continue the decode until the response is complete
	// or the hop limit is reached. The response body
	// is consumed and a fresh one is obtained for each hop.
	// Handle long-decode continuation hops
	if isLongDecodeModel(modelName) && !isStream && projectID != "" {
		contResp, contErr := h.followLongDecodeContinuation(ctx, httpClient, cfg, apiKey, body, modelName, projectID, resp, translateResponse, metrics)
		// Guard both nil checks: contResp is nil on every error path, so a
		// plain `defer contResp.Body.Close()` would panic exactly where
		// bodyclose wants a Close — release the connection safely instead.
		if contResp != nil && contResp.Body != nil {
			defer func() { _ = contResp.Body.Close() }()
		}
		if contErr != nil {
			return contErr
		}
		resp = contResp
	}
	defer func() { _ = resp.Body.Close() }()

	// Handle response — antigravity wraps non-streaming response in {"response": {...}}
	// For streaming (SSE), the events are NOT wrapped — pipe directly.
	if projectID != "" && !isStream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, constants.MaxUpstreamBodyBytes))
		if err != nil {
			log.Error("gemini", "read response body failed", "error", err)
			return fmt.Errorf("read gemini response body: %w", err)
		}
		unwrapped := translator.UnwrapAntigravityResponse(raw)
		return h.handleGeminiNonStream(ctx, w, bytes.NewReader(unwrapped), translateResponse, metrics)
	}
	if isStream {
		contentType := resp.Header.Get("Content-Type")
		if !strings.HasPrefix(strings.ToLower(contentType), "text/event-stream") {
			return h.handleGeminiNonStream(ctx, w, resp.Body, translateResponse, metrics)
		}
		// Long-decode continuation hops run on the streaming path too: a
		// Hydrogen answer that still holds budget ends the hop with
		// finishReason CONTINUATION and a continuationToken, and the turn is
		// complete only once the remaining hops are joined into it. Without
		// this the client sees hop 1's parts and a stop.
		upstream := resp.Body
		if projectID != "" && wantsLongDecodeStream(modelName, body) {
			upstream = newLongDecodeStream(ctx, httpClient, cfg, apiKey, apiKeyID, string(body), modelName, projectID, resp)
		}
		// First-event watchdog (OMP GOOGLE_GEMINI_CLI_STREAM_LIMITS): Flash
		// gets a 60s budget, everything else 5m — headers without an SSE
		// event fail over fast instead of holding the client until stall.
		firstEventTimeout := proxy.DefaultFirstEventTimeout
		if strings.Contains(modelName, "flash") {
			firstEventTimeout = proxy.FlashFirstEventTimeout
		}
		stallReader := proxy.NewStallReaderWithFirstEvent(ctx, upstream, cfg.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), firstEventTimeout, provider)
		defer func() { _ = stallReader.Close() }()
		return h.handleGeminiStream(ctx, w, stallReader, translateResponse, metrics, start)
	}
	return h.handleGeminiNonStream(ctx, w, resp.Body, translateResponse, metrics)
}

// StoreAntigravityProjectID persists a discovered Antigravity project ID on the
// connection so later requests skip the onboarding RPCs entirely.
func (h *ChatHandler) StoreAntigravityProjectID(connectionID, pid string) {
	h.storeAntigravityProjectID(connectionID, pid)
}

// storeProjectIDAfterGet, when non-nil, runs between the row read and the
// merge write; tests hold the read-modify-write window open with it.
var storeProjectIDAfterGet func()

func (h *ChatHandler) storeAntigravityProjectID(connectionID, pid string) {
	if connectionID == "" || pid == "" || h.Repo == nil {
		return
	}
	go func() {
		if h.Repo == nil {
			return
		}
		ctx := context.Background()
		// Merge under the per-connection refresh lock: this replaces the whole
		// Data blob, so a refresh landing between the read and the write would
		// be reverted to the pre-rotation token.
		_ = oauth.WithRefreshLock(connectionID, func() error {
			existing, _ := h.Repo.GetProviderConnectionByID(connectionID)
			if storeProjectIDAfterGet != nil {
				storeProjectIDAfterGet()
			}
			if existing == nil {
				return nil
			}
			dataMap := map[string]any{}
			if jerr := json.Unmarshal([]byte(existing.Data), &dataMap); jerr != nil {
				dataMap = map[string]any{}
			}
			dataMap["projectId"] = pid
			raw, _ := json.Marshal(dataMap)
			name := ""
			if existing.Name != nil {
				name = *existing.Name
			}
			_ = h.Repo.ReplaceProviderConnectionPayload(ctx, connectionID, name, string(raw))
			return nil
		})
	}()
}
