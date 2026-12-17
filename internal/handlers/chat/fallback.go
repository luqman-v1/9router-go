package chat

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/observ"
	"9router/proxy/internal/providers"

	internalproxy "9router/proxy/internal/proxy"
)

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

// attachProviderRetryPolicy lifts the provider's configured retry policy
// (issue #2685) onto ctx, the same ride the seat budget takes from settings
// to the send call. A provider without a policy leaves ctx untouched.
func attachProviderRetryPolicy(ctx context.Context, ov db.ProviderOverrides) context.Context {
	if ov.RetryPolicy == nil {
		return ctx
	}
	return internalproxy.WithRetryPolicy(ctx, internalproxy.RetryPolicyOverride{
		Attempts: ov.RetryPolicy.Attempts,
		Delay:    time.Duration(ov.RetryPolicy.DelayMs) * time.Millisecond,
		Backoff:  ov.RetryPolicy.Backoff,
		Jitter:   ov.RetryPolicy.Jitter,
	})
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
	// A direct dispatch is its own routing decision: record the target beside
	// the request so the explain API can answer for non-combo traffic too.
	recordDirectRouteDecision(ctx, provider, model)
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
		// Conversation-bound providers (free-pi) pin regardless of rotation
		// strategy: a conversation opened on one account is refused by every
		// other, and session rotation cannot fix an account binding.
		affinityEligible = isAffinityEligibleStrategy(strat.RotateStrategy) || providers.BindsConversations(provider)
	} else {
		affinityEligible = providers.BindsConversations(provider)
	}
	// The rotation below stamps whichever row it reaches (selectByRecency) and
	// persists that stamp, so an account parked until its Codex quota resets
	// took the turn's rotation slot for a request it can never serve — and the
	// resolver then burned a second pass falling through its pin. Filter the
	// live set first; an all-parked list is kept as-is so the existing
	// "all excluded / all in cooldown" answer still applies.
	allConns = filterCodexQuotaExhausted(ctx, provider, allConns)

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
			if ov, ok := settings.ProviderOverrides[provider]; ok {
				if ov.SeatBudgetMs > 0 {
					seatBudgetMs = ov.SeatBudgetMs
				}
				ctx = attachProviderRetryPolicy(ctx, ov)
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
		// The ACP providers are credential-resolved by the executor (agy-acp
		// from a referenced antigravity connection or copied tokens,
		// opencode-acp from the CLI's own signed-in session), so a blank
		// apiKey on the connection is valid.
		acpOptional := isACPProvider(provider) && connData != nil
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
				if providers.BindsConversations(provider) {
					h.getSessionAffinity().BindPinned(provider, model, sessionID, connObj.ID)
				} else {
					h.getSessionAffinity().Bind(provider, model, sessionID, connObj.ID)
				}
			}
			return nil
		} else {
			lastErr = err
			observ.IncFallback(provider, model, observ.FallbackReasonUpstreamError)
			RecordAttemptFromContext(ctx, connObj.ID, connObjName(connObj), provider, model, 0, redactStructuredTOSError(provider, err), time.Since(attemptStart).Milliseconds())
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
		// A structured Antigravity ToS verdict applies to the account, not a model.
		// Do not persist the upstream body: it may contain an appeal token.
		if errors.As(lastErr, &ue) && h.quarantineAntigravityTOS(ctx, provider, connObj.ID, ue) {
			excludeIDs = append(excludeIDs, connObj.ID)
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
			// A conversation another account opened is refused by the
			// CONVERSATION, not by the credential: this account still serves
			// every other conversation, so the 403 must not park it.
			if isConversationOwnedRefusal(ue) {
				log.Warn("fallback", "conversation owned by another account, not locking the account",
					"conn", connObj.ID, "provider", provider, "model", model)
				excludeIDs = append(excludeIDs, connObj.ID)
				continue
			}
			// A per-model breaker refusal applies to every account of this
			// (provider, model) pair: stop rotating immediately instead of
			// hitting the same open breaker on every sibling connection.
			if isModelBreakerRefusal(ue) {
				log.Warn("fallback", "model breaker open, stopping account rotation",
					"conn", connObj.ID, "provider", provider, "model", model)
				break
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
			// A Claude failure is classified against the unified rate-limit
			// windows before the generic rules: a transport reset or a
			// model-level 429 belongs to this request, so the connection is
			// excluded for the rest of the pass and no lock or cooldown is
			// written (upstream classifyClaudeError, decolua/9router 85e9243f).
			if provider == "claude" {
				if claudeErr := classifyClaudeError(ue.StatusCode, errorText, ue.Header); claudeErr != nil {
					if claudeErr.RequestScoped {
						log.Warn("fallback", "request-scoped claude failure, not locking the account",
							"conn", connObj.ID, "provider", provider, "model", model,
							"status", ue.StatusCode, "scope", claudeErr.ErrorScope)
						excludeIDs = append(excludeIDs, connObj.ID)
						continue
					}
				}
			}
			// Get current backoff level from this connection
			currentBackoffLevel := h.Repo.GetConnectionBackoffLevel(ctx, connObj.ID)
			// Classify error to get dynamic cooldown; provider-scoped rules
			// key off the canonical provider the request routed to.
			classification := providers.ClassifyErrorForProvider(ue.StatusCode, errorText, currentBackoffLevel, provider, ue.Body)
			cooldownSec := retryableCooldownSec(ue.StatusCode, time.Duration(classification.CooldownMs)*time.Millisecond, ue, provider)
			// Anthropic's unified 5h/7d windows carry an exact reset: the
			// generic 30-minute cap would park a healthy account long past
			// the window it lost.
			if provider == "claude" && (ue.StatusCode == http.StatusTooManyRequests || ue.StatusCode == http.StatusBadGateway) {
				if claudeErr := classifyClaudeError(ue.StatusCode, errorText, ue.Header); claudeErr != nil && claudeErr.CooldownMs > 0 {
					cooldownSec = ceilSeconds(time.Duration(claudeErr.CooldownMs) * time.Millisecond)
				}
			}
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
					if until, _, lockErr := h.Repo.RecordConnectionAccountBanFailure(ctx, connObj.ID); lockErr != nil {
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

// quarantineAntigravityTOS handles the account-level verdict for both routing paths.
func (h *ChatHandler) quarantineAntigravityTOS(ctx context.Context, provider, connID string, ue *upstreamError) bool {
	if provider != "antigravity" || ue == nil || !providers.IsAntigravityStructuredTOS(ue.StatusCode, ue.Body) {
		return false
	}
	if !handlerutil.IsProbeContext(ctx) {
		if _, _, err := h.Repo.RecordConnectionAccountBanFailure(ctx, connID); err != nil {
			log.Warn("fallback", "account ban lock failed", "conn", connID, "error", err)
		}
		h.getSessionAffinity().EvictConnection(connID)
	}
	return true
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
	if err == nil || writerCommitted(w) || isClientCanceled(ctx, err) || isGuardrailBlock(err) || isHookRejection(err) {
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
