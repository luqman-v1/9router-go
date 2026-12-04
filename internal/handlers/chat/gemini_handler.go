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
	"9router/proxy/internal/proxy/executor"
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

	resp, err := proxy.ForwardGemini(ctx, httpClient, cfg, apiKey, string(body), isStream, projectID, modelName, func() string {
		if key := requestKeyFromContext(ctx); key != nil {
			return key.ID
		}
		return ""
	}())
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
		// First-event watchdog (OMP GOOGLE_GEMINI_CLI_STREAM_LIMITS): Flash
		// gets a 60s budget, everything else 5m — headers without an SSE
		// event fail over fast instead of holding the client until stall.
		firstEventTimeout := proxy.DefaultFirstEventTimeout
		if strings.Contains(modelName, "flash") {
			firstEventTimeout = proxy.FlashFirstEventTimeout
		}
		stallReader := proxy.NewStallReaderWithFirstEvent(ctx, resp.Body, cfg.ResolveStallTimeout(proxy.ResolveDefaultStallTimeout()), firstEventTimeout, provider)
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

func (h *ChatHandler) storeAntigravityProjectID(connectionID, pid string) {
	if connectionID == "" || pid == "" || h.Repo == nil {
		return
	}
	go func() {
		if h.Repo == nil {
			return
		}
		ctx := context.Background()
		existing, _ := h.Repo.GetProviderConnectionByID(connectionID)
		if existing == nil {
			return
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
	}()
}

type oauthTokenResult struct {
	token     string
	projectID string
	// passthrough marks a result carrying no new token — the connection was
	// healthy or unreadable. A waiter sharing the leader's flight must keep
	// its own token rather than adopting the leader's.
	passthrough bool
}

// RefreshOAuthTokenIfExpired checks and refreshes OAuth token for any provider with refreshToken.
func (h *ChatHandler) RefreshOAuthTokenIfExpired(connectionID, currentToken string) (string, string, error) {
	return h.refreshOAuthTokenIfExpired(connectionID, currentToken)
}

// ForceRefreshOAuthToken refreshes unconditionally, for a media lane whose
// upstream answered 401 on a token the lazy check considered valid.
func (h *ChatHandler) ForceRefreshOAuthToken(connectionID string) (string, string, error) {
	return h.forceRefreshOAuthToken(connectionID)
}

func (h *ChatHandler) refreshOAuthTokenIfExpired(connectionID, currentToken string) (string, string, error) {
	if connectionID == "" {
		return currentToken, "", nil
	}
	if h.Repo == nil || h.Repo.RawDB() == nil {
		return currentToken, "", nil
	}

	// The per-connection slot serialises the whole read → refresh → persist
	// sequence, so N concurrent callers produce exactly one exchange. A caller
	// that queued learns from the slot state that the winner already refreshed
	// and adopts the fresh token instead of issuing a second exchange with the
	// same single-use refresh token.
	//
	// The iFlow/Kiro special case (caller's apiKey must not be replaced by the
	// stored accessToken) is handled inside refreshOAuthLocked: when no
	// refresh turns out to be needed the passthrough flag keeps the caller's
	// own credential, and on failure each caller keeps the token it arrived
	// with.
	projectID := ""
	outcome := oauth.RunRefresh(connectionID,
		func() (bool, error) {
			needs, pid, rerr := h.oauthRefreshNeeded(connectionID)
			projectID = pid
			return needs, rerr
		},
		func() (string, error) {
			res, rerr := h.refreshOAuthLocked(connectionID, currentToken)
			if rerr != nil {
				return "", rerr
			}
			if res.passthrough {
				return "", nil
			}
			return res.token, nil
		},
	)
	if outcome.Err != nil {
		// A failed refresh is not a reason to hand one caller's credential to
		// another: each caller keeps the token it arrived with.
		return currentToken, projectID, outcome.Err
	}
	if outcome.Token != "" {
		return outcome.Token, projectID, nil
	}
	// RunRefresh returned empty token because needsFn reported false inside
	// the lock. That happens in two distinct situations:
	//
	//   1. The winner refreshed while we queued — the DB now holds a fresh
	//      token that differs from the one this caller arrived with, so the
	//      caller must adopt it. Returning the caller's own stale token here
	//      is the "33/33 active but nothing connects" bug in miniature.
	//   2. The token was already valid when the caller arrived — iFlow and
	//      Kiro store an HMAC platform key in apiKey and sign requests with
	//      it, so substituting the stored accessToken would sign every
	//      healthy connection with the wrong secret.
	//
	// The two are told apart by comparing the stored accessToken against the
	// caller's own credential: a difference means someone refreshed while we
	// queued, an identical value means the caller already holds the current
	// credential.
	// The two are told apart by comparing the stored accessToken against the
	// caller's own credential: a difference means someone refreshed while we
	// queued, an identical value means the caller already holds the current
	// credential.
	//
	// iFlow and Kiro are the exception that makes the comparison necessary
	// rather than merely an optimisation: they store an HMAC platform key in
	// apiKey and sign requests with it, so a caller whose own credential is
	// NOT the stored accessToken must never have it substituted. Those
	// providers are excluded by checking whether the caller's token is the
	// stored accessToken before adopting anything.
	stored, _, readErr := h.oauthRefreshNeeded(connectionID)
	if readErr == nil && !stored {
		if conn, getErr := h.Repo.GetProviderConnectionByID(connectionID); getErr == nil && conn != nil {
			var at string
			var hasStoredAPIKey bool
			if probe, ok := probeOAuthConnection(conn.Data); ok {
				at = probe.AccessToken
				hasStoredAPIKey = probe.APIKey != nil
			} else {
				var connMap map[string]any
				if json.Unmarshal([]byte(conn.Data), &connMap) == nil {
					at, _ = connMap["accessToken"].(string)
					_, hasStoredAPIKey = connMap["apiKey"].(string)
				}
			}
			// Adopt the stored token only when it differs from the
			// caller's own credential AND the caller's credential is not
			// an apiKey-style secret (iFlow/Kiro). A caller that arrived
			// with the stored accessToken already holds the current
			// credential and keeps it.
			if at != "" && at != currentToken && currentToken != "" {
				// The caller arrived with a credential that is neither
				// the stored accessToken nor an apiKey. That is the
				// iFlow/Kiro shape: keep the caller's own secret.
				if !hasStoredAPIKey {
					return at, projectID, nil
				}
			}
		}
	}
	// No exchange happened and the caller already holds the current
	// credential (or the DB read failed): the caller keeps its own token.
	return currentToken, projectID, nil
}

// oauthConnectionProbe reads only the four OAuth members of a stored connection
// blob. The blob holds the whole connection — provider, base URL, quotas, and in
// some cases a large cached model catalogue — so decoding it into a map to read
// four strings allocated a map plus a boxed value for every member of a document
// whose other members are discarded. This decodes the four members it needs and
// nothing else.
//
// The members' names are the stored ones, including projectId's lowercase p;
// they must stay identical to what providers.ParseOAuthConnection reads.
type oauthConnectionProbe struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    string `json:"expiresAt"`
	ProjectID    string `json:"projectId"`
	// APIKey is a pointer so the probe can tell an absent member from one
	// present but empty, which is the distinction the iFlow/Kiro check makes.
	APIKey *string `json:"apiKey"`
}

// probeOAuthConnection decodes the OAuth members of a stored connection blob.
// It reports ok=false when the blob cannot be decoded this way, which happens
// when a member the probe expects to be a string is something else; the caller
// must then fall back to the general decode, because the general path reads ""
// there where the probe reports an error.
//
// The fallback is what makes this safe rather than merely faster: the probe wins
// only when it succeeds, and every case it cannot handle goes to exactly the code
// that ran before.
func probeOAuthConnection(raw string) (data *oauthConnectionProbe, ok bool) {
	// Only a JSON object can hold the members. `null` decodes into the struct
	// without an error and leaves every field empty, which would look like a
	// connection with no OAuth data where the general decode returns nil — so
	// the shape is checked before the decode, and anything that is not an
	// object falls back to the general path.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed[0] != '{' {
		return nil, false
	}
	var p oauthConnectionProbe
	if err := json.Unmarshal([]byte(trimmed), &p); err != nil {
		return nil, false
	}
	return &p, true
}

// oauthConnectionData is the shared result both call sites read.
func (p *oauthConnectionProbe) oauthConnectionData() *providers.OAuthConnectionData {
	return &providers.OAuthConnectionData{
		AccessToken:  p.AccessToken,
		RefreshToken: p.RefreshToken,
		ExpiresAt:    p.ExpiresAt,
		ProjectID:    p.ProjectID,
	}
}

// oauthRefreshNeeded reports whether the stored connection's token is expired
// and a refresher exists for its provider. It also returns the project id the
// connection carries, so a caller that skips the refresh still propagates it.
func (h *ChatHandler) oauthRefreshNeeded(connectionID string) (needs bool, projectID string, err error) {
	conn, getErr := h.Repo.GetProviderConnectionByID(connectionID)
	if getErr != nil || conn == nil {
		return false, "", nil
	}
	provider := conn.Provider
	rawData := conn.Data
	var oauthData *providers.OAuthConnectionData
	if probe, ok := probeOAuthConnection(rawData); ok {
		oauthData = probe.oauthConnectionData()
	} else {
		// The probe could not read this blob (a member it expects to hold a
		// string holds something else), so take the general path exactly as
		// before rather than reading "" where the general path read a value.
		var connMap map[string]any
		if jsonErr := json.Unmarshal([]byte(rawData), &connMap); jsonErr != nil {
			return false, "", nil
		}
		oauthData = providers.ParseOAuthConnection(connMap)
	}
	if oauthData == nil {
		return false, "", nil
	}
	projectID = oauthData.ProjectID
	if oauthData.RefreshToken == "" || !oauthData.IsExpired() {
		return false, projectID, nil
	}
	if oauth.Get(provider) == nil {
		return false, projectID, nil
	}
	return true, projectID, nil
}

// refreshOAuthLocked performs the exchange and persists the result. The caller
// must hold the connection's refresh lock.
func (h *ChatHandler) refreshOAuthLocked(connectionID, currentToken string) (oauthTokenResult, error) {
	conn, getErr := h.Repo.GetProviderConnectionByID(connectionID)
	if getErr != nil || conn == nil {
		return oauthTokenResult{token: currentToken, passthrough: true}, nil
	}
	provider := conn.Provider
	rawData := conn.Data
	var connMap map[string]any
	if err := json.Unmarshal([]byte(rawData), &connMap); err != nil {
		return oauthTokenResult{token: currentToken, passthrough: true}, nil
	}
	oauthData := providers.ParseOAuthConnection(connMap)
	if oauthData == nil || oauthData.RefreshToken == "" {
		return oauthTokenResult{token: currentToken, passthrough: true}, nil
	}
	projectID := oauthData.ProjectID

	log.Info("oauth", "token expired, refreshing", "provider", provider, "project", projectID)
	var connPSD map[string]any
	if raw, ok := connMap["providerSpecificData"].(map[string]any); ok {
		connPSD = raw
	}
	refreshResult, err := oauth.Refresh(context.Background(), &oauth.Params{
		Client:               h.Client,
		Provider:             provider,
		RefreshToken:         oauthData.RefreshToken,
		AccessToken:          currentToken,
		ProviderSpecificData: oauth.StringMap(connPSD),
	})
	if err != nil {
		h.parkRejectedOAuthAccount(connectionID, err)
		return oauthTokenResult{token: currentToken, projectID: projectID, passthrough: true},
			fmt.Errorf("OAuth refresh for %s: %w", provider, err)
	}
	if refreshResult == nil {
		log.Error("oauth", "refresh returned no result", "provider", provider, "connection", connectionID)
		return oauthTokenResult{token: currentToken, projectID: projectID, passthrough: true},
			fmt.Errorf("OAuth refresh for %s: refresher returned no token", provider)
	}
	update := oauth.BuildConnectionUpdate(refreshResult)
	var existing map[string]any
	if err := json.Unmarshal([]byte(rawData), &existing); err != nil {
		log.Error("oauth", "unmarshal connection data failed", "conn", connectionID, "error", err)
		existing = make(map[string]any)
	}
	prevAccess, _ := existing["accessToken"].(string)
	oauth.SyncMirroredAPIKey(existing, provider, prevAccess, refreshResult.AccessToken)
	for k, v := range update {
		existing[k] = v
	}
	if refreshResult.ProjectID != "" {
		existing["projectId"] = refreshResult.ProjectID
	}
	mergedJSON, err := json.Marshal(existing)
	if err != nil {
		log.Error("oauth", "marshal connection data failed", "conn", connectionID, "error", err)
	} else if uerr := h.Repo.UpdateConnectionData(context.Background(), connectionID, string(mergedJSON)); uerr != nil {
		log.Error("oauth", "persist connection data failed", "conn", connectionID, "error", uerr)
	}
	newPID := projectID
	if refreshResult.ProjectID != "" {
		newPID = refreshResult.ProjectID
	}
	log.Info("oauth", "token refreshed", "provider", provider, "project", newPID)
	h.clearOAuthAccountPark(connectionID)
	closeAntigravityState(connectionID)
	return oauthTokenResult{token: refreshResult.AccessToken, projectID: newPID}, nil
}

// forceRefreshOAuthToken unconditionally refreshes the OAuth token for a connection ID.
func (h *ChatHandler) forceRefreshOAuthToken(connectionID string) (string, string, error) {
	if connectionID == "" {
		return "", "", nil
	}
	if h.Repo == nil || h.Repo.RawDB() == nil {
		return "", "", fmt.Errorf("no database repository available")
	}

	// The same per-connection lock the lazy path uses: a forced refresh must
	// not race an in-flight lazy one on the same single-use refresh token.
	var forced oauthTokenResult
	err := oauth.WithRefreshLock(connectionID, func() error {
		res, ferr := h.forceRefreshLocked(connectionID)
		forced = res
		return ferr
	})
	if err != nil {
		return "", "", err
	}
	return forced.token, forced.projectID, nil
}

// forceRefreshLocked is the body of a forced refresh, run while the caller
// holds the connection's refresh lock.
func (h *ChatHandler) forceRefreshLocked(connectionID string) (oauthTokenResult, error) {
	conn, err := h.Repo.GetProviderConnectionByID(connectionID)
	if err != nil {
		return oauthTokenResult{}, err
	}
	if conn == nil {
		return oauthTokenResult{}, fmt.Errorf("connection not found: %s", connectionID)
	}
	provider := conn.Provider
	rawData := conn.Data

	var connMap map[string]any
	if err := json.Unmarshal([]byte(rawData), &connMap); err != nil {
		return oauthTokenResult{}, err
	}

	oauthData := providers.ParseOAuthConnection(connMap)
	if oauthData == nil || oauthData.RefreshToken == "" {
		return oauthTokenResult{}, fmt.Errorf("no refresh token available")
	}

	// Use global OAuth refresh with deduplication and caching
	log.Info("oauth", "force refresh via global dedup", "provider", provider)
	var forcePSD map[string]any
	if raw, ok := connMap["providerSpecificData"].(map[string]any); ok {
		forcePSD = raw
	}
	result, err := oauth.Refresh(context.Background(), &oauth.Params{
		Client:               h.Client,
		Provider:             provider,
		RefreshToken:         oauthData.RefreshToken,
		Force:                true,
		ProviderSpecificData: oauth.StringMap(forcePSD),
	})
	if err == nil && result != nil {
		var existing map[string]any
		if err := json.Unmarshal([]byte(rawData), &existing); err != nil {
			log.Error("oauth", "unmarshal conn data failed", "conn", connectionID, "error", err)
			existing = make(map[string]any)
		}
		prevAccess, _ := existing["accessToken"].(string)
		oauth.SyncMirroredAPIKey(existing, provider, prevAccess, result.AccessToken)
		existing["accessToken"] = result.AccessToken
		if result.RefreshToken != "" {
			existing["refreshToken"] = result.RefreshToken
		}
		if result.ProjectID != "" {
			existing["projectId"] = result.ProjectID
		}
		existing["expiresAt"] = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second).Format(time.RFC3339)
		mergedJSON, err := json.Marshal(existing)
		if err != nil {
			log.Error("oauth", "marshal conn data failed", "conn", connectionID, "error", err)
		} else if uerr := h.Repo.UpdateConnectionData(context.Background(), connectionID, string(mergedJSON)); uerr != nil {
			log.Error("oauth", "persist connection data failed", "conn", connectionID, "error", uerr)
		}
		newPID := oauthData.ProjectID
		if result.ProjectID != "" {
			newPID = result.ProjectID
		}
		h.clearOAuthAccountPark(connectionID)
		return oauthTokenResult{token: result.AccessToken, projectID: newPID}, nil
	}
	if err != nil {
		if h.parkRejectedOAuthAccount(connectionID, err) {
			return oauthTokenResult{}, fmt.Errorf("OAuth refresh for %s: %w", provider, err)
		}
		log.Warn("oauth", "custom refresh failed, trying standard", "provider", provider, "conn", connectionID, "error", err)
	}

	// Fall back to standard OAuth2
	cfg, ok := providers.KnownOAuthConfigs[provider]
	if !ok {
		return oauthTokenResult{}, fmt.Errorf("no OAuth config for %s", provider)
	}

	log.Info("oauth", "force refresh (standard)", "provider", provider)
	tokenResp, err := providers.RefreshToken(cfg, oauthData.RefreshToken)
	if err != nil {
		h.parkRejectedOAuthAccount(connectionID, err)
		return oauthTokenResult{}, fmt.Errorf("OAuth refresh for %s: %w", provider, err)
	}

	update := tokenResp.BuildConnectionUpdate()
	var existing map[string]any
	if err := json.Unmarshal([]byte(rawData), &existing); err != nil {
		log.Error("oauth", "unmarshal conn data failed", "conn", connectionID, "error", err)
		existing = make(map[string]any)
	}
	prevAccess, _ := existing["accessToken"].(string)
	oauth.SyncMirroredAPIKey(existing, provider, prevAccess, tokenResp.AccessToken)
	for k, v := range update {
		existing[k] = v
	}
	mergedJSON, err := json.Marshal(existing)
	if err != nil {
		log.Error("oauth", "marshal conn data failed", "conn", connectionID, "error", err)
	} else if uerr := h.Repo.UpdateConnectionData(context.Background(), connectionID, string(mergedJSON)); uerr != nil {
		log.Error("oauth", "persist connection data failed", "conn", connectionID, "error", uerr)
	}

	h.clearOAuthAccountPark(connectionID)

	pid := ""
	if v, ok := existing["projectId"].(string); ok {
		pid = v
	}
	log.Info("oauth", "token refreshed", "provider", provider, "project", pid)
	return oauthTokenResult{token: tokenResp.AccessToken, projectID: pid}, nil
}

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

// handleGeminiStream processes Gemini stream SSE chunks and translates to OpenAI format.
// The stream drops the first SSE line (model metadata), then translates each content block SSE.
//
// start is when the request reached the handler, not when this function runs:
// it is called after the upstream answered with headers, which on this lane can
// be 30s later. Measuring TTFT from here reported single-digit milliseconds for
// a request whose first byte took half a minute, and the client's tokens/s —
// completion over (total - ttft) — came out an order of magnitude too low.
func (h *ChatHandler) handleGeminiStream(ctx context.Context, w http.ResponseWriter, upstream io.Reader, translateResponse bool, metrics *streamMetrics, start time.Time) error {
	hw := proxy.NewHeartbeatWriter(ctx, w, 0)
	defer hw.Close()
	flusher := proxy.WriteSSEHeaders(hw)
	geminiState := &translator.GeminiStreamState{SessionID: handlerutil.GetSessionID(ctx), APIKeyId: func() string {
		if k := requestKeyFromContext(ctx); k != nil {
			return k.ID
		}
		return ""
	}()}
	// A /v1/responses client is one hop further out: Gemini events become
	// OpenAI chunks here and those chunks become Responses events, so the
	// bridge consumes this branch's output instead of the raw writer.
	var bridge *executor.ResponsesBridge
	if translator.NeedsResponsesBridge(ctx) {
		bridge = newResponsesBridge(ctx, hw, flusher, metrics, start)
	}
	// One session per stream so the OpenAI→Claude translation state cannot
	// collide across concurrent requests; always cleared on exit.
	sessionKey := translator.NewSessionKey("gemini-stream")
	defer func() {
		if translateResponse {
			if endChunk := translator.EnsureStreamClosed(sessionKey); len(endChunk) > 0 {
				hw.Write(endChunk)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}
		translator.ClearStreamState(sessionKey)
	}()

	var totalChunks int
	var totalBytesWritten int
	err := proxy.ScanStream(upstream, func(chunk []byte) {
		chunkStr := strings.TrimSpace(string(chunk))
		if chunkStr == "" || chunkStr == "[DONE]" {
			return
		}

		// Unwrap antigravity envelope if present (SSE chunks may be wrapped as {"response": {...}})
		unwrapped := translator.UnwrapAntigravityResponse(chunk)

		// Translate each Gemini SSE chunk to OpenAI SSE chunk
		openaiChunk, err := translator.TranslateGeminiChunkToOpenAI(unwrapped, geminiState)
		if err != nil {
			log.Error("gemini", "chunk translate error", "error", err)
			return
		}
		if openaiChunk == nil {
			return
		}

		totalChunks++
		if metrics.TTFT == 0 {
			metrics.TTFT = time.Since(start).Milliseconds()
		}
		metrics.ResponseBuf.Write(openaiChunk)

		if bridge != nil {
			bridge.FeedFrames(openaiChunk)
			totalBytesWritten += len(openaiChunk)
			return
		}

		if translateResponse {
			// openaiChunk may have multiple SSE lines -- split and translate each
			for _, sse := range strings.Split(string(openaiChunk), "\n") {
				sse = strings.TrimSpace(sse)
				if !strings.HasPrefix(sse, "data: ") {
					continue
				}
				claudeChunk, tErr := translator.TranslateOpenAIToClaudeStreamSession(sessionKey, []byte(strings.TrimPrefix(sse, "data: ")))
				if tErr != nil {
					log.Error("gemini", "claude translate error", "error", tErr)
					continue
				}
				if claudeChunk == nil {
					continue
				}
				n, _ := hw.Write(claudeChunk)
				totalBytesWritten += n
			}
		} else {
			n, _ := hw.Write(openaiChunk)
			totalBytesWritten += n
		}
		if flusher != nil {
			flusher.Flush()
		}
	})
	if bridge != nil {
		// The upstream is fully drained, so the completion watchdog has nothing
		// left to give up on and must not fire into hw after this returns.
		bridge.StopCompletionWatchdog()
		bridge.Close()
	}
	if !translateResponse && bridge == nil {
		n, _ := hw.Write([]byte("data: [DONE]\n\n"))
		totalBytesWritten += n
		if flusher != nil {
			flusher.Flush()
		}
	}
	log.Info("gemini", "stream ended", "chunks", totalChunks, "bytesWritten", totalBytesWritten, "duration_ms", time.Since(start).Milliseconds(), "err", err)
	// Pull actual accumulated usage (incl. cached tokens) out of the session so
	// the log sees real numbers instead of the fallback estimate.
	if translateResponse {
		if usage := translator.GetStreamUsage(sessionKey); usage != nil {
			translator.SetUsage(ctx, usage)
		}
	} else if geminiState.Usage != nil {
		translator.SetUsage(ctx, geminiState.Usage)
	}
	return err
}

// handleGeminiNonStream translates a Gemini non-stream response to OpenAI format,
// and then to Claude format if translateResponse is true.
func (h *ChatHandler) handleGeminiNonStream(ctx context.Context, w http.ResponseWriter, upstream io.Reader, translateResp bool, metrics *streamMetrics) error {
	body, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return fmt.Errorf("read gemini response body: %w", err)
	}

	if metrics != nil {
		metrics.ResponseBuf.Write(body)
	}

	// Use the full translator which handles tool calls, thinking, etc.
	openaiResp, usage, err := translator.TranslateGeminiResponseToOpenAI(body)
	if err == nil && usage != nil {
		translator.SetUsage(ctx, usage)
	}
	if err != nil {
		// Fallback: write raw body
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write(body)
		return nil
	}

	if translator.NeedsResponsesBridge(ctx) {
		// The body is already Chat Completions at this point, so it goes
		// through the same converter the other non-streaming paths use.
		return h.respondAsResponses(ctx, w, openaiResp)
	}

	if translateResp {
		// OpenAI → Claude (Anthropic) format
		claudeResp, claudeUsage, tErr := translator.TranslateOpenAIToClaude(openaiResp)
		if tErr == nil && claudeUsage != nil {
			translator.SetUsage(ctx, claudeUsage)
		}
		if tErr != nil || claudeResp == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write(openaiResp)
			return nil
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write(claudeResp)
		return nil
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(openaiResp)
	return nil
}
