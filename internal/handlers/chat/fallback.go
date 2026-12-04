package chat

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/headroom"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/thinking"
	"9router/proxy/internal/tokensaver"
	"9router/proxy/internal/tracing"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/usagetracker"
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samber/lo"

	internalproxy "9router/proxy/internal/proxy"
)

// StatusClientClosedRequest is the canonical HTTP status for client connection aborts (nginx 499).
const StatusClientClosedRequest = 499

// clientClosedBody is the JSON body that travels with StatusClientClosedRequest.
// Single-sourced so the combo and account-fallback paths cannot drift apart.
const clientClosedBody = `{"error":{"message":"client closed request","type":"client_closed_request","code":499}}`

// persistAutoclawCredentials writes the tokens rotated during a chat request
// back to the connection row. AutoClaw rotates refresh_token on every call;
// leaving the consumed token on the row breaks the next request once the
// refresher's dedup cache expires.
func (h *ChatHandler) persistAutoclawCredentials(ctx context.Context, connectionID, accessToken, refreshToken string) error {
	if h.Repo == nil || connectionID == "" {
		return nil
	}
	conn, err := h.Repo.GetProviderConnectionByID(connectionID)
	if err != nil || conn == nil {
		return fmt.Errorf("load connection %s: %w", connectionID, err)
	}
	raw := map[string]any{}
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
			return fmt.Errorf("decode connection data: %w", err)
		}
	}
	deviceID := ""
	appKey := ""
	if old, _ := raw["apiKey"].(string); old != "" {
		if parts := strings.SplitN(old, "|", 3); len(parts) > 1 {
			deviceID = strings.TrimSpace(parts[1])
		}
		if parts := strings.SplitN(old, "|", 3); len(parts) > 2 {
			appKey = strings.TrimSpace(parts[2])
		}
	}
	// Older rows stored an access token in apiKey, so the pipe format is
	// absent. Recover the device id from providerSpecificData and fall back
	// to the client's constant app key rather than writing "bare||".
	if deviceID == "" {
		if specific, ok := raw["providerSpecificData"].(map[string]any); ok {
			deviceID, _ = specific["deviceId"].(string)
		}
	}
	if appKey == "" {
		appKey = "38d2391985e2369a5fb8227d8e6cd5e5"
	}
	// The refreshed token arrives as "Bearer <jwt>"; the credential format
	// stores the bare token in apiKey's first field.
	bare := strings.TrimPrefix(refreshToken, "Bearer ")
	raw["apiKey"] = bare + "|" + deviceID + "|" + appKey
	raw["refreshToken"] = bare
	raw["accessToken"] = accessToken
	encoded, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("encode connection data: %w", err)
	}
	return h.Repo.UpdateConnectionData(ctx, connectionID, string(encoded))
}

// borrowZenKeyForGo returns the identity and key of an active opencode-zen
// connection for the paid go lane, which shares the same backend account.
// Only used when no go connection exists at all; resolution goes through the
// standard connection path so health, stickiness and token refresh apply.
func (h *ChatHandler) borrowZenKeyForGo(ctx context.Context, model string) (connID, connName, connEmail, apiKey string, err error) {
	zenConns, err := h.Repo.ProviderConnectionsForRequest(ctx, "opencode-zen", true)
	if err != nil {
		return "", "", "", "", err
	}
	for _, c := range zenConns {
		connObj, connData, err := h.getBestConnectionWithContext(ctx, "opencode-zen", c.ID, nil, model)
		if err != nil || connObj == nil || connData == nil {
			continue
		}
		if apiKey := extractAPIKey(connData); apiKey != "" {
			return connObj.ID, connObjName(connObj), connObjEmail(connObj), apiKey, nil
		}
	}
	return "", "", "", "", fmt.Errorf("no active opencode-zen connection with an API key")
}

// handleAccountFallback attempts to forward a request with automatic account fallback.
func (h *ChatHandler) handleAccountFallback(
	ctx context.Context,
	w http.ResponseWriter,
	provider string,
	model string,
	pinnedConnectionID string,
	body []byte,
	isStream bool,
	translateResponse bool,
	endpoint string,
) error {
	if FallbackAttemptRecorderFrom(ctx) == nil {
		ctx = WithFallbackAttemptRecorder(ctx, NewFallbackAttemptRecorder())
	}
	// Per-model admission moved into tryForwardWithConnection, which every
	// dispatch path (this one, the combo loops, fusion) calls: one choke
	// point instead of one per path.
	body = repairToolCallIDsInJSON(body)
	// A pinned connection is the account the caller named, not the only one
	// allowed to serve: a provider-node prefix that resolves to one account
	// still fronts the node's whole rotation, so a retryable refusal on the
	// pin must reach the rest of it. The pin is kept as the first candidate
	// below instead of being attempted in a one-shot branch.
	//
	// A probe is the exception: it exists to report what one account does
	// right now, so it stays pinned to that account.
	var pinnedConn *models.ProviderConnection
	if pinnedConnectionID != "" {
		connObj, _, err := h.getBestConnectionWithContext(ctx, provider, pinnedConnectionID, nil, model)
		if err != nil {
			return fmt.Errorf("pinned connection %s: %w", pinnedConnectionID, err)
		}
		pinnedConn = connObj
		log.Debug("fallback", "pinned", "pinnedConn", pinnedConnectionID, "connObj", connObj.ID)
	}

	if pinnedConn == nil && !handlerutil.IsProbeContext(ctx) && !h.Repo.ProviderAvailableForRequest(ctx, provider, model) {
		log.Warn("fallback", "skip unhealthy", "provider", provider, "model", model)
		return fmt.Errorf("provider %s/%s is unhealthy", provider, model)
	}

	if pinnedConn == nil {
		observ.IncFallback(provider, model, observ.FallbackReasonUnhealthy)
	}

	allConns, err := h.Repo.ProviderConnectionsForRequest(ctx, provider, true)
	if pinnedConn == nil && (err != nil || len(allConns) == 0) {
		// opencode-go shares its backend account with opencode-zen: with no
		// go connection configured, borrow the key from an active zen
		// connection (key only — provider, BaseURL and lanes stay go).
		// Operator-requested; the borrow is logged so it stays visible.
		if provider == "opencode-go" {
			if connID, connName, connEmail, apiKey, bErr := h.borrowZenKeyForGo(ctx, model); bErr == nil {
				log.Warn("fallback", "opencode-go has no connection, borrowing opencode-zen key", "conn", connID)
				borrowParams := forwardRequestParams{
					Ctx: ctx, W: w, Provider: provider, Model: model,
					ConnectionID: connID, ConnName: connName, ConnEmail: connEmail,
					ConnData: &ConnectionData{APIKey: apiKey, ProxyPoolID: h.ResolveProviderProxyPoolID(provider)}, Body: body, Attempts: 1,
					IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
				}
				bFwdErr := h.tryForwardWithConnection(borrowParams)
				return opencodeClosureError(provider, model, h.walkPoolOnFreeTierRefusalFor(borrowParams, connID, connName, connEmail, bFwdErr))
			} else {
				log.Debug("fallback", "no zen key to borrow for opencode-go", "error", bErr)
			}
		}
		if cfg, ok := providers.KnownProviders[provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
			apiKey := cfg.DefaultAPIKey
			if apiKey == "" {
				apiKey = "public"
			}
			proxyPoolID := h.ResolveProviderProxyPoolID(provider)
			noAuthParams := forwardRequestParams{
				Ctx: ctx, W: w, Provider: provider, Model: model,
				ConnectionID: "default", ConnData: &ConnectionData{APIKey: apiKey, ProxyPoolID: proxyPoolID}, Body: body, Attempts: 1,
				IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
			}
			err := h.tryForwardWithConnection(noAuthParams)
			// The keyless free lane takes this branch, so the pool walk has to
			// run here too. Without it the operator's pool was walked on the
			// stored-connection path and silently abandoned on the one the
			// OpenCode free tier actually uses: the log showed conn=default, a
			// handful of proxies, then "free tier refused after retries".
			err = h.walkPoolOnFreeTierRefusalFor(noAuthParams, "default", "", "", err)
			if err != nil {
				// Same contract as the multi-connection loop's return: a
				// free-tier refusal leaves this path as the classified
				// answer, not the upstream body verbatim.
				return opencodeClosureError(provider, model, err)
			}
			return nil
		}
		observ.IncFallback(provider, model, observ.FallbackReasonNoConnection)
		return fmt.Errorf("no active connections for provider: %s", provider)
	}

	var strat db.ProviderStrategy
	affinityEligible := false
	// The request's settings holder, not a fresh row read: the rotation
	// strategy is one of the many consumers of the one settings read per
	// request.
	settings := h.settingsForRequest(ctx)
	if settings != nil {
		strat = connRotationStrategy(settings, provider)
		affinityEligible = isAffinityEligibleStrategy(strat.RotateStrategy)
	}
	// The rotation below stamps whichever row it reaches (selectByRecency) and
	// persists that stamp, so an account parked until its Codex quota resets
	// took the turn's rotation slot for a request it can never serve — and the
	// resolver then burned a second pass falling through its pin. Filter the
	// live set first; an all-parked list is kept as-is so the existing
	// "all excluded / all in cooldown" answer still applies.
	allConns = filterCodexQuotaExhausted(provider, allConns)

	// Codex plan order ranks the candidates by tier and replaces the strategy
	// sweep for Codex, the same trade the direct selection path makes: the
	// operator opted into tier order instead of rotation spread. Pins and
	// eligible session affinity still win, so the affinity hoist below runs
	// against the ranked list.
	ranked, planOrdered := h.rankCodexCandidatesByPlan(provider, allConns, settings)
	allConns = ranked

	// Apply provider connection routing strategy (round-robin, sticky, random) or session affinity
	if !planOrdered && len(allConns) > 1 && strat.RotateStrategy != "" && strat.RotateStrategy != "none" {
		sessionID := handlerutil.GetSessionID(ctx)
		hasAffinity := false
		if sessionID != "" && affinityEligible {
			if boundID, ok := h.getSessionAffinity().Get(provider, model, sessionID); ok && boundID != "" {
				for idx, c := range allConns {
					if c != nil && c.ID == boundID {
						if idx > 0 {
							bound := allConns[idx]
							copy(allConns[1:idx+1], allConns[0:idx])
							allConns[0] = bound
						}
						hasAffinity = true
						break
					}
				}
				if !hasAffinity {
					h.getSessionAffinity().Evict(provider, model, sessionID)
				}
			}
		}
		if !hasAffinity {
			effectiveStrat := strat
			if sessionID != "" && affinityEligible {
				effectiveStrat.StickyLimit = 1
			}
			allConns = h.applyConnectionStrategy(allConns, effectiveStrat)
		}
	}

	var seatBudgetMs int
	if settings := h.settingsForRequest(ctx); settings != nil {
		seatBudgetMs = settings.SeatAttemptBudgetMs
		if settings.ProviderOverrides != nil {
			if ov, ok := settings.ProviderOverrides[provider]; ok && ov.SeatBudgetMs > 0 {
				seatBudgetMs = ov.SeatBudgetMs
			}
		}
	}
	if seatBudgetMs > 0 {
		ctx = internalproxy.WithSeatBudget(ctx, seatBudgetMs)
	}

	// The strategy above ordered the rest of the rotation. The pin goes in
	// front of it so the named account is tried first; the remaining accounts
	// stay behind it for a retryable failure on the pin.
	if pinnedConn != nil {
		if handlerutil.IsProbeContext(ctx) {
			allConns = []*models.ProviderConnection{pinnedConn}
		} else {
			others := lo.Filter(allConns, func(c *models.ProviderConnection, _ int) bool {
				return c != nil && c.ID != pinnedConn.ID
			})
			allConns = append([]*models.ProviderConnection{pinnedConn}, others...)
		}
	}

	var excludeIDs []string
	// Pools already refused by an OpenCode free-tier gate in this turn. The
	// resolver filters them out, so the retry walks to the next egress instead
	// of burning a healthy account.
	excludedPools := map[string]bool{}
	var lastErr error
	for _, c := range allConns {
		if slices.Contains(excludeIDs, c.ID) {
			continue
		}
		connObj, connData, err := h.getBestConnectionWithContext(ctx, provider, c.ID, nil, model, excludedPools)
		if err != nil || connObj == nil {
			if lastErr == nil && err != nil {
				lastErr = err
			}
			continue
		}
		apiKey := extractAPIKey(connData)
		// agy-acp is credential-resolved by the executor from either a
		// referenced antigravity connection or copied tokens, so a blank
		// apiKey on the connection is valid.
		acpOptional := provider == "agy-acp" && connData != nil
		if apiKey == "" && !customJSONKeyOptional(connData) && !acpOptional {
			providerCfg, pErr := h.getProviderConfigCtx(ctx, provider, connData)
			if pErr == nil && providerCfg.DefaultAPIKey != "" {
				apiKey = providerCfg.DefaultAPIKey
			} else {
				if lastErr == nil {
					lastErr = fmt.Errorf("connection %s has no API key", connObj.ID)
				}
				continue
			}
		}
		// connObj, not the loop candidate: a candidate in cooldown can resolve
		// to a different account (force fallback), and the usage row, the logs
		// and the exclusion below must all name the account that was dialled.
		log.Debug("fallback", "connection", "conn", connObj.ID, "candidate", c.ID)
		attemptStart := time.Now()
		params := forwardRequestParams{
			Ctx: ctx, W: w, Provider: provider, Model: model,
			ConnectionID: connObj.ID, ConnName: connObjName(connObj), ConnEmail: connObjEmail(connObj),
			ConnData: connData, Body: body, Attempts: attemptCount(ctx),
			IsStream: isStream, TranslateResponse: translateResponse, Endpoint: endpoint,
		}
		// Count the attempt as load while it runs, including a long streaming
		// reply: least-busy reads these counts. The release below reports the
		// outcome, so a key that refused is deprioritized for a while.
		leastBusy.notePick(connObj.ID)
		err = h.tryForwardWithConnection(params)
		leastBusy.noteRelease(connObj.ID, err != nil)
		// A pool is many egresses behind ONE connection, but this loop advances
		// over connections. Without this walk a provider with one connection and
		// a hundred proxies got exactly one attempt per request, and the turn
		// failed while ninety-six egresses had never been tried.
		//
		// Each pass re-enters the forward, so the resolver's rotation hands back
		// a different proxy and the refused one is skipped. The bound is the pool
		// size: a hundred proxies is a hundred attempts, which is what the
		// operator asked for by assigning a hundred.
		err = h.walkPoolOnFreeTierRefusalWithExcluded(params, connObj.ID, connObjName(connObj), connObjEmail(connObj), excludedPools, err)
		if err == nil {
			RecordAttemptFromContext(ctx, connObj.ID, connObjName(connObj), provider, model, 200, nil, time.Since(attemptStart).Milliseconds())
			if sessionID := handlerutil.GetSessionID(ctx); sessionID != "" && affinityEligible {
				h.getSessionAffinity().Bind(provider, model, sessionID, connObj.ID)
			}
			return nil
		} else {
			lastErr = err
			observ.IncFallback(provider, model, observ.FallbackReasonUpstreamError)
			RecordAttemptFromContext(ctx, connObj.ID, connObjName(connObj), provider, model, 0, err, time.Since(attemptStart).Milliseconds())
			var ue *upstreamError
			if errors.As(lastErr, &ue) {
				if ue.StatusCode == http.StatusTooManyRequests || ue.StatusCode == http.StatusUnauthorized || ue.StatusCode == http.StatusForbidden {
					if sessionID := handlerutil.GetSessionID(ctx); sessionID != "" {
						h.getSessionAffinity().Evict(provider, model, sessionID)
					}
				}
			}
		}
		// A pinned connection whose assigned egress cannot serve must fail
		// closed: nothing left the process, and advancing to another account
		// would send the request over an egress the operator did not choose
		// for this request.
		if pinnedConn != nil && connObj.ID == pinnedConn.ID && isProxyEgressRefusal(lastErr) {
			log.Warn("fallback", "pinned egress refused, failing closed",
				"provider", provider, "model", model, "conn", connObj.ID)
			return lastErr
		}
		// A node-state refusal (contract ended, lifetime quota spent) answers 403, which
		// is a retryable status, so without this it would fall into the generic branch
		// below and park the connection for two minutes on the model *and* on the
		// account — for a fact about the node, not about the credential. The combo loops
		// already intercept it before their writers; the single-provider path arrives
		// here, through a pinned connection that skipped the selection-time check.
		if _, refused := providerLimitRefusal(lastErr); refused {
			log.Info("fallback", "provider node state, not locking the account",
				"provider", provider, "model", model, "conn", connObj.ID)
			excludeIDs = append(excludeIDs, connObj.ID)
			continue
		}
		// A custom JSON business endpoint may already have performed its
		// operation when it failed, so the answer is final: no other account
		// is tried and this one is not cooled down over a business error.
		if isCustomJSONConn(connData) {
			return lastErr
		}

		var ue *upstreamError
		if errors.As(lastErr, &ue) && providers.IsModelDeprecation(ue.StatusCode, ue.Body) {
			// A retired model fails on every account of this provider, so the
			// remaining connections are skipped and the badge the operator
			// needs is recorded before the client sees the 410 (#179). The
			// lastErr still returns when every account is out, so a direct
			// request keeps reporting the upstream's own body.
			h.recordModelDeprecation(ctx, provider, model, connObj.ID, ue)
			excludeIDs = append(excludeIDs, connObj.ID)
			lastErr = ue
			continue
		}
		// A model-level fault that is not a permanent deprecation (404,
		// model-scoped 429, or gateway fault 500-504) earns a transient
		// cooldown badge: the model is temporarily unavailable, not gone.
		// One cooldown per business request per model — deduped by the TTL
		// cache inside recordModelCooldown.
		if errors.As(lastErr, &ue) {
			h.recordModelCooldown(ctx, provider, model, connObj.ID, ue)
		}
		modelScoped := errors.As(lastErr, &ue) && providers.RetryModelScopedError(ue.StatusCode, extractErrorText(ue.Body), provider)
		if modelScoped || (errors.As(lastErr, &ue) && providers.RetryableStatusCodes[ue.StatusCode]) {
			if handlerutil.IsProbeContext(ctx) {
				excludeIDs = append(excludeIDs, connObj.ID)
				continue
			}
			if h.skipClassifiedEmptyContent(ctx, &excludeIDs, connObj.ID, provider, model, ue) {
				continue
			}
			// A free-tier refusal says nothing about the account or the model:
			// the gate is not serving this EGRESS at the moment. Exclude the
			// pool that served the attempt and retry the same account through
			// the next one; with every pool excluded the resolver stops
			// binding a pool (errNoUsablePool) and the retry goes direct.
			// Cooling the account down would mark it unhealthy over an egress
			// verdict, so the cooldown stays untouched.
			if isOpencodeFreeTierRefusal(provider, ue) {
				if poolID := connData.ProxyPoolID; poolID != "" {
					log.Warn("fallback", "opencode free-tier refusal, rotating proxy pool",
						"conn", connObj.ID, "provider", provider, "model", model, "pool", poolID)
					excludedPools[poolID] = true
					continue
				}
				log.Warn("fallback", "opencode free-tier refusal, not locking the account",
					"conn", connObj.ID, "provider", provider, "model", model)
				excludeIDs = append(excludeIDs, connObj.ID)
				continue
			}
			// A local queue refusal is not an upstream verdict: the account never
			// saw the request, so cooling it would park a healthy connection
			// because our own admission queue was busy.
			if isLocalQueueRefusal(ue) {
				log.Warn("fallback", "local queue full, not locking the account",
					"conn", connObj.ID, "provider", provider, "model", model)
				excludeIDs = append(excludeIDs, connObj.ID)
				continue
			}
			// Extract error text from upstream body for classification
			errorText := extractErrorText(ue.Body)
			// Get current backoff level from this connection
			currentBackoffLevel := h.Repo.GetConnectionBackoffLevel(ctx, connObj.ID)
			// Classify error to get dynamic cooldown; provider-scoped rules
			// key off the canonical provider the request routed to.
			classification := providers.ClassifyErrorForProvider(ue.StatusCode, errorText, currentBackoffLevel, provider, ue.Body)
			cooldownSec := retryableCooldownSec(ue.StatusCode, time.Duration(classification.CooldownMs)*time.Millisecond, ue, provider)
			errMsg := errorText
			if errMsg == "" {
				errMsg = fmt.Sprintf("%d upstream error", ue.StatusCode)
			}
			lockKey := canonicalLockModel(provider, model)
			// ignoreRateLimit skips the per-model locks too (see
			// comboLockRetryable): on a custom endpoint a model-scoped 429 is
			// the same upstream window, and the lock would block the next
			// request the toggle promised to keep serving.
			if !ctxConnIgnoresRateLimit(connData) {
				_ = h.Repo.LockConnectionModel(ctx, connObj.ID, lockKey, cooldownSec, classification.NewBackoffLevel)
				if lockKey != model {
					_ = h.Repo.LockConnectionModel(ctx, connObj.ID, model, cooldownSec, classification.NewBackoffLevel)
				}
			}
			// Account-scoped cooldown alongside the per-model locks, so the
			// selector can skip this account before spending a request
			// (upstream applyErrorState). Only lock if error is account-scoped,
			// not model-scoped (e.g. 401 auth issues, or a rule that said so
			// itself such as an NVIDIA NIM degraded cluster), so unrelated
			// models stay available.
			if classification.ModelScoped || isModelScopedError(ue.StatusCode, errorText, model, ue.Body) {
				if recErr := h.Repo.RecordConnectionScopedError(ctx, connObj.ID, model, "chat", ue.StatusCode, errorText, classification.NewBackoffLevel); recErr != nil {
					log.Warn("fallback", "record connection error failed", "conn", connObj.ID, "error", recErr)
				}
			} else if ctxConnIgnoresRateLimit(connData) {
				// The operator flagged this connection to keep serving while it
				// is rate limited, so the park is not written: the error is
				// recorded for the dashboard, the account stays in rotation, and
				// the next request tries it again. The per-model locks above
				// still stand.
				if recErr := h.Repo.RecordConnectionScopedError(ctx, connObj.ID, model, "chat", ue.StatusCode, errorText, classification.NewBackoffLevel); recErr != nil {
					log.Warn("fallback", "record connection error failed", "conn", connObj.ID, "error", recErr)
				}
				log.Info("fallback", "ignoring rate-limit park on flagged connection",
					"conn", connObj.ID, "provider", provider, "model", model, "status", ue.StatusCode)
			} else {
				// Account-level bans (permanent/severe account failures) use the
				// escalating lockout ladder keyed on the connection's consecutive
				// failure streak instead of a flat 24h cooldown.
				if providers.LooksLikeAccountDeactivated(errorText) {
					if until, _, lockErr := h.Repo.RecordConnectionAccountBanFailure(connObj.ID); lockErr != nil {
						log.Warn("fallback", "account ban lock failed", "conn", connObj.ID, "error", lockErr)
					} else {
						cooldownSec = int(until.Sub(time.Now().UTC()).Seconds())
					}
				}
				until := time.Now().UTC().Add(time.Duration(cooldownSec) * time.Second)
				if lockErr := h.Repo.LockConnectionRateLimit(ctx, connObj.ID, until, classification.NewBackoffLevel, ue.StatusCode, errorText); lockErr != nil {
					log.Warn("fallback", "rate limit lock failed", "conn", connObj.ID, "error", lockErr)
				}
				h.getSessionAffinity().EvictConnection(connObj.ID)
			}
			log.Warn("fallback", "connection locked", append([]any{
				"conn", connObj.ID, "provider", provider, "model", model,
				"lockKey", lockKey, "status", ue.StatusCode, "cooldown_s", cooldownSec,
			}, connIdentityKV(connObj)...)...)
			excludeIDs = append(excludeIDs, connObj.ID)
			continue
		}
		// A transport failure or an unlisted 5xx (500, 501, …) says nothing
		// about the request: another account may hold a working credential or
		// a working egress. Try it, but write no lock — a provider-wide outage
		// is not a credential fault, and parking every account would turn one
		// bad minute into a full rotation outage. A committed writer, a client
		// hangup or the gateway's own deadline is not retryable at all.
		if failoverWithoutPark(ctx, w, lastErr) {
			log.Warn("fallback", "failure, trying next account without parking", append([]any{
				"conn", connObj.ID, "provider", provider, "model", model, "error", lastErr,
			}, connIdentityKV(connObj)...)...)
			excludeIDs = append(excludeIDs, connObj.ID)
			continue
		}
		return lastErr
	}
	if lastErr != nil {
		return opencodeClosureError(provider, model, lastErr)
	}
	return fmt.Errorf("no available connections for provider: %s", provider)
}

// isProxyEgressRefusal reports the local "pool assigned but unusable"
// refusal tryForwardWithConnection builds before anything is dialed. Its body
// is written by this gateway, so the marker cannot come from an upstream echo.
func isProxyEgressRefusal(err error) bool {
	if errors.Is(err, internalproxy.ErrStrictProxyRequired) {
		return true
	}
	var ue *upstreamError
	return errors.As(err, &ue) &&
		ue.StatusCode == http.StatusBadGateway &&
		bytes.Contains(ue.Body, []byte(`"type":"proxy_error"`))
}

// failoverWithoutPark reports whether one account's failure is worth retrying
// on the next account of the same provider even though it is not one of the
// retryable statuses that parks the credential.
//
// The class is deliberately narrow. A request-scoped 4xx is the same answer on
// every account, so it stays terminal. A policy block is final for the whole
// turn. A transport failure or an unclassified 5xx is worth one attempt
// elsewhere because the credential, the connection or the egress may be what
// failed — but it never cools an account, since the next account may be the
// one that proves the provider itself is down.
func failoverWithoutPark(ctx context.Context, w http.ResponseWriter, err error) bool {
	if err == nil || writerCommitted(w) || isClientCanceled(ctx, err) || isGuardrailBlock(err) {
		return false
	}
	if isRequestDeadline(ctx) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return false
	}
	var ue *upstreamError
	if !errors.As(err, &ue) {
		// Transport failure (reset, TLS, DNS, proxy dial): no HTTP verdict at
		// all, so the account never answered and another path may.
		return true
	}
	if ue.Local {
		// A refusal this gateway produced itself never exercised the account.
		return false
	}
	return ue.StatusCode >= 500 && ue.StatusCode < 600 && !providers.RetryableStatusCodes[ue.StatusCode]
}

// opencodeClosureError turns a free-tier refusal that survived the executor's
// retries into a response the caller can act on, instead of forwarding the
// upstream body verbatim.
//
// The gate refuses in two shapes (see isOpencodeFreeTierRefusal): a 403
// FreeTierError when it is not serving free traffic from this egress at that
// moment, and a 429 FreeUsageLimitError once the free budget is spent. That is
// a temporary unavailability of a shared free tier, not a verdict on the
// caller's credentials — but a 403 is read as "you are not allowed" by every
// client, including this gateway's own callers, so an agent loop stops
// mid-tool-call and the user is left with a wall of text about downloading
// OpenCode.
//
// The classified answer keeps the caller's back-off honest: 429/503 plus a
// Retry-After, so a client waits and retries rather than giving up or assuming
// its key is wrong. The upstream's own wording is preserved in the message so
// the cause is still diagnosable, and the type names the condition so a client
// can branch on it without string matching.
type opencodeRefusalDetail struct {
	StatusCode int
	ErrorType  string
	Message    string
	RetryAfter int
}

func classifyOpencodeFreeTierRefusal(provider string, body []byte) opencodeRefusalDetail {
	msg := extractErrorText(body)
	lower := strings.ToLower(msg)
	// The type token is the stable half of the payload. extractErrorText keeps
	// only the message, and the usage-limit message ("Free usage limit reached.
	// Subscribe to OpenCode Go to keep going") names neither a rate limit nor a
	// quota — so the token has to be read for the shape to be classified.
	token := strings.ToLower(string(body))

	switch {
	case strings.Contains(lower, "not available in your country") ||
		strings.Contains(lower, "country_blocked") ||
		strings.Contains(lower, "country not allowed") ||
		strings.Contains(lower, "region"):
		return opencodeRefusalDetail{
			StatusCode: http.StatusForbidden,
			ErrorType:  "free_tier_region_blocked",
			Message:    fmt.Sprintf("OpenCode's free tier is not available in your region (%s). Route through a proxy pool in a supported country.", provider),
		}

	case isOpencodeQuotaRefusal(lower, token):
		return opencodeRefusalDetail{
			StatusCode: http.StatusTooManyRequests,
			ErrorType:  "free_tier_quota_exhausted",
			Message:    fmt.Sprintf("OpenCode free tier rate limit or quota exceeded for this egress. Retry in about 60s, rotate proxy pool, or use a paid %s key.", provider),
			RetryAfter: 60,
		}

	case strings.Contains(lower, "upgrade required") ||
		strings.Contains(lower, "upgrade_required") ||
		strings.Contains(lower, "client version") ||
		strings.Contains(lower, "version deprecated"):
		return opencodeRefusalDetail{
			StatusCode: http.StatusUpgradeRequired,
			ErrorType:  "free_tier_upgrade_required",
			Message:    "OpenCode client version is deprecated or requires upgrade.",
		}

	case strings.Contains(lower, "detect abuse traffic") ||
		strings.Contains(lower, "abuse") ||
		// The gate also words the same verdict without the word "abuse": "free
		// models aren't available ... from your current network". Both halves
		// are required — each appears alone in benign prose — so the pair is
		// matched conjunctively rather than by either phrase.
		(strings.Contains(lower, "free models aren't available") &&
			strings.Contains(lower, "from your current network")):
		return opencodeRefusalDetail{
			StatusCode: http.StatusServiceUnavailable,
			ErrorType:  "free_tier_abuse_detected",
			Message:    "OpenCode free tier gateway flagged abuse traffic on this egress. Route through a clean residential/ISP proxy pool, or retry in about 30s.",
			RetryAfter: 30,
		}

	default:
		const retryAfterSeconds = 30
		return opencodeRefusalDetail{
			StatusCode: http.StatusServiceUnavailable,
			ErrorType:  "free_tier_unavailable",
			Message: fmt.Sprintf(
				"OpenCode's free tier is not serving requests right now. This is an upstream condition rather than a problem with your request or credentials. Retry in about %ds, or use a paid %s key or another provider.",
				retryAfterSeconds, provider,
			),
			RetryAfter: retryAfterSeconds,
		}
	}
}

// isOpencodeQuotaRefusal reports whether the gate's answer is its usage-limit
// shape: the FreeUsageLimitError type token, or prose naming a rate limit or a
// quota (the 403 lane reports the same condition in words).
func isOpencodeQuotaRefusal(msg, token string) bool {
	return strings.Contains(token, "freeusagelimiterror") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many requests") ||
		strings.Contains(msg, "quota") ||
		strings.Contains(msg, "usage limit")
}

func opencodeClosureError(provider, model string, err error) error {
	var ue *upstreamError
	if !errors.As(err, &ue) || !isOpencodeFreeTierRefusal(provider, ue) {
		return err
	}
	detail := classifyOpencodeFreeTierRefusal(provider, ue.Body)
	// The gate announces a spent allowance's real reset in Retry-After. The
	// classifier can only guess, so a carrier beats the guess: overwriting it
	// with the hardcoded minute made the caller re-probe a spent egress long
	// before the window it was told to wait for. The 2h maxResetCooldown cap
	// still applies — this changes the source of the value, not the ceiling.
	if real, ok := upstreamRetryAfterSec(ue); ok {
		detail.RetryAfter = real
	}
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": detail.Message,
			"type":    detail.ErrorType,
			"code":    detail.StatusCode,
		},
	})
	log.Warn("fallback", "opencode free tier refused after retries; reporting classified failure",
		"provider", provider, "model", model, "type", detail.ErrorType, "status", detail.StatusCode,
		"retry_after_s", detail.RetryAfter)
	header := http.Header{
		"Content-Type": []string{"application/json"},
	}
	if detail.RetryAfter > 0 {
		header.Set("Retry-After", fmt.Sprint(detail.RetryAfter))
	}
	return &upstreamError{
		StatusCode: detail.StatusCode,
		Body:       body,
		Header:     header,
	}
}

// upstreamRetryAfterSec reads the wait the upstream named, clamped like every
// other announced cooldown. It reads the Retry-After header plus the body
// carriers retryAfterWait already knows, so a gate that announces the window in
// prose is honoured too. A missing or unparseable carrier reports false and the
// caller keeps the classifier's own estimate.
func upstreamRetryAfterSec(ue *upstreamError) (int, bool) {
	wait, ok := retryAfterWait(ue)
	if !ok || wait <= 0 {
		return 0, false
	}
	return ceilSeconds(min(wait, maxCooldownFor("opencode"))), true
}

// tryForwardWithConnection attempts a single upstream request using the given connection data.
// isAnthropicUpstream reports whether the request is headed to Anthropic's
// native Messages API (as opposed to an anthropic-compatible custom node).
func isAnthropicUpstream(provider string, cfg *providers.ProviderConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.UpstreamIsAnthropic {
		return true
	}
	if provider != "claude" && provider != "anthropic" {
		return false
	}
	if cfg == nil {
		return false
	}
	targetURL := cfg.BaseURL
	// Backward compatibility: if an unmigrated test or caller still supplies
	// the old header set, resolve the destination from it.
	if cfg.StaticHeaders != nil {
		if relayTarget, ok := cfg.StaticHeaders["x-relay-target"]; ok && relayTarget != "" {
			targetURL = relayTarget + cfg.StaticHeaders["x-relay-path"]
		}
	}
	return targetURL == "https://api.anthropic.com/v1/messages" ||
		strings.HasPrefix(targetURL, "https://api.anthropic.com/v1/messages?")
}

// servesClaudeMessages reports whether the provider's own endpoint speaks
// Anthropic Messages, so the body reaches it in Claude format and the reply
// comes back Claude-shaped.
//
// That is a different question from isAnthropicUpstream: Anthropic's own API
// additionally needs the beta query, the OAuth cloaking and the beta-flag
// merge below, none of which a third-party Messages endpoint wants. A provider
// declares the wire format on its registry entry (Format: "claude"), which is
// the same field the /v1/models metadata publishes.
func servesClaudeMessages(provider string, cfg *providers.ProviderConfig) bool {
	return cfg != nil && cfg.Format == providers.FormatClaude
}

func appendBetaQuery(u string) string {
	if strings.Contains(u, "beta=true") {
		return u
	}
	if strings.Contains(u, "?") {
		return u + "&beta=true"
	}
	return u + "?beta=true"
}

// forwardRequestParams bundles tryForwardWithConnection inputs. Ten positional
// params (including two adjacent bools) made call sites unreadable and
// extension error-prone; named fields fix the call sites while the function
// body intentionally keeps short local aliases.
type forwardRequestParams struct {
	Ctx               context.Context
	W                 http.ResponseWriter
	Provider          string
	Model             string
	RequestedModel    string
	ComboName         string
	Attempts          int
	Protocol          string
	StartedAt         time.Time
	ConnectionID      string
	ConnName          string // human-readable account name, for logs
	ConnEmail         string
	ConnData          *ConnectionData
	Body              []byte
	IsStream          bool
	TranslateResponse bool
	Endpoint          string
}

// streamNoteWriter wraps an io.Writer and stamps each non-empty write with the
// current time via note, so every streamed chunk is timed for gap/rate metrics.
// A nil note is a no-op.
type streamNoteWriter struct {
	w    io.Writer
	note func(time.Time)
}

func (s *streamNoteWriter) Write(p []byte) (int, error) {
	if s == nil || s.w == nil {
		return 0, nil
	}
	n, err := s.w.Write(p)
	if n > 0 && s.note != nil {
		s.note(time.Now())
	}
	return n, err
}

// resolveExecutor returns the executor that owns a provider, falling back to
// the Responses lane forwarder for a custom openai-compatible node.
//
// executorFor is an exact lookup, and a custom node's id is dynamic
// ("openai-compatible-responses-<suffix>"), so no registered executor can
// claim it. A node whose stored apiType is "responses" therefore reached the
// generic chat forwarder, which posts messages[] and nested tools to an
// endpoint that accepts only input[] and flat tools ("function tool name is
// required"). The fallback is consulted only when no executor matched, so
// codex, grok-cli, muse, opencode* and custom-JSON nodes keep their own.
func resolveExecutor(
	provider, wireModel string,
	cfg *providers.ProviderConfig,
	claudeNative, upstreamClaude bool,
	connData *ConnectionData,
) executor.Executor {
	if exec := executorFor(provider, connData); exec != nil {
		return exec
	}
	if claudeNative || upstreamClaude {
		return nil
	}
	if executor.UpstreamSpeaksResponses(provider, wireModel, cfg) {
		return executor.ForwardCompatibleResponses
	}
	return nil
}

func (h *ChatHandler) tryForwardWithConnection(f forwardRequestParams) error {
	ctx, w := f.Ctx, f.W
	provider, model := f.Provider, f.Model
	connectionID, connData := f.ConnectionID, f.ConnData
	// authType is a DB column, not part of the data blob; ForwardMinimaxCode
	// needs it to tell a desktop-app lease connection from an OAuth one.
	authType := ""
	if connData != nil {
		authType = connData.AuthType
	}
	body, isStream := f.Body, f.IsStream
	translateResponse, endpoint := f.TranslateResponse, f.Endpoint
	// A custom JSON business endpoint may already have performed its operation
	// when it failed, so the answer is final: no account rotation, no combo
	// fallback, and no zero-content probe that would replay an empty answer.
	customJSON := isCustomJSONConn(connData)
	// Per-model admission for custom providers, here rather than only in
	// handleAccountFallback: the combo dispatch paths (combo.go's OpenAI and
	// Messages loops, combo_fusion.go's panel calls) reach the upstream through
	// this one function, so a cap on a combo member is enforced on the combo
	// path too — the member fails over to the next one instead of serving.
	// A refusal carries Local=true, so failover moves on without cooling the
	// credential — it was never exercised.
	if err := h.admitPerModel(ctx, provider, model); err != nil {
		return err
	}
	// Unified thinking normalisation, inbound half: capture the client's
	// reasoning intent before any converter rewrites the body. model stays
	// the requested id for logs/usage; wireModel is suffix-free.
	body, wireModel, thinkingIntent := h.prepareInboundThinking(ctx, provider, model, body, f.Endpoint == "/v1/v1/messages" || f.Endpoint == "/v1/messages")
	ctx = translator.WithUsageCapture(ctx)

	providerCfg, err := h.getProviderConfigCtx(ctx, provider, connData)
	if err != nil {
		return fmt.Errorf("get config for %s/%s: %w", provider, model, err)
	}
	// A provider that publishes a second, Messages-shaped endpoint (upstream
	// registry transports[]) serves this request on it, so a /v1/messages
	// caller keeps its own wire end to end instead of being converted to Chat
	// Completions and back. The OpenAI lane is untouched: BaseURL and headers
	// are only rewritten when the request arrived on the Messages endpoint.
	if claudeMessagesRequest(endpoint) {
		providerCfg = withClaudeMessagesLane(providerCfg, connData)
	}
	// anthropic-compatible nodes fronting a Claude model need Anthropic-Beta flags (parity #3797).
	// WithStaticHeader copies the config and the map, so the shared registry entry is never mutated.
	if (provider == "claude" || strings.HasPrefix(provider, "anthropic-compatible-") || strings.HasPrefix(provider, "anthropic")) && strings.HasPrefix(model, "claude-") {
		if _, ok := providerCfg.StaticHeaders["Anthropic-Beta"]; !ok {
			providerCfg = providers.WithStaticHeader(providerCfg, "Anthropic-Beta",
				"prompt-caching-scope-2026-01-05, context-management-2025-06-27")
		}
	}

	// OAuth connections (e.g. Claude subscription logins) must authenticate
	// with "Authorization: Bearer" against the beta endpoint, matching the
	// Next.js dashboard (open-sse/executors/default.js + registry/claude.js).
	// Sending the OAuth access token via x-api-key makes api.anthropic.com
	// return 401 "API key is invalid" even after a successful token refresh.
	// A connection is OAuth when it only carries an accessToken (no apiKey).
	isAnthropic := isAnthropicUpstream(provider, providerCfg)
	// OAuth = connection carries only an accessToken, OR the token itself is
	// an Anthropic OAuth token (some connections store sk-ant-oat in APIKey).
	isOAuth := isAnthropic && connData != nil &&
		((connData.APIKey == "" && connData.AccessToken != "") ||
			strings.Contains(connData.APIKey, "sk-ant-oat"))
	if isOAuth {
		providerCfg.AuthHeader = "Authorization"
		providerCfg.AuthScheme = "bearer"
		if providerCfg.StaticHeaders != nil && providerCfg.StaticHeaders["x-relay-path"] != "" {
			providerCfg.StaticHeaders["x-relay-path"] = appendBetaQuery(providerCfg.StaticHeaders["x-relay-path"])
		} else {
			providerCfg.BaseURL = appendBetaQuery(providerCfg.BaseURL)
		}
	}

	apiKey := resolveProviderAuthToken(provider, connData, extractAPIKey(connData))
	if apiKey == "" {
		if providerCfg.DefaultAPIKey != "" {
			apiKey = providerCfg.DefaultAPIKey
		} else if !customJSONKeyOptional(connData) && provider != "agy-acp" {
			return &upstreamError{StatusCode: http.StatusUnauthorized, Body: []byte(`{"error":{"message":"no API key found","type":"auth_error","code":401}}`)}
		}
	}

	if connectionID != "" && !customJSON {
		rekey, _, err := h.refreshOAuthTokenIfExpired(connectionID, apiKey)
		if err == nil {
			apiKey = rekey
		} else {
			log.Warn("fallback", "OAuth token refresh error", "conn", connectionID, "error", err)
		}
	}
	apiKey = NormalizeProviderToken(provider, apiKey)

	// Token savers + provider-format normalization:
	// - /v1/messages (claudeNative): body stays Claude format; savers inject
	//   into top-level "system".
	// - /v1/chat/completions to an Anthropic upstream: the body is OpenAI
	//   format and would otherwise be forwarded raw; convert it to a
	//   spec-compliant Claude Messages payload (top-level system, tools,
	//   merged roles) — same conversion the dashboard applies server-side.
	// claudeNative indicates the CLIENT body is in Claude Messages format.
	// Requires an Anthropic upstream too: chat.go converts /v1/messages
	// requests for non-Anthropic providers (DeepSeek, OpenAI-compatible) to
	// OpenAI format before the fallback, and passing endpoint "/v1/v1/messages"
	// alone would wrongly inject a top-level "system" the upstream ignores.
	//
	// A /v1/messages client is only converted away from Claude format when the
	// upstream cannot answer in it. That is true of two kinds of provider: one
	// routing some of its models to a Messages endpoint (opencode-zen's Claude
	// and Qwen lanes), and one whose own endpoint speaks Messages outright
	// (minimax-code on MiniMax's mavis gateway). Both keep the client's own
	// wire format end to end — upstream resolveTransport picks the
	// sourceFormat-matched transport and skips translation.
	messagesClient := endpoint == "/v1/v1/messages" || endpoint == "/v1/messages"
	// A Messages-speaking provider answers a Messages client in its own wire
	// format, whichever of the two ways it earns that: a model routed to a
	// Messages endpoint (opencode-zen's Claude and Qwen lanes), or an endpoint
	// that speaks Messages outright (minimax-code on the mavis gateway).
	// Anthropic's own two provider ids are the third way, and they follow the
	// same rule chat.go applies when it decides whether to convert at all: it
	// keeps the body in Claude format for provider "claude"/"anthropic"
	// whatever base URL the connection carries. Mirrored here, because this
	// flag is also what says "the body arriving is Claude-shaped" — without
	// the name check a relay or proxy override made isAnthropic false, the
	// outbound thinking pass ran with target "openai", and
	// FilterToOpenAIFormatJSON rewrote a Claude body's tools into
	// {type:"function",function:{…}} on its way to a Messages API.
	claudeNative := messagesClient && (isAnthropic ||
		provider == "claude" || provider == "anthropic" ||
		executor.ServesMessagesEndpoint(provider, model) ||
		servesClaudeMessages(provider, providerCfg) ||
		// A provider that moved this request onto its Messages endpoint: the
		// body is Claude-shaped because the lane was chosen for this request,
		// not because the provider's registry entry declares one format.
		providerCfg.ClaudeMessagesURL != "")

	// upstreamClaude is what the executor needs to translate the Claude reply
	// back for a Chat Completions client. Anthropic's own API and a third-party
	// Messages endpoint both answer in Claude, so both take the caller's
	// anthropic-beta merge below; only Anthropic's own wants the beta query and
	// the OAuth cloaking, which stay on isAnthropic alone.
	upstreamClaude := isAnthropic || servesClaudeMessages(provider, providerCfg) || providerCfg.ClaudeMessagesURL != ""
	compressStart := time.Now()
	pipedBody, origTokens, savedTokens, savedPct := h.applyTokenSavers(ctx, body, claudeNative, provider, model)
	compressDurMs := int(time.Since(compressStart).Milliseconds())
	if compressDurMs <= 0 {
		compressDurMs = 1
	}
	// The mirror of the conversion below. A /v1/messages combo converts the
	// client's body once, for its FIRST member: when that member speaks Claude
	// the body is still Messages-shaped by the time a later member that does not
	// (cx/gpt-6.x, deepseek, …) is tried. Handing tool_use/tool_result blocks to
	// such an upstream loses them — buildResponsesBody keeps only blocks carrying
	// a "text" key — so the model never saw the output of its own tool call and
	// re-issued the same command forever.
	pipedBody = claudeBodyForNonClaudeUpstream(pipedBody, claudeNative, provider, model)
	var claudeToolMap map[string]string
	if upstreamClaude {
		if !claudeNative || bodySpeaksOpenAIChat(pipedBody) {
			// Raw OpenAI-format body would be invalid at the Messages API:
			// convert to a spec-compliant Claude payload (top-level system,
			// tools, merged roles) — what the dashboard does server-side.
			//
			// The body can be OpenAI-shaped even on a Claude-native provider:
			// a combo whose first member speaks Chat (cx/gpt-6-astra) converts
			// the client's Claude body once, for every member, so a later
			// Claude member inherits tools as {type:"function",function:{…}}
			// and the Messages API answers 400 "Input tag 'function'". The
			// provider name says nothing about the shape on the wire; the body
			// does.
			pipedBody = executor.EnsureClaudeMessagesFor(pipedBody, provider, model)
		}
		// The OpenAI→Claude conversion merges turns, so a client body whose
		// last message was a tool result can still land on an assistant turn.
		// A prefill is the client's own choice, so it is detected on the
		// pre-conversion body (upstream ensureTrailingUserTurn, claude.js:345-349).
		prefill := translator.ClaudeIntentionalPrefill(body)
		pipedBody = translator.EnsureTrailingUserTurnBody(pipedBody, prefill)

		// OAuth connections (or sk-ant-oat tokens) require Claude-Code-shaped requests:
		// billing-header system block + metadata.user_id + cloaked tools,
		// or the API 429s (anti-abuse fingerprinting).
		if isOAuth || strings.Contains(apiKey, "sk-ant-oat") {
			pipedBody = applyClaudeCloaking(pipedBody, apiKey, handlerutil.GetSessionID(ctx))
			var reqMap map[string]any
			if err := json.Unmarshal(pipedBody, &reqMap); err == nil {
				claudeToolMap = cloakClaudeTools(reqMap)
				if out, err := json.Marshal(reqMap, json.Deterministic(true)); err == nil {
					pipedBody = out
				}
			}
			pipedBody = translator.AnchorClaudeCacheWithTTL(pipedBody, h.claudeCacheTTL())
		}
	}

	if isAnthropic || upstreamClaude {
		pipedBody = executor.SanitizeClaudeThinkingBody(pipedBody)
	}

	// A body that asked for thinking summaries must not also carry the
	// redact-thinking beta: it asks Anthropic for signature-only thinking blocks
	// and would blank exactly what the client requested. The header map is
	// shared with the registry, so this edits a request-local copy.
	if isAnthropic && thinking.BodyMentionsThinking(pipedBody) && executor.WantsThinkingSummaries(pipedBody) {
		providerCfg.StaticHeaders = providers.WithoutBetaFlag(
			providerCfg.StaticHeaders, providers.AnthropicBetaRedactThinking,
		)
	}

	// The caller's own beta flags are merged into the upstream request instead of
	// being dropped: a client asking for a beta the gateway does not list would be
	// refused without ever being told why. The registry header map is shared, so
	// this edits a request-local copy (WithAnthropicBeta clones it).
	//
	// The gate is the wire, not the host: the Anthropic Messages lanes merge —
	// anthropic-compatible-* nodes, a claude/anthropic connection on a custom or
	// relay base URL, bedrock (UpstreamIsAnthropic), opencode-zen/go Claude lanes —
	// because a beta-gated field is refused there exactly as at api.anthropic.com.
	// MiniMax Code is the exception: mavis pins its own header set and must not
	// receive a caller-injected Anthropic-Beta, so both provider ids stay out.
	// Prior art: BerriAI/litellm 505f16fe8c6c6bb01ac64bd330b7c816ddcb7aab
	// (PR #55113) — LiteLLM prior art, NOT decolua parity. MergeAnthropicBeta
	// de-duplicates, so a flag the registry already sends is never repeated.
	if clientBeta := handlerutil.GetClientAnthropicBeta(ctx); clientBeta != "" && (isAnthropic || upstreamClaude) && !isMinimaxCodeProvider(provider) {
		merged := providers.MergeAnthropicBeta(providerCfg.StaticHeaders["Anthropic-Beta"], clientBeta)
		if merged != "" {
			providerCfg.StaticHeaders = providers.WithAnthropicBeta(providerCfg.StaticHeaders, merged)
		}
	}

	if isAnthropic {
		// Claude OAuth wants x-claude-code-session-id to agree with the
		// metadata.user_id the cloak generates, otherwise the API sees two
		// different sessions for one request.
		if isOAuth || strings.Contains(apiKey, "sk-ant-oat") {
			if sid := claudeSessionIDFromBody(pipedBody); sid != "" {
				if providerCfg.StaticHeaders["x-claude-code-session-id"] == "" {
					providerCfg.StaticHeaders = providers.WithHeader(
						providerCfg.StaticHeaders, "x-claude-code-session-id", sid,
					)
				}
			}
		}
	}

	// The caller's own anthropic-version takes precedence over the registry
	// default on Anthropic's own providers: a client that pins a version keeps it
	// instead of being rewritten to 2023-06-01. Gated on the provider id (not
	// isAnthropicUpstream, which keys off the resolved BaseURL) so the merge
	// applies even when a connection points at a non-anthropic.com upstream, and
	// so minimax-code (provider id "minimax-code", which pins its own version)
	// stays isolated.
	if provider == "claude" || provider == "anthropic" {
		if clientVersion := handlerutil.GetClientAnthropicVersion(ctx); clientVersion != "" {
			providerCfg.StaticHeaders = providers.WithHeader(providerCfg.StaticHeaders, "anthropic-version", clientVersion)
		}
	}

	// Sanitize tool schemas for all OpenAI-compatible providers (opencode, gemini-openai, etc.)
	// Fixes misplaced `required` inside `properties` and missing `items` for arrays.
	if sanitized, err := translator.SanitizeOpenAITools(pipedBody); err == nil && sanitized != nil && string(sanitized) != string(pipedBody) {
		log.Debug("fallback", "sanitized tools", "provider", provider, "model", model, "conn", connectionID[:min(8, len(connectionID))], "beforeBytes", len(pipedBody), "afterBytes", len(sanitized))
		pipedBody = sanitized
	} else if err != nil {
		log.Warn("fallback", "sanitize failed", "provider", provider, "model", model, "error", err)
	}
	// DeepSeek answers 400 "Tool names must be unique" for a request that
	// declares the same tool twice, so same-name definitions are collapsed at
	// the last point before dispatch — after every conversion (OpenAI →
	// Claude for an Anthropic upstream included), like upstream
	// dedupeTools in open-sse/handlers/chatCore.js. Scoped by model id, so no
	// other provider's tool array is touched.
	if deduped := translator.DedupeToolsDeepSeek(pipedBody, model); len(deduped) != len(pipedBody) {
		log.Debug("fallback", "deduped duplicate tool names", "provider", provider, "model", model)
		pipedBody = deduped
	}
	// Claude clients that declare an Exa/Tavily/BrowserMCP tool get the
	// superseded built-in web tools stripped, so the model is not offered two
	// ways to do the same thing (decolua/9router toolDeduper.js DEDUP_RULES,
	// master 5ae63d228). The gate is the calling client's wire format, not
	// the translated body shape: a combo can leave a /v1/messages caller on
	// an OpenAI-shaped body by the time a later member is tried.
	if translator.ClientFormatFrom(ctx) == translator.ClientFormatClaude {
		if deduped := translator.DedupeToolsClaudeMCP(pipedBody, "claude"); len(deduped) != len(pipedBody) {
			log.Debug("fallback", "deduped MCP web tools", "provider", provider, "model", model)
			pipedBody = deduped
		}
	}
	// DeepSeek (and Kimi) thinking mode requires every assistant message echoed
	// back with a reasoning_content field whenever the request declares tools;
	// OpenAI-shaped clients drop it when replaying history, and the API answers
	// 400 ("The reasoning_content in the thinking mode must be passed back to
	// the API") without it. A placeholder satisfies the validator; reasoning the
	// client really sent is preserved. Port of upstream
	// utils/reasoningContentInjector.js, run at the same last-point-before-
	// dispatch stage as the tool collapse above. Internal provider/model rules
	// decide applicability (any provider serving a deepseek/kimi model id), so
	// the call itself is unconditional on non-Claude lanes.
	if !upstreamClaude {
		pipedBody = executor.InjectReasoningContent(pipedBody, provider)
		if provider == "deepseek" {
			// DeepSeek V4 models think by default and reject required/named
			// tool_choice while thinking is on ("Thinking mode does not
			// support this tool_choice"); downgrade the pin to auto so the
			// turn is served instead of failing with 400.
			pipedBody = executor.NormalizeDeepSeekThinkingToolChoice(pipedBody)
		}
	}

	// Fit tool names exceeding MaxToolNameLength (64 chars) to prevent upstream HTTP 400.
	fittedBody, fittedToolMap := translator.FitToolNamesForProvider(pipedBody, provider)
	if len(fittedToolMap) > 0 {
		log.Debug("fallback", "fitted long tool names", "provider", provider, "model", model, "count", len(fittedToolMap))
		pipedBody = fittedBody
		w = executor.NewToolNameRestoringWriter(w, fittedToolMap)
		ctx = translator.WithToolNameMap(ctx, fittedToolMap)
		if claudeToolMap == nil {
			claudeToolMap = make(map[string]string, len(fittedToolMap))
		}
		for k, v := range fittedToolMap {
			claudeToolMap[k] = v
		}
	}

	// G11: a target whose wire format cannot fetch a remote image would receive
	// the URL as a dead string. Done here rather than inside a translator
	// because this is the one place that knows both the target provider and the
	// client's own body shape. Fail-open: any refusal leaves the body as-is.
	pipedBody = prefetchImagesForTarget(ctx, provider, model, providerCfg, pipedBody)

	// Codex Fast intent: the account's stored preference is the fallback, and a
	// body that carries its own intent wins. Applied after every body rewrite
	// above so a saver or a prefetch cannot reorder or drop the service tier.
	var accountFastOpt *bool
	if connData != nil && connData.ProviderSpecificData != nil {
		if v, ok := connData.ProviderSpecificData["codexFastMode"].(bool); ok {
			accountFastOpt = &v
		}
	}
	if fastBody, modified := ApplyCodexFastMode(ctx, pipedBody, provider, accountFastOpt); modified {
		pipedBody = fastBody
	}

	// Unified thinking normalisation, outbound half (port of open-sse
	// applyThinking and filterToOpenAIFormat). Runs last on the wire body so
	// no converter can resurrect a dialect the target rejects. Claude-native
	// clients author their own Claude thinking and keep their existing
	// handling.
	//
	// The target format is the wire the upstream speaks, not the shape the
	// client sent: a Responses-native upstream (opencode, muse, a custom
	// node on a /responses endpoint) reads reasoning:{effort,summary} and
	// rejects a top-level reasoning_effort, so the pass runs there too —
	// upstream applies the thinking pass for every target format
	// (open-sse/translator/index.js:137). The mandatory-reasoning clamp is
	// part of the writer, so the Responses lane gets it as well.
	if !claudeNative {
		target := "openai"
		switch {
		case executor.UpstreamSpeaksResponses(provider, wireModel, providerCfg):
			target = "openai-responses"
		case executor.IsCopilotResponsesModel(provider, wireModel):
			target = "openai-responses"
		case isAnthropic || upstreamClaude:
			// A provider whose own endpoint speaks the Messages format
			// (minimax-code on the mavis gateway) gets the Claude wire: its
			// body was converted above, and the OpenAI filter would strip the
			// tool_use blocks and rewrite its tools into a shape the Messages
			// API rejects.
			target = "claude"
		}
		pipedBody = thinking.ApplyJSON(pipedBody, target, provider, wireModel, thinkingIntent)
		if target == "openai" && !providerCfg.IsGeminiNative() {
			filtered, filterErr := translator.FilterToOpenAIFormatJSON(pipedBody, translator.FilterOptions{
				PreserveCacheControl:    translator.PreservesClaudeCacheControl(provider, wireModel),
				StrictReasoningRemoving: providers.StrictReasoningRemoving(provider),
				FlattenContent:          provider == "cloudflare-ai",
			})
			if filterErr != nil {
				// The request lost every message. The upstream answers an
				// empty messages array with a 400, so the gateway says so
				// itself instead of spending the call.
				return &upstreamError{
					StatusCode: http.StatusBadRequest,
					Body:       []byte(`{"error":{"type":"invalid_request_error","message":"the request carries no messages"}}`),
				}
			}
			pipedBody = filtered

			// Cloudflare's OpenAI-compatible endpoint rejects tool-call rounds for
			// models it does not declare tool-capable (e.g. llama-3.1-8b-instruct-fp8-fast).
			// The gateway's default capability is Tools:true for unknown models, so
			// ask the static registry instead of GetCapabilitiesForModel: only models
			// explicitly marked Tools:true keep their tool definitions and turns.
			// Everything else gets the same prose flattening combo fusion already
			// uses for panel models, preserving context without emitting tool_calls.
			if provider == "cloudflare-ai" && !providers.ExplicitToolSupport(provider, wireModel) {
				pipedBody = stripToolsForNonToolModel(pipedBody)
			}
		}
	}

	// A custom openai-compatible node answers 400 "max_tokens and
	// max_completion_tokens cannot both be set" on a streaming request that
	// carries both (repro: bansos/gpt-6-luna on api.sakoo.biz.id — whose
	// backend is GitHub models). A client may spell either field; when both
	// are present the explicit max_completion_tokens value wins and
	// max_tokens is dropped, and when the client sent neither the upstream's
	// own default is honoured.
	//
	// The condition is the wire the body is in, not the client endpoint that
	// reached here: a /v1/responses client is converted to Chat Completions
	// before this point when the target speaks Chat (a custom
	// openai-compatible node), and that conversion keeps both fields as sent.
	// Gating on the endpoint alone left the pair on the wire for exactly the
	// lane this fix came from. A Claude body and a Responses body carry
	// neither field, so the normalizer is a no-op there.
	if !claudeNative && !upstreamClaude && !executor.UpstreamSpeaksResponses(provider, wireModel, providerCfg) {
		pipedBody = normalizeChatTokenFields(pipedBody)
		// Operator-declared extraBody for an OpenRouter custom model: merged
		// after every rewrite above so none of them can drop it.
		pipedBody = h.applyCustomExtraBody(pipedBody, provider, wireModel)
	}
	// Hydrogen thinks by default and a small client max_tokens is consumed
	// before any output — the OpenAI-compat endpoint answers empty with
	// finish_reason=length. Floor it to the native lane's output floor (see
	// EnsureOpenAIHydrogenOutputFloor). Gated on the wire the upstream speaks,
	// not the client endpoint: a /v1/messages body was already converted to
	// Chat above (claudeBodyForNonClaudeUpstream) and hits the same endpoint.
	if providerCfg.IsGeminiOpenAICompat() {
		if floored := translator.EnsureOpenAIHydrogenOutputFloor(pipedBody); floored != nil {
			pipedBody = floored
		}
	}

	// Strict pattern validation: strip regex lookarounds and malformed patterns
	// that OpenAI, DeepSeek, and strict JSON Schema validators reject with HTTP 400.
	if !claudeNative && !upstreamClaude {
		pipedBody = sanitizeOutboundToolSchemas(pipedBody, provider)
	}

	start := time.Now()
	metrics := &streamMetrics{}
	var fwdErr error

	// The names behind this in-flight request. The forwarder carries both: for
	// a combo request RequestedModel is the combo the client asked for and
	// ComboName marks that a combo served it, while model/provider name the
	// member that is doing the work. The dashboard animates exactly that hop.
	requestedName := f.RequestedModel
	if requestedName == "" {
		requestedName = translator.RequestedModelFromContext(ctx)
	}
	comboName := f.ComboName
	usagetracker.GetTracker().TrackPendingRequested(requestedName, comboName, model, provider, connectionID, true, false)
	defer func() {
		hasErr := fwdErr != nil
		usagetracker.GetTracker().TrackPendingRequested(requestedName, comboName, model, provider, connectionID, false, hasErr)
	}()

	// A connection bound to a pool that cannot serve traffic must fail before
	// anything is sent: the first request is the one that would otherwise
	// escape from the real IP while the error only shows on the next attempt.
	httpClient, clientErr := h.getClientForConnection(connData)
	if clientErr != nil {
		// Marshalled, not concatenated: the pool name is user-supplied and a
		// quote in it produced a body that no longer parsed as JSON, so both
		// the client and the diagnostics reader saw "request failed" instead
		// of why the egress refused the request.
		errBody, mErr := json.Marshal(map[string]any{
			"error": map[string]string{"type": "proxy_error", "message": clientErr.Error()},
		})
		if mErr != nil {
			errBody = []byte(`{"error":{"type":"proxy_error","message":"proxy pool unavailable"}}`)
		}
		fwdErr = &upstreamError{StatusCode: http.StatusBadGateway, Body: errBody}
		// Failing closed on an unusable pool is a failed upstream attempt, and
		// upstream records it: the same condition throws out of proxyFetch.js
		// ("Proxy required but failed"), inside executor.execute, so chatCore.js
		// catches it and writes both the requestDetails error row and the
		// isError TrackPending. Assigning fwdErr before returning is also what
		// makes the deferred TrackPending above report isError=true, which is
		// how the topology card learns this provider failed.
		connName, connEmail := identityNames(h.connIdentityKVOr(f, connectionID))
		h.LogFailure(
			ctx,
			&UsageLogInfo{
				Provider:              provider,
				Model:                 model,
				ConnectionID:          connectionID,
				ConnName:              connName,
				ConnEmail:             connEmail,
				Endpoint:              endpoint,
				Egress:                resolveEgress(connData, providerCfg).LogValue(),
				OriginalInputTokens:   origTokens,
				SavedTokens:           savedTokens,
				SavedPercent:          savedPct,
				CompressionDurationMs: compressDurMs,
			},
			nil,
			fwdErr,
			time.Since(start).Milliseconds(),
			body,
			metrics,
		)
		log.Warn("fallback", "upstream blocked by proxy egress", "provider", provider, "model", model, "error", clientErr)
		return fwdErr
	}
	// The client carries the strict-proxy marker itself, but the executors'
	// DoRequest path sees only ctx, so the decision travels on both. A
	// connection with nothing proxied at all is left unmarked: strict there
	// means "never replay this request directly", not "a proxy must exist".
	if connData != nil && (connData.ProxyPoolID != "" || connData.ConnectionProxyEnabled || connData.StrictProxy) {
		ctx = internalproxy.WithStrictProxy(ctx, true)
	}
	if providers.IsLocalByDesign(provider) {
		ctx = internalproxy.WithAllowLoopback(ctx)
	}
	// Per-connection opt-in for private-network dials (issue #840): a connection
	// pointed at a local gateway or LAN peer carries allowPrivateNetworking.
	// The flag rides on ctx so the dial guard honors it for this request only.
	if connData != nil && connData.AllowPrivateNetworking {
		ctx = internalproxy.WithAllowPrivateNetworking(ctx)
	}
	sessionID := handlerutil.GetSessionID(ctx)

	// The outbound guardrail tap goes here, not inside a response handler:
	// this is the one point every dispatch path shares, so a provider with a
	// registered executor is covered by exactly the same policy as one
	// without. Placing it per handler left every executor-backed provider —
	// which is most of the catalog — completely unfiltered, while the unit
	// tests, which exercise a provider with no executor, still passed.
	//
	// The resolved policy goes on the context so the executors pick it up
	// where they write, and a stream is tapped at the writer itself, because a
	// buffered body could still be judged whole but a stream cannot be taken
	// back once its first byte is out.
	ctx = h.withOutboundPolicy(ctx)
	gtapWriter, gtap := guardrailTap(ctx, w, endpoint, isStream)
	if gtap != nil {
		// Closed on the way out so the held window is discharged on the error
		// paths below as well as the success one.
		w = gtapWriter
		defer gtap.Close()
	}

	// Provider-scope capacity limits (docs/provider-limits-plan.md, PR 2). A custom
	// provider is one upstream endpoint shared by every connection under it, so its
	// RPM/TPM/concurrency are enforced here — once per attempt, against the body
	// about to be sent — rather than in a middleware: the provider is only known
	// after model resolution, and a refusal must fail over to the next candidate
	// instead of ending the request.
	//
	// The slot is released when this attempt ends, on every path including
	// failover. Holding it for the rest of the request would let one pass lock the
	// node out of the concurrency it was granted (D6).
	providerSlot, providerRefusal := h.acquireProviderAttempt(ctx, provider, model, connectionID, pipedBody)
	if providerRefusal != nil {
		return providerRefusal
	}
	if providerSlot != nil {
		defer providerSlot.Release()
	}

	// Hand the usage meter a way to reconcile the limiter's TPM reservations —
	// the caller's own and this provider's — against what the turn actually cost.
	//
	// Both are read back off the context rather than recomputed: the limiter
	// estimated from the body it had already read, and estimating twice from a
	// body that may have been rewritten since would settle the charge against a
	// number that was never charged.
	reserved, keyReserved := middleware.ReservedTokensFromContext(ctx)
	if (keyReserved || providerSlot != nil) && h.RateLimiter != nil {
		clientKey := requestKeyFromContext(ctx)
		ctx = middleware.WithTokenSettler(ctx, func(actual int) {
			if keyReserved && clientKey != nil {
				if limit := h.RateLimiter.EffectiveTPM(ctx, h.rateLimitDefaults(), clientKey); limit > 0 {
					h.RateLimiter.SettleTokenUsage(clientKey.ID, limit, reserved, actual)
				}
			}
			// The provider's TPM is charged prompt-side and settled with the
			// turn's prompt+completion total, which is the accounting the plan
			// chose (D7, decision 3).
			providerSlot.Settle(actual)
		})
	}

	// Per-model admission control. The provider breaker above answers "is this
	// provider healthy at all?", which is the wrong question when one model in
	// a healthy provider starts failing deterministically: opening the provider
	// parks every sibling with it. This gate is scoped to the pair, so a bad
	// model sits out its cooldown while the rest of the provider keeps serving.
	//
	// Placed here, after the connection and the body are resolved and before
	// the dispatch writes a single byte: a model that is out of rotation must
	// not queue behind the concurrency slot above, and must not leave a partial
	// response behind for the caller to retry. The refusal is an upstream error
	// the same shape a failing model would have produced, so the caller's
	// fallover, locking and usage-accounting paths all handle it unchanged.
	//
	// A probe (POST /api/models/test) is exempt: it exists to report what the
	// model actually does right now, and answering "cooling down" would tell the
	// operator about the breaker instead of the model they asked to test.
	if !handlerutil.IsProbeContext(ctx) && !modelBreakerAllowed(provider, model) {
		retryAfter, _ := modelBreakerRetryAfter(provider, model)
		fwdErr = modelBreakerUnavailable(retryAfter)
		log.Warn("fallback", "model breaker refused", append([]any{
			"provider", provider, "model", model, "conn", connectionID, "retryAfter", retryAfter.String(),
		}, h.connIdentityKVOr(f, connectionID)...)...)
		return fwdErr
	}

	// Inject served route response headers (x-9router-provider, x-9router-model, etc.)
	// before any executor or forwarding function writes headers to w.
	injectRouteHeaders(w, provider, model, f.ComboName, f.Attempts)

	// The context budget of the request that is about to be served, so a client
	// can see how much of the window this turn used.
	injectContextHeaders(w, resolveContextBudget(ctx, provider, model, pipedBody))

	if exec := resolveExecutor(provider, wireModel, providerCfg, claudeNative, upstreamClaude, connData); exec != nil {
		execReq := &executor.Request{
			Ctx:          ctx,
			Client:       httpClient,
			Config:       providerCfg,
			Provider:     provider,
			APIKey:       apiKey,
			Body:         pipedBody,
			IsStream:     isStream,
			ConnectionID: connectionID,
			AuthType:     authType,
			APIKeyID: func() string {
				if k := requestKeyFromContext(ctx); k != nil {
					return k.ID
				}
				return ""
			}(),
			SessionID:      sessionID,
			ToolNameMap:    claudeToolMap,
			ClaudeClient:   endpoint == "/v1/v1/messages" || endpoint == "/v1/messages",
			TranslateResp:  translateResponse,
			UpstreamClaude: upstreamClaude && !claudeNative,
			ResponseBuf:    &streamNoteWriter{w: &metrics.ResponseBuf, note: metrics.NoteOutput},
			StartTime:      start,
			TTFT:           &metrics.TTFT,
		}
		if provider == "agy-acp" {
			acpData := map[string]any{}
			if connData != nil {
				if raw, jerr := json.Marshal(connData); jerr == nil {
					_ = json.Unmarshal(raw, &acpData)
				}
			}
			execReq.ACPCredentials = func(ctx context.Context, _ map[string]any, cid string) (string, string, time.Time, error) {
				return h.resolveACPCredentials(ctx, acpData, cid)
			}
		}
		// client_id cloaking: hand the connection's providerSpecificData
		// (fingerprintId) to executors that mimic an official client.
		if connData != nil && len(connData.ProviderSpecificData) > 0 {
			execReq.ConnData = connData.ProviderSpecificData
		}
		// Cross-process session coordination (e.g. Freebuff leases): nil
		// when no repo (tests), so executors fall back to memory only.
		if h.Repo != nil {
			execReq.Leases = h.Repo
		}
		if provider == "autoclaw" && h.Repo != nil {
			execReq.PersistCredentials = h.persistAutoclawCredentials
		}
		fwdErr = exec(w, execReq)
		execReq.Release()
	} else if providerCfg.IsGeminiNative() {
		fwdErr = h.forwardGeminiNativeRequest(ctx, w, provider, providerCfg, apiKey, connectionID, pipedBody, isStream, translateResponse, metrics, httpClient, start)
	} else {
		fwdErr = h.forwardRequest(ctx, w, providerCfg, apiKey, pipedBody, isStream, translateResponse, metrics, httpClient, provider, upstreamClaude, claudeNative)
	}

	// A tap that cut the stream must win over whatever the dispatch returned:
	// the dispatch succeeded as far as it knew, so a blocked stream would
	// otherwise be logged, billed, and cooled down as a served turn.
	fwdErr = guardrailStreamOutcome(gtap, fwdErr)

	var ue *upstreamError
	// An account that is already parked for a dead grant never gets a forced
	// refresh: the refresh has already been refused, and re-spending the
	// single-use token on the same request would only log the rejection again
	// and re-park. The 401 stands and the account loop below moves on.
	// A custom JSON business endpoint has no OAuth token to refresh, so it is
	// excluded from the reactive refresh as well. credentialRejected widens the
	// trigger from a bare 401 to a 403 whose body names the token, which is how
	// Kiro reports an expired access token.
	if errors.As(fwdErr, &ue) && credentialRejected(ue) && connectionID != "" && !customJSON && !connectionParkedForReauth(h, connectionID) {
		refreshedKey, _, rErr := h.forceRefreshOAuthToken(connectionID)
		if rErr == nil && refreshedKey != "" && refreshedKey != apiKey {
			log.Info("fallback", "reactive 401 token refresh success, retrying request", "conn", connectionID)
			apiKey = NormalizeProviderToken(provider, refreshedKey)
			if exec := resolveExecutor(provider, wireModel, providerCfg, claudeNative, upstreamClaude, connData); exec != nil {
				retryReq := &executor.Request{
					Ctx:           ctx,
					Client:        httpClient,
					Config:        providerCfg,
					Provider:      provider,
					APIKey:        apiKey,
					Body:          pipedBody,
					IsStream:      isStream,
					ClaudeClient:  endpoint == "/v1/v1/messages" || endpoint == "/v1/messages",
					TranslateResp: translateResponse,
					ConnectionID:  connectionID,
					AuthType:      authType,
					APIKeyID: func() string {
						if k := requestKeyFromContext(ctx); k != nil {
							return k.ID
						}
						return ""
					}(),
					SessionID:      sessionID,
					ToolNameMap:    claudeToolMap,
					UpstreamClaude: upstreamClaude && !claudeNative,
					ResponseBuf:    &streamNoteWriter{w: &metrics.ResponseBuf, note: metrics.NoteOutput},
					StartTime:      start,
					TTFT:           &metrics.TTFT,
				}
				if provider == "agy-acp" {
					acpData := map[string]any{}
					if connData != nil {
						if raw, jerr := json.Marshal(connData); jerr == nil {
							_ = json.Unmarshal(raw, &acpData)
						}
					}
					retryReq.ACPCredentials = func(ctx context.Context, _ map[string]any, cid string) (string, string, time.Time, error) {
						return h.resolveACPCredentials(ctx, acpData, cid)
					}
				}
				// Same client_id cloaking as the first attempt: a refreshed
				// retry without ConnData would fall back to a random id and
				// re-brand the request mid-conversation.
				if connData != nil && len(connData.ProviderSpecificData) > 0 {
					retryReq.ConnData = connData.ProviderSpecificData
				}
				if h.Repo != nil {
					retryReq.Leases = h.Repo
				}
				fwdErr = exec(w, retryReq)
				retryReq.Release()
			} else if providerCfg.IsGeminiNative() {
				fwdErr = h.forwardGeminiNativeRequest(ctx, w, provider, providerCfg, apiKey, connectionID, pipedBody, isStream, translateResponse, metrics, httpClient, start)
			} else {
				fwdErr = h.forwardRequest(ctx, w, providerCfg, apiKey, pipedBody, isStream, translateResponse, metrics, httpClient, provider, upstreamClaude, claudeNative)
			}
		}
	}

	// Codex answers an exhausted 5h/7d window with a 429 carrying
	// usage_limit_reached and the exact reset. Caching it lets the next
	// picker pass skip this account instead of spending a request to
	// rediscover the same 429 (mirrors the Antigravity quota cache).
	//
	// When the body carries no reset, read live quota instead — throttled to
	// one wham call per 30s per connection. That only blocks the account if
	// the reading is actually exhausted, so a per-request or burst 429 on an
	// otherwise healthy account caches a healthy reading and blocks nothing.
	if errors.As(fwdErr, &ue) && provider == "codex" && connectionID != "" && ue.StatusCode == http.StatusTooManyRequests {
		if resetAt := NoteCodexQuotaError(connectionID, ue.StatusCode, ue.Body); resetAt != nil {
			log.Info("fallback", "codex quota exhausted, cached until reset", "conn", shortConnID(connectionID), "resetAt", resetAt.Format(time.RFC3339))
		} else if _, qErr := RefreshCodexQuota(ctx, httpClient, connectionID, apiKey); qErr != nil {
			log.Debug("fallback", "codex quota refresh failed", "conn", shortConnID(connectionID), "error", qErr)
		}
	}

	latencyMs := time.Since(start).Milliseconds()

	// Lightweight request trace for /debug/traces (provider/model latency).
	//
	// A client that hung up mid-stream is not a served turn: the failure row
	// below carries whatever usage the stream had already reported, and the
	// daily error aggregate skips it (upsertDailyUsageError returns on
	// "canceled"). Promoting it to `completed` wrote a billed success row for
	// a reply the client never received.
	completed := fwdErr == nil
	if !completed && (metrics == nil || metrics.ResponseBuf.Len() == 0) {
		clearRouteHeaders(w)
	}

	status := "error"
	var zc *internalproxy.ZeroContentError
	if completed {
		status = strconv.Itoa(http.StatusOK)
	} else if isClientCanceled(ctx, fwdErr) {
		status = strconv.Itoa(StatusClientClosedRequest)
	} else if errors.As(fwdErr, &zc) {
		status = strconv.Itoa(http.StatusOK)
	} else if ue, ok := fwdErr.(*upstreamError); ok && ue.StatusCode > 0 {
		status = strconv.Itoa(ue.StatusCode)
	}
	tracing.Record(tracing.Span{
		Provider:   provider,
		Model:      model,
		Status:     status,
		DurationMs: latencyMs,
		TTFTMs:     metrics.TTFT,
	})

	usage := translator.GetAndClearUsage(ctx)
	if completed {
		// A dashboard "Test" probe (POST /api/models/test) is dispatched into
		// this very handler, and it reaches the provider for real — but it is
		// not operator traffic. Recording it wrote a usageHistory row and a
		// byProvider bucket, so the probed provider appeared on the Usage
		// Overview topology map having "served" a request nobody sent, and
		// the daily totals counted a token bill that was never metered
		// (#280). Every other probe side effect here is already gated on the
		// context; this is the one that was not.
		if handlerutil.IsProbeContext(ctx) {
			fwdErr = nil
			return nil
		}
		// Clear any existing model lock on success (matching Next.js clearAccountError).
		lockKey := canonicalLockModel(provider, model)
		if unlockErr := h.Repo.UnlockConnectionModel(ctx, connectionID, lockKey); unlockErr != nil {
			log.Warn("fallback", "unlock failed", "provider", provider, "model", lockKey, "error", unlockErr)
		}
		if lockKey != model {
			_ = h.Repo.UnlockConnectionModel(ctx, connectionID, model)
		}
		// A served request also clears the account-scoped cooldown, so an
		// account that recovered is not kept out of rotation until the
		// cooldown expires on its own.
		if clearErr := h.Repo.ClearConnectionRateLimit(ctx, connectionID); clearErr != nil {
			log.Warn("fallback", "rate limit clear failed", "conn", connectionID, "error", clearErr)
		}
		// A served request proves the account is usable again, so drop the
		// account-ban failure streak: the next ban starts from the base
		// cooldown rather than climbing the ladder.
		if clearErr := h.Repo.ClearConnectionAccountBanLock(connectionID); clearErr != nil {
			log.Warn("fallback", "account ban clear failed", "conn", connectionID, "error", clearErr)
		}
		// A served request proves the account is usable again, so drop any
		// cached quota block rather than leaving it to expire on its own.
		if provider == "codex" {
			ClearCodexQuotaBlock(connectionID)
		}
		// A served request proves the model is alive, so a badge recorded by
		// an earlier 410 must not outlive it (#179).
		h.clearModelDeprecation(provider, model)
		// The same verdict for the per-model breaker: the model answered, so
		// its failure count and any cooldown escalation start over. Without
		// this a model that recovered on its own would still pay for the
		// outage it already served through.
		modelBreakerSuccess(provider, model)
		if usage == nil {
			usage = &translator.OpenAIUsage{}
		}
		reqModel := f.RequestedModel
		if reqModel == "" {
			reqModel = translator.RequestedModelFromContext(ctx)
		}
		if reqModel == "" {
			reqModel = model
		}
		protocol := f.Protocol
		if protocol == "" {
			protocol = resolveProtocol(endpoint)
		}
		startedAt := f.StartedAt
		if startedAt.IsZero() {
			startedAt = time.Now().Add(-time.Duration(latencyMs) * time.Millisecond)
		}

		logInfo := &UsageLogInfo{
			Provider:              provider,
			Model:                 model,
			RequestedModel:        reqModel,
			ComboName:             f.ComboName,
			Protocol:              protocol,
			CacheSource:           resolveCacheSource(usage),
			StartedAt:             startedAt,
			ConnectionID:          connectionID,
			APIKey:                apiKey,
			Endpoint:              endpoint,
			Egress:                resolveEgress(connData, providerCfg).LogValue(),
			OriginalInputTokens:   origTokens,
			SavedTokens:           savedTokens,
			SavedPercent:          savedPct,
			CompressionDurationMs: compressDurMs,
		}
		logInfo.ConnName, logInfo.ConnEmail = identityNames(h.connIdentityKVOr(f, connectionID))
		h.logUsage(ctx, logInfo, usage, latencyMs, body, metrics)
		metrics.ResponseBuf.Reset()
		fwdErr = nil
		return nil
	}

	// Consume any terminal usage even when streaming aborts, then persist one
	// failure row. A later fallback attempt gets its own usage holder because
	// the outer handler installs capture once and tryForward never replaces it.
	statusCode := 0
	if errors.As(fwdErr, &ue) {
		statusCode = ue.StatusCode
	} else if errors.As(fwdErr, &zc) {
		statusCode = http.StatusOK
	}
	identity := h.connIdentityKVOr(f, connectionID)
	// Every failure line below carries the egress: a 401/429 from a provider
	// that rate-limits by IP is only diagnosable if the log says whether the
	// request actually left through the pool.
	identity = append(identity, "egress", resolveEgress(connData, providerCfg).LogValue())
	connName, connEmail := identityNames(identity)
	reqModel := f.RequestedModel
	if reqModel == "" {
		reqModel = translator.RequestedModelFromContext(ctx)
	}
	if reqModel == "" {
		reqModel = model
	}
	protocol := f.Protocol
	if protocol == "" {
		protocol = resolveProtocol(endpoint)
	}
	startedAt := f.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().Add(-time.Duration(latencyMs) * time.Millisecond)
	}

	h.LogFailure(
		ctx,
		&UsageLogInfo{
			Provider:              provider,
			Model:                 model,
			RequestedModel:        reqModel,
			ComboName:             f.ComboName,
			Protocol:              protocol,
			StartedAt:             startedAt,
			ConnectionID:          connectionID,
			ConnName:              connName,
			ConnEmail:             connEmail,
			APIKey:                apiKey,
			Endpoint:              endpoint,
			Egress:                resolveEgress(connData, providerCfg).LogValue(),
			OriginalInputTokens:   origTokens,
			SavedTokens:           savedTokens,
			SavedPercent:          savedPct,
			CompressionDurationMs: compressDurMs,
		},
		usage,
		fwdErr,
		latencyMs,
		body,
		metrics,
	)
	metrics.ResponseBuf.Reset()
	if isClientCanceled(ctx, fwdErr) {
		log.Info("fallback", "client canceled request", append([]any{
			"provider", provider, "model", model,
		}, identity...)...)
	} else if projectProbeCached(connectionID) {
		log.Debug("fallback", "upstream skipped (cached no-project)", append([]any{
			"provider", provider, "model", model, "error", fwdErr,
		}, identity...)...)
	} else if errors.As(fwdErr, &zc) {
		log.Warn("fallback", "upstream returned zero usable content", append([]any{
			"provider", provider, "model", model,
			"status", statusCode,
		}, identity...)...)
	} else {
		log.Warn("fallback", "upstream failed", append([]any{
			"provider", provider, "model", model,
			"status", statusCode, "error", fwdErr,
		}, identity...)...)
	}

	if !errors.As(fwdErr, &zc) {
		observ.IncUpstreamError(provider, model, statusCode)
	}
	// The per-model verdict on the same failure. Only a model-scoped class is
	// charged (modelBreakerFailure drops the rest), so a provider-scoped 5xx or
	// a transport error stays with the provider breaker above and a 429 stays
	// with the account-rotation layer — charging any of them here would park
	// every model of a briefly-down provider, which is the failure this layer
	// exists to prevent.
	//
	// A transport failure carries no status; it is charged as 503, which is the
	// same verdict the provider breaker in forward.go gives it, and its scope
	// is provider, so the classification drops it before anything is counted.
	if errors.As(fwdErr, &ue) && !ue.Local && !isClientCanceled(ctx, fwdErr) {
		modelBreakerFailure(provider, model, ue.StatusCode, ue.Body)
	}
	// A client that hung up is not an upstream failure. Returning the raw error
	// here made every abort surface as a bare 502 at the write sites in chat.go:
	// the caller saw "upstream error: context canceled" and the request log
	// recorded a 5xx for a disconnect the gateway did not cause. The combo path
	// already reports this as 499, so the two agree.
	if isClientCanceled(ctx, fwdErr) {
		return &upstreamError{StatusCode: StatusClientClosedRequest, Body: []byte(clientClosedBody)}
	}
	// The gateway's own end-to-end bound expiring is a gateway timeout, not a
	// lost upstream socket: the client needs to know the request was cut by
	// policy rather than by a broken connection, because only one of those is
	// worth retrying unchanged.
	//
	// Local is set for the same reason a full local queue sets it: the account
	// was never exercised, the gateway simply stopped waiting. Without it the
	// 504 would fall into the gateway-fault branch of recordModelCooldown and
	// park a healthy connection for a delay the operator configured.
	if isRequestDeadline(ctx) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &upstreamError{StatusCode: http.StatusGatewayTimeout, Body: requestDeadlineBody(), Local: true}
	}
	return fwdErr
}

// requestDeadlineBody is the JSON body that travels with a 504 caused by the
// gateway's end-to-end request bound.
func requestDeadlineBody() []byte {
	return []byte(`{"error":{"message":"request exceeded the gateway's total request timeout","type":"server_error","code":"gateway_timeout"}}`)
}

// isClientCanceled reports whether the client that asked for this response
// went away. A deadline the gateway set for itself is not that: the dashboard
// model probe wraps its own call in a 45s timeout, and treating that expiry as
// a hangup reported "HTTP 499: client closed request" for a model that was
// merely still queued upstream. Only an explicit cancel counts, plus the 499
// this package already produced.
func isClientCanceled(ctx context.Context, err error) bool {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return true
	}
	var ue *upstreamError
	if errors.As(err, &ue) && ue.StatusCode == StatusClientClosedRequest {
		return true
	}
	return false
}

// applyTokenSavers runs RTK compression, cross-turn dedup, context
// compaction and prompt injection on the request body. claudeNative indicates
// the body is in Claude Messages format (endpoint /v1/messages): system
// prompts must go to the top-level "system" field — a role:"system" message
// is rejected by the Anthropic API. provider/model name the upstream that
// will serve the request, which is what sizes the compaction budget.
// false from compress/inject means nothing changed (or unparseable) — keep original, not a failure.
// recordPersonaInjection books a persona prompt injection into the running
// token totals.
//
// A style prompt does not compress anything: it adds a system prompt the
// provider is about to be billed for. The totals therefore track the body the
// provider receives — OriginalInputTokens rises by the prompt's own size, and
// SavedTokens falls by the same amount, because nothing was saved.
//
// Without this, a request that only had Caveman/Ponytail/ADHD switched on
// left both totals at 0, and the usage page skipped the analytics row
// entirely: the operator saw no compression activity on an instance where a
// saver demonstrably ran on every request.
func recordPersonaInjection(origTokens, savedTokens *int, beforeLen, afterLen int) {
	if afterLen <= beforeLen {
		return
	}
	added := (afterLen - beforeLen) / 4
	if added <= 0 {
		return
	}
	*origTokens += added
	*savedTokens -= added
	if *savedTokens < 0 {
		*savedTokens = 0
	}
}

// claudeCacheTTL is the operator's head-anchor prompt-cache window. It reads
// through TokenSaver because that config is already the per-request settings
// snapshot the chat handler refreshes after every dashboard save.
func (h *ChatHandler) claudeCacheTTL() string {
	if h.TokenSaver == nil {
		return translator.ClaudeCacheTTL5m
	}
	return h.TokenSaver.ClaudeCacheTTL()
}

func (h *ChatHandler) applyTokenSavers(ctx context.Context, body []byte, claudeNative bool, provider, model string) ([]byte, int, int, int) {
	// X-9Router-Token-Saver: off|0|false|bypass opts the whole request out of
	// every token saver — RTK, Caveman, Ponytail, ADHD, Headroom, system prompt
	// prefix/suffix — and the body is forwarded untouched with 0 tokens saved.
	if TokenSaverBypassEnabled(ctx) {
		return body, 0, 0, 0
	}
	if h.TokenSaver == nil {
		return body, 0, 0, 0
	}
	// Prompt-injection guard: tag (never block) flagged user content. Early
	// detection here means operators can see abuse before it reaches upstream.
	// Toggle via settings.injectionGuardEnabled (off bypasses the scan).
	if h.TokenSaver.InjectionGuardEnabled() {
		if inj := tokensaver.DetectInjection(body); inj.Flagged {
			log.Warn("guard", "prompt injection flagged", "reasons", inj.Reasons, "messageId", inj.MessageID)
		}
	}
	out := body
	var origTokens, savedTokens, savedPct int
	if h.TokenSaver.ReaAllowEnabled() {
		format := detectReaFormat(out, claudeNative)
		if next, did := tokensaver.ApplyReaAllow(out, format); did {
			out = next
		}
	}
	if h.TokenSaver.RTKEnabled() {
		rtkCfg := h.TokenSaver.RTKConfig()
		if next, did := tokensaver.CompressMessagesWithConfig(out, rtkCfg); did {
			origTokens = len(out) / 4
			compressedTokens := len(next) / 4
			savedTokens = origTokens - compressedTokens
			savedPct = 0
			if origTokens > 0 {
				savedPct = (savedTokens * 100) / origTokens
			}
			log.Info(
				"token_saver", "RTK compressed tool output",
				"orig_est", origTokens,
				"compressed_est", compressedTokens,
				"saved_est", savedTokens,
				"saved_pct", fmt.Sprintf("%d%%", savedPct),
			)
			out = next
		}
	}
	if h.TokenSaver.DedupEnabled() {
		if next, did := tokensaver.DedupToolOutputs(out); did {
			nextOrig := len(out) / 4
			nextCompressed := len(next) / 4
			nextSaved := nextOrig - nextCompressed
			if nextSaved > 0 {
				// Dedup runs after RTK, so its saving stacks on the one
				// already measured — cumulative, matching what the provider
				// is about to be billed for (the headroom block below does
				// the same).
				if nextOrig > origTokens {
					origTokens = nextOrig
				}
				savedTokens += nextSaved
				if origTokens > 0 {
					savedPct = (savedTokens * 100) / origTokens
				}
				log.Info(
					"token_saver", "dedup folded repeated tool output",
					"orig_est", nextOrig,
					"compressed_est", nextCompressed,
					"saved_est", nextSaved,
					"total_saved_est", savedTokens,
					"saved_pct", fmt.Sprintf("%d%%", savedPct),
				)
			}
			out = next
		}
	}
	if h.TokenSaver.CavemanInputMode() {
		if next, did := tokensaver.CompressInputMessages(out, h.TokenSaver.CavemanPreserveKeywords()); did {
			out = next
		}
	}
	// Context compaction ages the conversation: once the request outgrows the
	// serving model's budget, tool outputs behind the protected head and tail
	// fold into head/tail stubs. It runs after RTK and dedup, so what it
	// stubs is the already-folded output, and before the persona prompts,
	// which only append. An unknown window resolves to no budget and the pass
	// is a no-op, so a model the catalogue does not size is never compacted.
	if h.TokenSaver.CompactEnabled() {
		window, _ := modelContextLimits(provider, model)
		if next, res := tokensaver.CompactContextByBudget(out, tokensaver.CompactContextOptions{ModelContextWindow: window}); res.Compacted {
			nextOrig := res.EstimatedBefore
			nextSaved := nextOrig - res.EstimatedAfter
			if nextSaved > 0 {
				// Same cumulative accounting as RTK, dedup and headroom:
				// the totals describe the body the provider is about to be
				// billed for, not one stage's slice of it.
				if nextOrig > origTokens {
					origTokens = nextOrig
				}
				savedTokens += nextSaved
				if origTokens > 0 {
					savedPct = (savedTokens * 100) / origTokens
				}
				log.Info(
					"token_saver", "compact aged old tool output",
					"context_window", window,
					"est_before", nextOrig,
					"est_after", res.EstimatedAfter,
					"outputs_stubbed", res.CompactedOutputs,
					"saved_est", nextSaved,
					"total_saved_est", savedTokens,
					"saved_pct", fmt.Sprintf("%d%%", savedPct),
				)
			}
			out = next
		}
	}
	// Safe deterministic cleanup folds whitespace and drops duplicate system
	// prompts: the two lossless techniques of OmniRoute's lite mode. It runs
	// after the content savers (so it polishes what they left) and before the
	// persona prompts (which only append, and must not be folded into a
	// message they did not write). Fenced code passes byte-identical, so a
	// provider prompt cache still hits on the folded bytes.
	if h.TokenSaver.SafeCleanupEnabled() {
		if next, did := tokensaver.ApplySafeCleanup(out); did {
			nextOrig := len(out) / 4
			nextCompressed := len(next) / 4
			nextSaved := nextOrig - nextCompressed
			if nextSaved > 0 {
				// Same cumulative accounting as the savers above: the totals
				// describe the body the provider is about to be billed for.
				if nextOrig > origTokens {
					origTokens = nextOrig
				}
				savedTokens += nextSaved
				if origTokens > 0 {
					savedPct = (savedTokens * 100) / origTokens
				}
				log.Info(
					"token_saver", "safe cleanup folded whitespace and duplicate system prompts",
					"orig_est", nextOrig,
					"compressed_est", nextCompressed,
					"saved_est", nextSaved,
					"total_saved_est", savedTokens,
					"saved_pct", fmt.Sprintf("%d%%", savedPct),
				)
			}
			out = next
		}
	}
	inject := tokensaver.InjectSystemPrompt
	if claudeNative {
		inject = tokensaver.InjectSystemPromptClaude
	}
	// Persona prompts only ever add to the body, so the size before them is the
	// baseline each injection is measured against. The baseline moves after
	// every successful injection: a persona added on top of an earlier one adds
	// only its own prompt, and measuring it against the pre-persona length would
	// count the earlier persona's bytes a second time.
	beforeLen := len(out)
	if h.TokenSaver.CavemanEnabled() {
		bypass := false
		if h.TokenSaver.CavemanAutoClarity() && tokensaver.ShouldBypassCaveman(out) {
			bypass = true
		}
		if !bypass {
			prompt := tokensaver.GetCavemanPromptWithLang(h.TokenSaver.CavemanLevel(), h.TokenSaver.CavemanLanguage())
			if next, did := inject(out, prompt); did {
				out = next
				recordPersonaInjection(&origTokens, &savedTokens, beforeLen, len(next))
				beforeLen = len(out)
			}
		}
	}
	if h.TokenSaver.PonytailEnabled() {
		prompt := tokensaver.GetPonytailPrompt(h.TokenSaver.PonytailLevel())
		if next, did := inject(out, prompt); did {
			out = next
			recordPersonaInjection(&origTokens, &savedTokens, beforeLen, len(next))
			beforeLen = len(out)
		}
	}
	if h.TokenSaver.ADHDEnabled() {
		prompt := tokensaver.GetADHDPrompt(h.TokenSaver.ADHDLevel())
		if next, did := inject(out, prompt); did {
			out = next
			recordPersonaInjection(&origTokens, &savedTokens, beforeLen, len(next))
			// No baseline update: this is the last persona, so nothing reads
			// beforeLen again. A persona added after this one must move the
			// baseline here too, or it will count the prompts above it twice.
		}
	}
	// Headroom runs after the in-process savers and before the global prompt, so
	// it never sees the prompt this process is about to add.
	//
	// The client is built per call rather than cached on the handler: the engine
	// and the proxy URL are operator settings that can change while requests are
	// in flight, and a shared client would need a lock around every field read
	// to stay correct. Compress itself fails open on every refusal, so the only
	// cost of not caching is one struct allocation.
	//
	// The token counts are measured here rather than taken from the engine: the
	// same estimator RTK uses above, so a saving from either stage is comparable
	// on one scale and the usage page shows one number instead of two. Without
	// this, headroom-only compression left SavedTokens at 0, and the usage page
	// reported no compression at all on a request that was demonstrably
	// compressed — the analytics row is only written when SavedTokens > 0.
	if h.TokenSaver.HeadroomEnabled() {
		url, timeoutMs := h.TokenSaver.HeadroomEndpoint()
		engine := h.TokenSaver.HeadroomEngineName()
		// The built-in engine needs no URL, so a compression that is switched on
		// must not silently do nothing because the URL field happens to be empty.
		if url != "" || headroom.NormalizeEngine(engine) == headroom.EngineBuiltin {
			client := headroom.NewClientWithEngine(url, "", nil, engine)
			if next, did, err := client.Compress(ctx, out, "", timeoutMs); err == nil && did {
				nextOrig := len(out) / 4
				nextCompressed := len(next) / 4
				nextSaved := nextOrig - nextCompressed
				if nextSaved > 0 {
					// Headroom runs after RTK, so its saving is on top of the one
					// already measured: the totals are cumulative, matching what
					// the provider is about to be billed for.
					if nextOrig > origTokens {
						origTokens = nextOrig
					}
					savedTokens += nextSaved
					if origTokens > 0 {
						savedPct = (savedTokens * 100) / origTokens
					}
					log.Info(
						"token_saver", "headroom compressed request",
						"engine", headroom.NormalizeEngine(engine),
						"orig_est", nextOrig,
						"compressed_est", nextCompressed,
						"saved_est", nextSaved,
						"total_saved_est", savedTokens,
						"saved_pct", fmt.Sprintf("%d%%", savedPct),
					)
				}
				out = next
			}
		}
	}
	// Global system prompt, last in the chain so the prefix stays the first
	// thing the model reads and the suffix its last word — after every style
	// prompt has been appended in between. Skipped when a combo's own custom
	// prompt was already injected (the combo prompt replaces the global one).
	if h.TokenSaver.SystemPromptEnabled() && !ComboCustomPromptInjected(ctx) {
		if prefix := h.TokenSaver.SystemPromptPrefix(); prefix != "" {
			if next, did := tokensaver.InjectPrefixSystemPrompt(out, prefix, claudeNative); did {
				out = next
			}
		}
		if suffix := h.TokenSaver.SystemPromptSuffix(); suffix != "" {
			if next, did := tokensaver.InjectSuffixSystemPrompt(out, suffix, claudeNative); did {
				out = next
			}
		}
	}
	return out, origTokens, savedTokens, savedPct
}

// tokenSaverBypassKey carries the X-9Router-Token-Saver opt-out on the context.
type tokenSaverBypassKey struct{}

// WithTokenSaverBypass marks ctx as a token-saver bypass: no compression or
// prompt injection may run on this request.
func WithTokenSaverBypass(ctx context.Context) context.Context {
	return context.WithValue(ctx, tokenSaverBypassKey{}, true)
}

// TokenSaverBypassEnabled reports whether the request opted out of token saving.
func TokenSaverBypassEnabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(tokenSaverBypassKey{}).(bool)
	return ok && v
}

// comboCustomPromptKey carries the fact that a combo's own custom system prompt
// was already injected into the body, so the global system prompt prefix/suffix
// must not be added on top of it.
type comboCustomPromptKey struct{}

// WithComboCustomPrompt marks ctx as having received the combo's custom system
// prompt, so applyTokenSavers skips the global system prompt injection.
func WithComboCustomPrompt(ctx context.Context) context.Context {
	return context.WithValue(ctx, comboCustomPromptKey{}, true)
}

// ComboCustomPromptInjected reports whether a combo custom prompt was already
// injected into the request body.
func ComboCustomPromptInjected(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, ok := ctx.Value(comboCustomPromptKey{}).(bool)
	return ok && v
}

// isTokenSaverBypassValue reports whether an X-9Router-Token-Saver header value
// opts the request out of every token saver (false, 0, off, bypass,
// case-insensitive).
func isTokenSaverBypassValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "false", "0", "off", "bypass":
		return true
	default:
		return false
	}
}

func resolveProtocol(endpoint string) string {
	if endpoint == "/v1/messages" {
		return "Claude-Messages"
	}
	if strings.Contains(endpoint, "gemini") {
		return "Gemini"
	}
	return "OpenAI-Chat"
}

func resolveCacheSource(u *translator.OpenAIUsage) string {
	if u != nil && (u.CachedTokens > 0 || (u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0)) {
		return "Upstream (Provider)"
	}
	return "None"
}

// extractErrorText attempts to extract a human-readable error message from an upstream error JSON body.
// Returns "" when the body isn't parseable or has no message field.
func extractErrorText(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
			Status  string `json:"status"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
		Message string `json:"message"`
		Code    any    `json:"code"`
	}
	if err := json.Unmarshal(body, &parsed); err == nil {
		var parts []string
		if parsed.Error.Message != "" {
			parts = append(parts, parsed.Error.Message)
		} else if parsed.Message != "" {
			parts = append(parts, parsed.Message)
		}
		if parsed.Error.Status != "" {
			parts = append(parts, parsed.Error.Status)
		}
		for _, d := range parsed.Error.Details {
			if d.Reason != "" {
				parts = append(parts, d.Reason)
			}
		}
		// The structured code is part of what the classifier reads: a 400 is
		// only a spent balance when the upstream's own code says so, and that
		// code rides in error.code, not in the prose (providers.ClassifyError).
		if code := creditErrorCodeString(parsed.Error.Code, parsed.Code); code != "" {
			parts = append(parts, code)
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	trimmed := bytes.TrimSpace(body)
	if bytes.HasPrefix(trimmed, []byte("<!DOCTYPE html")) || bytes.HasPrefix(trimmed, []byte("<html")) {
		lower := strings.ToLower(string(trimmed))
		if strings.Contains(lower, "cloudflare") || strings.Contains(lower, "attention required") {
			return "Cloudflare WAF challenge (Attention Required!): check User-Agent or network proxy"
		}
		if titleStart := strings.Index(lower, "<title>"); titleStart != -1 {
			titleEnd := strings.Index(lower[titleStart:], "</title>")
			if titleEnd != -1 {
				return "upstream returned HTML: " + strings.TrimSpace(string(trimmed[titleStart+7:titleStart+titleEnd]))
			}
		}
		return "upstream returned HTML error page"
	}
	return ""
}

// creditErrorCodeString renders a structured error code for the classifier. A
// numeric code says nothing about billing and a non-string is not a code, so
// both yield "". error.code wins over the top-level code, the same precedence
// providers.BodyErrorCode uses.
func creditErrorCodeString(codes ...any) string {
	for _, v := range codes {
		if s, ok := v.(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return ""
}

var (
	resetsInRegex           = regexp.MustCompile(`(?i)resets?\s+in\s+([0-9hms\.]+)`)
	codebuddyResetDateRegex = regexp.MustCompile(`(?i)(\d{4}-\d{2}-\d{2})\s+(\d{2}:\d{2}:\d{2})(?:\s*UTC\+?([0-9:]+))?`)
)

const (
	minResetCooldown = 5 * time.Second
	maxResetCooldown = 2 * time.Hour
)

// extractResetDuration attempts to extract a structured reset duration from an error payload.
// It parses:
// 1. Google RPC ErrorInfo metadata: quotaResetDelay ("1h12m28.109534319s")
// 2. Text message patterns: "Resets in 1h12m28s."
// 3. Clamps duration between 5 seconds and 2 hours to prevent deadlock / indefinite lockout.
func extractResetDuration(body []byte) (time.Duration, bool) {
	if len(body) == 0 {
		return 0, false
	}

	// 1. Google RPC error details
	var rpcErr struct {
		Error struct {
			Message string `json:"message"`
			Details []struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &rpcErr); err == nil {
		for _, d := range rpcErr.Error.Details {
			if delayStr, ok := d.Metadata["quotaResetDelay"]; ok && delayStr != "" {
				delayStr = strings.TrimRight(delayStr, ".")
				if dur, err := time.ParseDuration(delayStr); err == nil && dur > 0 {
					return clampResetDuration(dur), true
				}
			}
		}
		if rpcErr.Error.Message != "" {
			if matches := resetsInRegex.FindStringSubmatch(rpcErr.Error.Message); len(matches) > 1 {
				raw := strings.TrimRight(matches[1], ".")
				if dur, err := time.ParseDuration(raw); err == nil && dur > 0 {
					return clampResetDuration(dur), true
				}
			}
		}
	}

	// 2. Fallback regex on raw body string
	if matches := resetsInRegex.FindSubmatch(body); len(matches) > 1 {
		raw := strings.TrimRight(string(matches[1]), ".")
		if dur, err := time.ParseDuration(raw); err == nil && dur > 0 {
			return clampResetDuration(dur), true
		}
	}

	// 3. CodeBuddy date-time pattern (e.g. 2026-09-28 14:30:00 or with UTC offset)
	if matches := codebuddyResetDateRegex.FindSubmatch(body); len(matches) > 2 {
		dateStr := string(matches[1])
		timeStr := string(matches[2])
		tzOffset := "+08:00"
		if len(matches) > 3 && len(matches[3]) > 0 {
			tz := string(matches[3])
			if !strings.Contains(tz, ":") {
				if num, err := strconv.Atoi(tz); err == nil {
					tzOffset = fmt.Sprintf("+%02d:00", num)
				}
			} else if !strings.HasPrefix(tz, "+") && !strings.HasPrefix(tz, "-") {
				tzOffset = "+" + tz
			} else {
				tzOffset = tz
			}
		}
		if tm, err := time.Parse(time.RFC3339, fmt.Sprintf("%sT%s%s", dateStr, timeStr, tzOffset)); err == nil {
			dur := time.Until(tm)
			if dur > 0 {
				return clampResetDuration(dur), true
			}
		}
	}

	return 0, false
}

func clampResetDuration(dur time.Duration) time.Duration {
	if dur < minResetCooldown {
		return minResetCooldown
	}
	if dur > maxResetCooldown {
		return maxResetCooldown
	}
	return dur
}

// maxRetryHintDelay bounds a relative retry hint. A per-request throttle is
// seconds, and a quota window that names a length rather than an instant is not
// something a client can schedule against past a day — an adversarial or
// malformed upstream must not be able to park an account for a week (OmniRoute
// MAX_SHORT_RETRY_HINT_MS).
const maxRetryHintDelay = 24 * time.Hour

// maxRetryAfterInstant is how far ahead an absolute reset instant may sit.
// A quota window is hours at most; an instant years out is a malformed or
// hostile value, and reading one produced a header and a body naming two
// different dates (the wait overflowed int64 on its way to the header).
const maxRetryAfterInstant = 365 * 24 * time.Hour

// extractRetryAfter extracts a retryAfter ISO timestamp from an upstream error JSON body.
// The quota-reset forms (quotaResetDelay, "Resets in X", the CodeBuddy date) win, as
// they always have. Failing those, the common field names are read in whatever shape
// the upstream sent them: an RFC3339 string, a Unix epoch in seconds or milliseconds,
// a numeric string, or a relative delay in seconds or milliseconds. The field names
// and their precedence follow OmniRoute main 332e93b95
// `open-sse/services/retryAfterJson.ts` (secondary reference, not decolua parity).
//
// Returns "" when nothing usable is found: a timestamp already in the past, a
// non-finite number, or a relative delay past maxRetryHintDelay.
func extractRetryAfter(body []byte) string {
	if dur, ok := extractResetDuration(body); ok {
		return time.Now().UTC().Add(dur).Format(time.RFC3339)
	}
	var parsed struct {
		ResetsAt     jsontext.Value `json:"resetsAt"`
		ResetsAlt    jsontext.Value `json:"resets_at"`
		RetryAfter   jsontext.Value `json:"retryAfter"`
		RetryAlt     jsontext.Value `json:"retry_after"`
		RetryAfterMs jsontext.Value `json:"retryAfterMs"`
		RetryAltMs   jsontext.Value `json:"retry_after_ms"`
		Error        struct {
			ResetsAt     jsontext.Value `json:"resetsAt"`
			ResetsAlt    jsontext.Value `json:"resets_at"`
			RetryAfter   jsontext.Value `json:"retryAfter"`
			RetryAlt     jsontext.Value `json:"retry_after"`
			RetryAfterMs jsontext.Value `json:"retryAfterMs"`
			RetryAltMs   jsontext.Value `json:"retry_after_ms"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ""
	}
	// An absolute instant beats a relative delay: it names the moment the window
	// ends, while a delay is only a length measured from a clock the upstream does
	// not share.
	for _, raw := range []jsontext.Value{
		parsed.ResetsAt, parsed.ResetsAlt, parsed.Error.ResetsAt, parsed.Error.ResetsAlt,
	} {
		if ts, ok := retryAfterResetInstant(raw); ok {
			return ts
		}
	}
	// The string carriers are returned exactly as the upstream wrote them: the
	// grammar behind them (RFC3339, a Go duration, bare seconds) belongs to
	// retryAfterWait's parseRetryAfterValue, and re-encoding a duration as an
	// instant here is what truncated a sub-second wait away (#491).
	for _, raw := range []jsontext.Value{
		parsed.RetryAfter, parsed.RetryAlt, parsed.Error.RetryAfter, parsed.Error.RetryAlt,
	} {
		if s, ok := unquoteJSON(raw); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	for _, raw := range []jsontext.Value{
		parsed.RetryAfterMs, parsed.RetryAltMs, parsed.Error.RetryAfterMs, parsed.Error.RetryAltMs,
	} {
		if ts, ok := retryAfterDelayInstant(raw, time.Millisecond); ok {
			return ts
		}
	}
	// `retry_after` / `retryAfter` in whole seconds is a distinct carrier from
	// `retry_after_ms` / `retryAfterMs` (routerai and similar gateways); the
	// string form was already read above as an instant.
	for _, raw := range []jsontext.Value{
		parsed.RetryAlt, parsed.Error.RetryAlt, parsed.RetryAfter, parsed.Error.RetryAfter,
	} {
		if ts, ok := retryAfterDelayInstant(raw, time.Second); ok {
			return ts
		}
	}
	return ""
}

// retryAfterResetInstant reads an absolute reset instant: an RFC3339 string, a
// Unix epoch in seconds or milliseconds, or a numeric string of either.
func retryAfterResetInstant(raw jsontext.Value) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw.Kind() == '"' {
		s, ok := unquoteJSON(raw)
		if !ok {
			return "", false
		}
		s = strings.TrimSpace(s)
		if ts, err := time.Parse(time.RFC3339, s); err == nil {
			return retryAfterInstantString(ts)
		}
		raw = jsontext.Value(strconv.Quote(s))
	}
	return retryAfterEpochInstant(raw)
}

// retryAfterEpochInstant reads a Unix epoch in seconds or milliseconds, written
// as a number or as an all-digit string. A value at or before now carries no wait,
// and neither does a number too large to be a date.
func retryAfterEpochInstant(raw jsontext.Value) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw.Kind() == '"' {
		s, ok := unquoteJSON(raw)
		if !ok {
			return "", false
		}
		s = strings.TrimSpace(s)
		if s == "" || strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return "", false
		}
		raw = jsontext.Value(s)
	}
	secs, frac, ok := retryAfterNumber(raw)
	if !ok {
		return "", false
	}
	// Past the second scale the value is milliseconds. Anything larger is
	// refused by the horizon in retryAfterInstantString, which is what keeps a
	// far-future date from overflowing the wait.
	if secs >= 1e12 {
		secs /= 1000
	}
	instant := time.Unix(secs, 0).UTC()
	if frac != "" {
		if ns, err := strconv.ParseInt(frac, 10, 64); err == nil {
			instant = instant.Add(time.Duration(ns))
		}
	}
	return retryAfterInstantString(instant)
}

// unquoteJSON reads a JSON string value.
func unquoteJSON(raw jsontext.Value) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// retryAfterDelayInstant reads a relative hint — a number, or a numeric string,
// in milliseconds or seconds — and returns the instant it ends at, capped at
// maxRetryHintDelay.
func retryAfterDelayInstant(raw jsontext.Value, unit time.Duration) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw.Kind() == '"' {
		s, ok := unquoteJSON(raw)
		if !ok {
			return "", false
		}
		raw = jsontext.Value(strings.TrimSpace(s))
	}
	secs, frac, ok := retryAfterNumber(raw)
	if !ok {
		return "", false
	}
	d := time.Duration(secs) * unit
	if frac != "" {
		if scaled, err := strconv.ParseInt(frac, 10, 64); err == nil {
			// The fractional digits are a fraction of the unit, so they scale by
			// the unit's own precision, not by nanoseconds.
			d += time.Duration(scaled) * unit / time.Duration(pow10Int(len(frac)))
		}
	}
	if d <= 0 || d > maxRetryHintDelay {
		return "", false
	}
	return time.Now().UTC().Add(d).Format(time.RFC3339), true
}

// retryAfterNumber reads a JSON number as whole units plus its fractional digits.
// It rejects what is not a finite positive number, so 1e999, -1 and a bare word
// all read as "no hint".
func retryAfterNumber(raw jsontext.Value) (int64, string, bool) {
	if len(raw) == 0 || raw.Kind() == '"' {
		return 0, "", false
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || f <= 0 {
		return 0, "", false
	}
	whole, frac, _ := strings.Cut(string(raw), ".")
	secs, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || secs <= 0 {
		return 0, "", false
	}
	return secs, frac, true
}

func pow10Int(n int) int64 {
	p := int64(1)
	for range n {
		p *= 10
	}
	return p
}

// retryAfterInstantString accepts an instant only while it is still ahead and
// inside maxRetryAfterInstant, and reports it in UTC. The horizon is what keeps
// the header, the body's reset_at and the upstream's own instant in agreement:
// an unbounded wait overflowed ceilSeconds, so the client read "retry in 1
// second" beside a reset dated centuries out.
func retryAfterInstantString(ts time.Time) (string, bool) {
	now := time.Now()
	if !ts.After(now) || ts.Sub(now) > maxRetryAfterInstant {
		return "", false
	}
	return ts.UTC().Format(time.RFC3339), true
}

// formatRetryAfter formats an ISO timestamp into a human-readable "reset after Xm Ys" string.
// Returns "" when the timestamp is empty, unparseable, or in the past.
func formatRetryAfter(isoTimestamp string) string {
	if isoTimestamp == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339, isoTimestamp)
	if err != nil {
		return ""
	}
	// time.Until is a Duration in nanoseconds. Dividing by 1000 yielded
	// milliseconds, so a 150s cooldown read as "reset after 41399h" and
	// contradicted the Retry-After header sent alongside it.
	remaining := time.Until(parsed)
	if remaining <= 0 {
		return "reset after 0s"
	}
	totalSec := int((remaining + time.Second - 1) / time.Second) // ceil
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	var parts []string
	if h > 0 {
		parts = append(parts, fmt.Sprintf("%dh", h))
	}
	if m > 0 {
		parts = append(parts, fmt.Sprintf("%dm", m))
	}
	if s > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", s))
	}
	return "reset after " + strings.Join(parts, " ")
}

// claudeSessionIDFromBody reads the session id the cloak wrote into
// metadata.user_id, so it can be echoed in x-claude-code-session-id.
func claudeSessionIDFromBody(body []byte) string {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}
	meta, _ := req["metadata"].(map[string]any)
	if meta == nil {
		return ""
	}
	userID, _ := meta["user_id"].(string)
	return extractClaudeSessionIdFromUserId(userID)
}

func isAccountAuthFailure(lower string) bool {
	return strings.Contains(lower, "no credentials") ||
		strings.Contains(lower, "invalid_grant") ||
		strings.Contains(lower, "invalid token") ||
		strings.Contains(lower, "token type is not supported") ||
		strings.Contains(lower, "authentication expired") ||
		strings.Contains(lower, "token expired") ||
		strings.Contains(lower, "account suspended") ||
		strings.Contains(lower, "account disabled") ||
		strings.Contains(lower, "incorrect api key") ||
		strings.Contains(lower, "invalid api key") ||
		strings.Contains(lower, "organization is not supported") ||
		strings.Contains(lower, "insufficient funds for organization")
}

// isModelQuotaText reports a refusal that names one model's quota rather than
// the account's standing. These lock the model, not the connection: a Qoder
// account whose paid models are out of credits still serves its free ones, and
// parking the whole connection answered `dfmodel` with "all in cooldown" after
// a single `dmodel` refusal.
func isModelQuotaText(errorText string) bool {
	upper := strings.ToUpper(errorText)
	return strings.Contains(upper, "QUOTA_EXHAUSTED") ||
		strings.Contains(errorText, "Individual quota reached") ||
		strings.Contains(upper, "MODEL_CAPACITY_EXHAUSTED") ||
		// Qoder's billing envelope: code 110/112 or a pricingUrl field
		// (qoderIsBillingBlock). The refusal is per model — the account's
		// free models keep working while a paid one is out of credits.
		strings.Contains(upper, "PRICINGURL") ||
		strings.Contains(upper, "PRICING_URL") ||
		// Qoder's queue window (qoderQueuedTimeout): the model is briefly out
		// of capacity, which throttles that model alone. Locking the account
		// here parked every other model on it behind one busy queue.
		strings.Contains(upper, "STILL QUEUED")
}

func mentionsGate(lower string) bool {
	return strings.Contains(lower, "is not supported") ||
		strings.Contains(lower, "not supported") ||
		strings.Contains(lower, "model access is disabled") ||
		strings.Contains(lower, "endpoint is unavailable")
}

// isModelScopedError reports whether an upstream retryable error is
// specific to the requested model (e.g. 429 model quota, 402 insufficient funds
// for paid models, or 401 "model is not supported") rather than an account-scoped
// credential failure. For model-scoped errors, only LockConnectionModel and
// RecordConnectionError are set so that unrelated healthy models on the same account
// remain available.
// isOpencodeFreeTierRefusal reports whether an upstream failure is the OpenCode
// free-tier gate refusing to serve this traffic, rather than a problem with the
// account, key or request.
//
// The gate answers in two shapes, and both mean the same thing — it is not
// serving this egress at that moment:
//
//   - 403 with a body whose type is FreeTierError, when the request does not
//     look like the official client.
//   - 429 with a body whose type is FreeUsageLimitError ("Free usage limit
//     reached. Subscribe to OpenCode Go to keep going"), when the free budget
//     accounted to this egress is spent.
//
// Neither says anything about the caller's credentials, and both are read as a
// verdict on the request by every client — so neither may be forwarded verbatim;
// see opencodeClosureError. The 429 in particular must not cool the account
// down: the account is healthy, the egress is not.
//
// The provider check keeps every other provider's 403/429 handling untouched,
// and the body check keeps a genuine OpenCode auth or billing error on the
// normal path.
func isOpencodeFreeTierRefusal(provider string, ue *upstreamError) bool {
	switch provider {
	case "opencode", "opencode-zen", "opencode-go":
	default:
		return false
	}
	if ue == nil {
		return false
	}
	// Match the error type, not the prose: the gate's message text has already
	// been reworded once.
	switch ue.StatusCode {
	case http.StatusForbidden:
		return bytes.Contains(ue.Body, []byte("FreeTierError"))
	case http.StatusTooManyRequests:
		return bytes.Contains(ue.Body, []byte("FreeUsageLimitError"))
	}
	return false
}

func isModelScopedError(statusCode int, errorText string, model string, bodies ...[]byte) bool {
	if model == "" {
		return false
	}
	lower := strings.ToLower(errorText)
	if isAccountAuthFailure(lower) {
		return false
	}
	// An OpenCode free-tier refusal is an egress verdict, not a model gate:
	// the failover loop answers it by rotating the proxy pool, so it must not
	// be recorded as a model-scoped lock. Matched on the body's error type —
	// the prose is not stable enough to key on, and every other 403 keeps the
	// existing cooldown-only handling (it never rotates a pool). The 429 shape
	// (FreeUsageLimitError) is caught by isOpencodeFreeTierRefusal before this
	// classifier runs; the 403 shape is kept here so a caller that reaches this
	// function directly still never treats the refusal as a model lock.
	if statusCode == http.StatusForbidden {
		for _, body := range bodies {
			if bytes.Contains(body, []byte("FreeTierError")) {
				return false
			}
		}
	}

	// 1. Quota exhaustion markers (Antigravity Claude, etc.) on 429/403/503
	if statusCode == http.StatusTooManyRequests || statusCode == http.StatusForbidden || statusCode == http.StatusServiceUnavailable {
		if isModelQuotaText(errorText) {
			return true
		}
	}

	// 2. Model-gate verdicts only ever arrive on 400/401/402/403.
	// A 5xx that merely says "not supported" is a node fault, not a model gate.
	switch statusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
	default:
		return false
	}

	// 402 Insufficient account funds on providers serving tiered models (e.g. Zen paid models)
	if statusCode == http.StatusPaymentRequired {
		if (strings.Contains(lower, "insufficient account funds") || strings.Contains(lower, "insufficient funds")) &&
			!strings.Contains(lower, "credits are exhausted") && !strings.Contains(lower, "spending limit") {
			return true
		}
	}

	// 401/400/403: Body must name the requested model AND mention that the model is unsupported/disabled
	cleanModel := strings.ToLower(model)
	if idx := strings.LastIndex(cleanModel, "/"); idx != -1 {
		cleanModel = cleanModel[idx+1:]
	}
	if (strings.Contains(lower, cleanModel) || strings.Contains(lower, strings.ToLower(model))) && mentionsGate(lower) {
		return true
	}

	return false
}

func sanitizeOutboundToolSchemas(body []byte, provider string) []byte {
	var bodyMap map[string]any
	if err := json.Unmarshal(body, &bodyMap); err != nil {
		return body
	}
	tools, ok := bodyMap["tools"].([]any)
	if !ok || len(tools) == 0 {
		return body
	}
	normalized, removed := translator.NormalizeToolSchemasForProvider(provider, tools)
	if removed == 0 {
		return body
	}
	bodyMap["tools"] = normalized
	log.Debug("tool_schema", "stripped invalid patterns", "provider", provider, "removed", removed)
	if newBody, err := json.Marshal(bodyMap); err == nil {
		return newBody
	}
	return body
}

// credentialRejected reports a refusal of the credential itself — the only
// class a forced OAuth refresh can answer.
//
// A 401 always is one. A 403 is not: an unentitled, geo-blocked or quota-refused
// account is refused the same way, and spending the single-use refresh token on
// that would park an otherwise healthy account. So a 403 counts only when its
// body names the token. Kiro answers a dead OAuth access token with
//
//	403 {"message":"The bearer token included in the request is invalid."}
//
// instead of 401, which is why the reactive refresh never fired for it and the
// account stayed unusable — 403 on every turn — until someone logged in again
// by hand.
func credentialRejected(ue *upstreamError) bool {
	if ue == nil {
		return false
	}
	switch ue.StatusCode {
	case http.StatusUnauthorized:
		return true
	case http.StatusForbidden:
		body := strings.ToLower(string(ue.Body))
		for _, marker := range []string{
			"bearer token", "access token", "token is invalid", "invalid token",
			"token has expired", "token expired", "expired token",
		} {
			if strings.Contains(body, marker) {
				return true
			}
		}
	}
	return false
}

// bodySpeaksOpenAIChat reports whether this request body is in Chat
// Completions shape rather than the Claude Messages shape a /v1/messages
// client sends. A combo converts a client's body once, for its first member,
// so by the time a Claude member is tried the wire can be OpenAI's even though
// the provider is Anthropic — and the Messages API then answers 400 "Input tag
// 'function' found using 'type'".
func bodySpeaksOpenAIChat(body []byte) bool {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return false
	}
	if tools, ok := req["tools"].([]any); ok {
		for _, tRaw := range tools {
			tool, ok := tRaw.(map[string]any)
			if !ok {
				continue
			}
			if _, has := tool["function"]; has {
				return true
			}
			if typ, _ := tool["type"].(string); typ == "function" {
				return true
			}
		}
	}
	if msgs, ok := req["messages"].([]any); ok {
		for _, mRaw := range msgs {
			msg, ok := mRaw.(map[string]any)
			if !ok {
				continue
			}
			if _, has := msg["tool_calls"]; has {
				return true
			}
			if role, _ := msg["role"].(string); role == "tool" {
				return true
			}
		}
	}
	return false
}

// claudeBodyForNonClaudeUpstream converts a Messages-shaped body to Chat
// Completions for an upstream that does not answer Messages itself.
//
// It exists because a combo fixes the body's wire format at its FIRST member:
// a combo whose first seat is Anthropic leaves a /v1/messages client's body in
// Messages shape for every seat behind it. The conversions at the upstreamClaude
// branch below only repair the other direction (OpenAI body → Claude upstream),
// so a Claude body used to reach a Responses upstream — the call sites in
// buildResponsesBody keep only content blocks carrying a "text" key, which drops
// every tool_use and tool_result. The model then never saw its tool output and
// re-issued the same command indefinitely. Reported against combos whose
// Anthropic seat is rate-limited, so the turn lands on cx/gpt-6.x every time.
//
// upstreamSpeaksClaude is the candidate's own lane decision (claudeNative in
// tryForwardWithConnection): a provider that serves the Messages endpoint —
// minimax-code, opencode-zen's Claude lane — must keep receiving Messages, so
// only the providers that do not are converted here.
func claudeBodyForNonClaudeUpstream(body []byte, upstreamSpeaksClaude bool, provider, model string) []byte {
	// A body that already speaks Chat is never converted, whatever blocks its
	// user content happens to carry: converting it again would rebuild the
	// conversation from fields Chat does not use and drop the system turn it
	// keeps inside messages. The two probes are exclusive by construction.
	if upstreamSpeaksClaude || bodySpeaksOpenAIChat(body) || !bodySpeaksClaudeMessages(body) {
		return body
	}
	var src map[string]any
	if err := json.Unmarshal(body, &src); err != nil {
		return body
	}
	converted, err := translator.TranslateClaudeToOpenAI(body, provider, model)
	if err != nil || len(converted) == 0 {
		return body
	}
	// The converter writes its own "stream": false. Carrying the client's flag
	// over keeps a streamed combo turn streamed instead of handing the client a
	// buffered answer it reads as a dead connection.
	stream, hadStream := src["stream"]
	if !hadStream {
		return converted
	}
	var dst map[string]any
	if err := json.Unmarshal(converted, &dst); err != nil {
		return converted
	}
	dst["stream"] = stream
	out, err := json.Marshal(dst)
	if err != nil {
		return converted
	}
	return out
}

// isMinimaxCodeProvider reports whether provider is one of the two MiniMax Code
// lanes. Both speak Messages on MiniMax's mavis gateway and pin their own header
// set, so a caller-injected Anthropic-Beta must not reach them (AGENTS.md §3.A:
// the two sites are never aliased onto each other, and neither is aliased here).
func isMinimaxCodeProvider(provider string) bool {
	return provider == "minimax-code" || provider == "minimax-code-global"
}

// bodySpeaksClaudeMessages reports whether body is an Anthropic Messages
// request rather than Chat Completions.
//
// It keys on what only Messages carries: a top-level `system` (Chat puts the
// system turn inside messages), tools declared with `input_schema` (Chat uses
// `function.parameters`), and the block types Chat has no spelling for. A plain
// text-only Messages body with neither system nor tools is left alone on
// purpose — it is wire-compatible either way, and guessing wrong would hand
// TranslateClaudeToOpenAI a body it must not touch.
func bodySpeaksClaudeMessages(body []byte) bool {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return false
	}
	if _, ok := req["system"]; ok {
		return true
	}
	if tools, ok := req["tools"].([]any); ok {
		for _, tRaw := range tools {
			tool, ok := tRaw.(map[string]any)
			if !ok {
				continue
			}
			if _, has := tool["input_schema"]; has {
				return true
			}
		}
	}
	if msgs, ok := req["messages"].([]any); ok {
		for _, mRaw := range msgs {
			msg, ok := mRaw.(map[string]any)
			if !ok {
				continue
			}
			role, _ := msg["role"].(string)
			blocks, ok := msg["content"].([]any)
			if !ok {
				continue
			}
			for _, bRaw := range blocks {
				block, ok := bRaw.(map[string]any)
				if !ok {
					continue
				}
				// Paired with the role the Messages API requires, so content a
				// Chat request happens to shape this way cannot steer the
				// conversion: a tool_use belongs to an assistant turn and a
				// tool_result to a user turn.
				switch block["type"] {
				case "tool_use", "thinking", "redacted_thinking", "server_tool_use":
					if role == "assistant" {
						return true
					}
				case "tool_result", "web_search_tool_result", "document":
					if role == "user" {
						return true
					}
				}
			}
		}
	}
	return false
}

func detectReaFormat(body []byte, claudeNative bool) string {
	if claudeNative {
		return "claude"
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return "openai"
	}
	if _, ok := m["conversationState"]; ok {
		return "kiro"
	}
	if _, ok := m["systemInstruction"]; ok {
		return "gemini"
	}
	if _, ok := m["system_instruction"]; ok {
		return "gemini"
	}
	if _, ok := m["instructions"]; ok {
		if _, ok := m["input"]; ok {
			return "openai-responses"
		}
	}
	if _, ok := m["input"]; ok {
		// responses if input is array of items
		if arr, ok := m["input"].([]any); ok && len(arr) > 0 {
			if it, ok := arr[0].(map[string]any); ok {
				if _, ok := it["type"]; ok {
					return "openai-responses"
				}
			}
		}
	}
	return "openai"
}
