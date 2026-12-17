package chat

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	internalproxy "9router/proxy/internal/proxy"
	"9router/proxy/internal/tokensaver"
	"9router/proxy/internal/translator"
)

// handleMessagesComboFallback iterates through combo models for the Claude endpoint.
// Auto-capability-switch: floats vision/pdf-capable models to the front.
// adapterModels holds the capacity-adapter entries injected for this request;
// their history is trimmed to their context window before forwarding.
func (h *ChatHandler) handleMessagesComboFallback(ctx context.Context, w http.ResponseWriter, translatedReq map[string]any, comboModels []string, strategy string, isStream bool, comboName string, stickyLimit int, adapterModels ...string) {
	if FallbackAttemptRecorderFrom(ctx) == nil {
		ctx = WithFallbackAttemptRecorder(ctx, NewFallbackAttemptRecorder())
	}
	// Inject the combo's own custom system prompt before any model attempt, so
	// every member of the combo carries the same operator instructions. When
	// set, the global system prompt prefix/suffix is skipped for this request
	// (the combo prompt replaces it, it does not stack on top).
	// Messages-endpoint bodies may be Claude-native (top-level system field)
	// or OpenAI-format (messages array), so detect from the body shape.
	claudeNative := translatedReq["system"] != nil
	if h.Repo != nil && comboName != "" {
		if combo, err := h.Repo.GetComboByNameForRequest(ctx, comboName); err == nil && combo != nil && combo.CustomPrompt != "" {
			body, err := json.Marshal(translatedReq)
			if err == nil {
				if next, did := tokensaver.InjectPrefixSystemPrompt(body, combo.CustomPrompt, claudeNative); did {
					_ = json.Unmarshal(next, &translatedReq)
					ctx = WithComboCustomPrompt(ctx)
				}
			}
		}
	}
	cw := newCommittedResponseWriter(w)
	cw.stream = isStream
	cw.responsesClient = translator.IsResponsesClient(ctx)
	h.handleMessagesComboFallbackWithVisited(ctx, cw, translatedReq, comboModels, strategy, isStream, comboName, stickyLimit, nil, true, adapterModels...)
}

func (h *ChatHandler) handleMessagesComboFallbackWithVisited(ctx context.Context, cw *committedResponseWriter, translatedReq map[string]any, comboModels []string, strategy string, isStream bool, comboName string, stickyLimit int, visited map[string]bool, isRoot bool, adapterModels ...string) {
	var lastErr *upstreamError
	// firstRequestScoped is the first member failure that names the request
	// rather than the account. When every member refuses, that refusal is the
	// one the client can act on (#5057).
	var firstRequestScoped *upstreamError
	// noReplay ends the turn after a custom JSON business attempt, whose
	// operation must never be repeated against another connection or model.
	var noReplay bool
	// inbandError records that the current candidate committed a
	// provider-injected in-band error frame. The chain must stop: no failover
	// to subsequent models, no retry pass.
	var inbandError bool
	// triggers is this combo's effective fallback trigger set: the per-combo
	// override (Portkey's on_status_codes) when the combo row carries one,
	// else the global providers.RetryableStatusCodes map.
	triggers := h.comboFallbackTriggerSet(ctx, comboName)
	var retry passRetry
	// flakyRetries counts the anti-flaky guard's retries this pass: a
	// degenerate 200 re-dispatched to another account of the same model.
	// The cap fails the guard open, so the last flaky response is served.
	var flakyRetries int
	responseTimeout, timeoutGrace := h.comboTimeoutPolicy(ctx, comboName)
	modelTimedOut := false
	// Read once per request, like the chat loop: the member attempt cap is
	// resolved per provider inside the entry loop.
	settings := h.settingsForRequest(ctx)

	// Auto-capability-switch: convert body to JSON for detection
	bodyJSON, _ := json.Marshal(translatedReq)
	// Connections that failed with a retryable status this request; remaining
	// combo models must not re-select them (same account = same 429 quota).
	var excludeIDs []string
	var models []string
	comboModels, adapterModels = h.filterAvailableComboModels(ctx, comboModels, adapterModels)
	if len(comboModels) == 0 {
		lastErr = allComboModelsUnavailableError()
	} else {
		// smart, tokenmaxxing, expiry-first, and cascade compute dynamic rankings and override stored order.
		if strategy == "smart" {
			ctx, models = h.applySmartRouting(ctx, bodyJSON, comboModels, comboName)
		} else if strategy == "tokenmaxxing" {
			models = h.applyTokenmaxxingRouting(ctx, comboModels)
		} else if strategy == "expiry-first" {
			models = h.applyExpiryFirstRouting(ctx, comboModels)
		} else if strategy == "cascade" {
			models = OrderModelsByCascade(comboModels)
		} else if h.comboRespectsStoredOrder(ctx, comboName) {
			models = slices.Clone(comboModels)
		} else {
			var comboOwn []string
			if len(adapterModels) > 0 && len(comboModels) >= len(adapterModels) {
				comboOwn = comboModels[len(adapterModels):]
			}
			if narrowed, _, _changed := h.applyIntentRouting(ctx, comboName, comboModels, bodyJSON); _changed {
				comboModels = narrowed
			}
			models = h.applyComboStrategyForConversation(ctx, strategy, comboModels, comboName, stickyLimit, detectNewTurn(bodyJSON), conversationFingerprint(bodyJSON), comboOwn)
		}
		if required := DetectRequiredCapabilities(bodyJSON); len(required) > 0 && len(models) > 0 {
			reordered := h.reorderComboByCapabilities(models, required)
			models = reordered
		}
		// A model that recently timed out sits out its grace period.
		models = h.withoutBenchedModels(comboName, models, timeoutGrace)
		// A request-level provider.order outranks every ranking above: the
		// strategies reorder by their own logic (smart evaluation, cascade
		// price, rotation), so the client's steer is reapplied last. Its
		// first choice is tried first; everything else keeps the strategy's
		// relative order behind it.
		if prefs := providerPreferencesFromContext(ctx); prefs.active() {
			prefixToNode, _ := h.nodePrefixToIDMap()
			models = prefs.reorder(models, prefixToNode, h.providerSortMetrics(prefs.Sort))
		}
		// The order is final: record the routing decision beside the request.
		recordRouteDecision(ctx, comboName, strategy, comboModels, models)
	}

	// If every model fails, retry the whole pass once after a bounded
	// Retry-After wait so a transient provider blip doesn't surface as a hard
	// 429 to the client.
	for attempt := 0; attempt < 2 && len(models) > 0; attempt++ {
		if attempt > 0 {
			wait := retry.wait()
			if wait == 0 {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			// Fresh pass: re-allow connections locked by the previous attempt
			// (their cooldown has elapsed) and clear the error state.
			lastErr = nil
			firstRequestScoped = nil
			retry.reset()
			excludeIDs = nil
			flakyRetries = 0
		}

		// See the chat loop: the entry tried last is the last one this pass
		// can actually send a request for, not the last one stored.
		lastTried := newComboLastTried(ctx, h, models)

		for i, entry := range models {
			modelInfo := h.resolveModelEntry(ctx, entry)
			if modelInfo == nil {
				continue
			}
			isLastModel := i == lastTried.index(excludeIDs)

			// Skip unavailable (model-locked) providers
			if !h.Repo.ProviderAvailableForRequest(ctx, modelInfo.Provider, modelInfo.Model) {
				log.Warn("combo", "skip unhealthy", "provider", modelInfo.Provider, "model", modelInfo.Model)
				if lastErr == nil {
					lastErr = &upstreamError{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"message":"all connections for this provider are rate-limited","type":"rate_limit_error","code":429}}`)}
				}
				continue
			}
			// Skip members whose per-model breaker is already open instead of
			// fanning out across every connection for the same cooling model.
			if !handlerutil.IsProbeContext(ctx) && !modelBreakerAllowed(modelInfo.Provider, modelInfo.Model) {
				retryAfter, _ := modelBreakerRetryAfter(modelInfo.Provider, modelInfo.Model)
				ue := modelBreakerUnavailable(retryAfter)
				log.Warn("combo", "model breaker open, skipping member",
					"provider", modelInfo.Provider, "model", modelInfo.Model, "retryAfter", retryAfter.String())
				retry.note(ue)
				lastErr = ue
				continue
			}

			candidateCtx := ctx
			candidateWriter := http.ResponseWriter(cw)
			// See the chat loop: the candidate tried last keeps the global deadline.
			var timeoutGate *comboResponseTimeout
			if responseTimeout > 0 && !isLastModel {
				timeoutGate = newComboResponseTimeout(ctx, cw, responseTimeout)
				defer timeoutGate.finish()
				candidateCtx, candidateWriter = timeoutGate.ctx, timeoutGate
			}

			var entrySuccess bool
			// See the chat loop: never resend this entry to a connection it
			// already tried.
			var tried []string
			// See the chat loop: the same cap, resolved from the same settings
			// row, so a business request and a chat request agree on how long a
			// member may grind its pool.
			memberCap := db.ComboMemberAttemptCapFor(settings, modelInfo.Provider)
			// Try up to 10 connections for this model entry
			for connAttempt := 0; connAttempt < 10; connAttempt++ {
				// See the chat loop: only failed accounts count toward the cap.
				if memberCap > 0 && len(tried) >= memberCap {
					log.Warn("combo", "member attempt cap reached, next member",
						"provider", modelInfo.Provider, "model", modelInfo.Model,
						"failed", len(tried), "cap", memberCap)
					break
				}
				var connID string
				var picked *ProviderConnection
				var connData *ConnectionData
				isKnownNoAuth := false
				if cfg, ok := providers.KnownProviders[modelInfo.Provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
					isKnownNoAuth = true
					connData = &ConnectionData{
						APIKey:      cfg.DefaultAPIKey,
						Provider:    modelInfo.Provider,
						ProxyPoolID: h.ResolveProviderProxyPoolID(modelInfo.Provider),
					}
				} else {
					var cData *ConnectionData
					var err error
					picked, cData, err = h.getBestConnectionWithContext(candidateCtx, modelInfo.Provider, modelInfo.ConnectionID, entryExcludes(excludeIDs, tried), modelInfo.Model)
					if err != nil {
						if refusal, blocked := providerLimitRefusal(err); blocked {
							log.Info("combo", "provider node unusable, next candidate",
								"provider", modelInfo.Provider, "model", modelInfo.Model, "axis", refusal.Axis)
							var refusedErr *upstreamError
							errors.As(err, &refusedErr)
							if refusedErr != nil {
								lastErr = refusedErr
							}
						}
						break
					}
					connID = picked.ID
					connData = cData
				}
				// Skip a connection already locked for this model, reading the
				// blob picked already carries — same rationale as the chat loop.
				// ignoreRateLimit lifts the lock (see the chat loop's twin).
				if picked != nil {
					lockKey := canonicalLockModel(modelInfo.Provider, modelInfo.Model)
					locked := db.ConnectionModelLockedData(picked.Data, lockKey)
					if !locked && lockKey != modelInfo.Model {
						locked = db.ConnectionModelLockedData(picked.Data, modelInfo.Model)
					}
					if locked && !ignoresRateLimit(picked) {
						log.Warn("combo", "skip locked connection", "provider", modelInfo.Provider, "model", modelInfo.Model, "lockKey", lockKey, "conn", picked.ID)
						excludeIDs = append(excludeIDs, picked.ID)
						continue
					}
				}

				entryBody, err := adapterTrimmedMap(translatedReq, entry, adapterModels)
				if err != nil {
					handlerutil.WriteJSONError(cw, http.StatusBadRequest, "failed to parse request body")
					return
				}
				entryBody["model"] = h.wireModelForNode(modelInfo.Provider, modelInfo.Model)
				candidateCtx = h.applyJailbreak(candidateCtx, entryBody, comboName, jailbreakLegIDs(modelInfo.Provider, modelInfo.Model)...)

				upstreamJSON, err := json.Marshal(entryBody, json.Deterministic(true))
				if err != nil {
					break
				}

				fwdCtx := candidateCtx
				targetWriter := candidateWriter
				var streamPeeker *internalproxy.StreamContentPeeker
				customJSON := isCustomJSONConn(connData)
				// The response timeout advances a combo to the next member,
				// which for a business endpoint would replay its operation.
				// Its member runs to completion instead; a gate that already
				// fired leaves the request unsent and falls back as usual.
				if customJSON && timeoutGate != nil {
					timeoutGate.disarm()
				}
				// A custom JSON answer is final even when empty, so it is served
				// like the last member's rather than probed for a fallback that
				// would replay the business request.
				if !isStream {
					fwdCtx = internalproxy.WithZeroContentProbe(candidateCtx, !isLastModel && !customJSON && flakyRetries < antiFlakyRetryCap)
					// The retry count rides on the headers of the answer that
					// finally reaches the client, so it is stamped before the
					// retrying attempt is dispatched.
					noteAntiFlakyRetry(cw, flakyRetries)
				} else if !isLastModel && !customJSON {
					streamPeeker = internalproxy.NewStreamContentPeeker(candidateWriter)
					targetWriter = streamPeeker
				}
				var providerCfg *providers.ProviderConfig
				if cfg, err := h.getProviderConfigCtx(candidateCtx, modelInfo.Provider, nil); err == nil {
					providerCfg = cfg
				}
				upstreamClaude := memberSpeaksMessages(modelInfo.Provider, modelInfo.Model, providerCfg)
				translateResp := !upstreamClaude && !translator.IsResponsesClient(ctx)

				attemptStart := time.Now()
				msgComboParams := forwardRequestParams{
					Ctx: fwdCtx, W: targetWriter, Provider: modelInfo.Provider, Model: modelInfo.Model,
					RequestedModel: comboName, ComboName: comboName, Attempts: attemptCount(ctx),
					ConnectionID: connID, ConnName: connObjName(picked), ConnEmail: connObjEmail(picked),
					ConnData: connData, Body: upstreamJSON,
					IsStream: isStream, TranslateResponse: translateResp,
					Endpoint: forwardEndpoint(ctx, "/v1/messages"),
				}
				fwdErr := h.tryForwardWithConnection(msgComboParams)
				if fwdErr != nil && (timeoutGate == nil || !timeoutGate.timedOut()) {
					fwdErr = h.walkPoolOnFreeTierRefusalFor(msgComboParams, connID, connObjName(picked), connObjEmail(picked), fwdErr)
				}
				if timeoutGate != nil && timeoutGate.timedOut() && ctx.Err() == nil {
					fwdErr = context.DeadlineExceeded
				}
				if streamPeeker != nil {
					if finishErr := streamPeeker.Finish(); finishErr != nil {
						if fwdErr == nil || errors.Is(finishErr, internalproxy.ErrStreamingInbandError) {
							fwdErr = finishErr
						}
					}
				}
				RecordAttemptFromContext(ctx, connID, connObjName(picked), modelInfo.Provider, modelInfo.Model, 0, redactStructuredTOSError(modelInfo.Provider, fwdErr), time.Since(attemptStart).Milliseconds())
				if fwdErr != nil && connID != "" {
					tried = append(tried, connID)
				}

				if fwdErr != nil {
					if timeoutGate != nil && timeoutGate.timedOut() && ctx.Err() == nil {
						log.Warn("combo", "model response timeout, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = comboTimeoutError()
						break
					}
					if errors.Is(fwdErr, internalproxy.ErrStreamingPreOutputQuota) {
						// Same contract as the chat lane: a first-frame
						// structured billing-quota code is credential-scoped
						// and the stream was never committed, so rotate to
						// the next combo account instead of stopping the chain.
						log.Warn("combo", "pre-output billing-quota error, rotating to next member",
							"provider", modelInfo.Provider, "model", modelInfo.Model, "conn", connID)
						code := "insufficient_quota"
						var quotaErr *internalproxy.PreOutputQuotaError
						if errors.As(fwdErr, &quotaErr) && quotaErr.Code != "" {
							code = quotaErr.Code
						}
						ue := &upstreamError{
							StatusCode: http.StatusTooManyRequests,
							Body:       preOutputQuotaBody(code, fwdErr.Error()),
						}
						h.recordModelCooldown(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
						h.comboLockRetryable(ctx, &excludeIDs, connID, modelInfo.Provider, modelInfo.Model, ue)
						retry.note(ue)
						lastErr = ue
						break
					}
					if errors.Is(fwdErr, internalproxy.ErrStreamingInbandError) {
						// A provider-injected in-band error is an explicit
						// failure signal. The peeker already committed the
						// error frame to the client, so stop the chain and
						// do not fail over to the next combo member.
						log.Warn("combo", "in-band upstream error, stopping chain, no failover",
							"provider", modelInfo.Provider, "model", modelInfo.Model, "conn", connID)
						var ue *upstreamError
						if !errors.As(fwdErr, &ue) {
							ue = &upstreamError{
								StatusCode: http.StatusBadGateway,
								Body:       upstreamErrorBody(fwdErr.Error()),
							}
						}
						h.recordModelCooldown(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
						if triggers[ue.StatusCode] {
							h.comboLockRetryable(ctx, &excludeIDs, connID, modelInfo.Provider, modelInfo.Model, ue)
						}
						retry.note(ue)
						lastErr = ue
						inbandError = true
						break
					}
					if errors.Is(fwdErr, internalproxy.ErrStreamingZeroContent) {
						log.Warn("combo", "streaming zero content, falling back to next model", "provider", modelInfo.Provider, "model", modelInfo.Model)
						lastErr = &upstreamError{StatusCode: http.StatusOK, Body: []byte(`{"error":{"message":"streaming zero content"}}`)}
						break
					}
					var zcErr *internalproxy.ZeroContentError
					if errors.As(fwdErr, &zcErr) {
						// Same contract as the chat lane: a finished 200 that
						// is empty or degenerate is retried on another
						// account of the same model, capped, fail-open.
						flakyRetries++
						log.Warn("combo", "flaky 200 intercepted, retrying on another account", "provider", modelInfo.Provider, "model", modelInfo.Model, "conn", connID, "reason", zcErr.Reason, "retries", flakyRetries)
						lastErr = &upstreamError{StatusCode: http.StatusOK, Body: zcErr.Body}
						continue
					}
					if ctx.Err() != nil {
						// The gateway's own bound expiring is a 504, not a 499:
						// the client is still there and needs to know the cut
						// was policy, not a hangup.
						if isRequestDeadline(ctx) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
							// Local: the account was never exercised, so the 504
							// must not cool it (see the same branch in fallback.go).
							lastErr = &upstreamError{StatusCode: http.StatusGatewayTimeout, Body: requestDeadlineBody(), Local: true}
							break
						}
						lastErr = &upstreamError{StatusCode: StatusClientClosedRequest, Body: []byte(clientClosedBody)}
						break
					}
					if isGuardrailBlock(fwdErr) || isHookRejection(fwdErr) {
						// See the chat branch above: a policy refusal stops the
						// turn instead of being replayed against the next model.
						log.Warn("combo", "guardrail block, stopping turn", "provider", modelInfo.Provider, "conn", connID)
						var blocked *upstreamError
						errors.As(fwdErr, &blocked)
						lastErr = blocked
						break
					}
					if _, refused := providerLimitRefusal(fwdErr); customJSON && !refused {
						log.Warn("combo", "custom JSON attempt failed, not replaying", "provider", modelInfo.Provider, "conn", connID)
						lastErr = customJSONTerminalError(fwdErr)
						noReplay = true
						break
					}
					if attempt, refused := providerLimitRefusal(fwdErr); refused {
						// Same contract as the OpenAI loop: the endpoint is busy,
						// so the next candidate is tried without a cooldown on an
						// account that did nothing wrong.
						log.Info("combo", "provider limit, next candidate",
							"provider", modelInfo.Provider, "model", modelInfo.Model,
							"axis", attempt.Axis, "conn", connID)
						var refusedErr *upstreamError
						errors.As(fwdErr, &refusedErr)
						if refusedErr != nil {
							lastErr = refusedErr
						}
						if isKnownNoAuth {
							break
						}
						continue
					}
					var ue *upstreamError
					if errors.As(fwdErr, &ue) {
						// A structured Antigravity ToS verdict applies to the account,
						// not to this request: park it even when this combo's fallback
						// triggers exclude 403.
						if h.quarantineAntigravityTOS(ctx, modelInfo.Provider, connID, ue) {
							retry.note(ue)
							lastErr = ue
							continue
						}
						// Same contract as the OpenAI loop: a 410 naming a dead
						// model is a provider-wide fact, so it is recorded and
						// the next combo entry is tried (#179). The connection
						// stays out of excludeIDs — see the OpenAI loop: that
						// list spans the pass, and a single-account provider
						// would have nothing left to fail over to.
						if providers.IsModelDeprecation(ue.StatusCode, ue.Body) {
							h.recordModelDeprecation(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
							retry.note(ue)
							lastErr = ue
							break
						}
						// A model-level fault that is not a permanent
						// deprecation (404, model-scoped 429, or gateway
						// fault 500-504) earns a transient cooldown badge.
						// One cooldown per business request per model —
						// deduped by the TTL cache inside
						// recordModelCooldown.
						h.recordModelCooldown(ctx, modelInfo.Provider, modelInfo.Model, connID, ue)
						// A prompt that does not fit this model fails the same
						// way on every connection to it, so advancing to the
						// next combo member is the only move that can succeed
						// (#338). Breaking here also skips
						// comboLockRetryable: the account is fine, and cooling
						// it down would take a healthy connection out of the
						// rotation.
						if providers.IsModelFitError(ue.StatusCode, ue.Body) {
							log.Info("combo", "model too small for request, next member",
								"provider", modelInfo.Provider, "model", modelInfo.Model)
							retry.note(ue)
							lastErr = ue
							break
						}
						// Same contract as the chat loop: a 4xx outside 429
						// rejects the request itself, so the account's other
						// connections answer the same way. Advance to the next
						// combo member and keep the first such refusal as the
						// terminal error — it is the only one that names what
						// to change (#5057).
						if isRequestScopedComboError(ue, triggers) {
							noteRequestScoped(&firstRequestScoped, ue, triggers)
							log.Info("combo", "request-scoped rejection, next member",
								"status", ue.StatusCode, "provider", modelInfo.Provider, "model", modelInfo.Model)
							retry.note(ue)
							lastErr = ue
							break
						}
						if isModelBreakerRefusal(ue) {
							log.Warn("combo", "model breaker refused, advancing to next member",
								"provider", modelInfo.Provider, "model", modelInfo.Model, "conn", connID)
							retry.note(ue)
							lastErr = ue
							break
						}
						if triggers[ue.StatusCode] {
							if isComboGatewayFault(ue) {
								// recordModelCooldown above already parked this
								// model on this connection. Keep the account in
								// rotation so a sibling member on the same
								// provider can serve the turn; `tried` still
								// stops this entry from re-dialing it.
								log.Info("combo", "gateway fault, next member keeps the account",
									"status", ue.StatusCode, "provider", modelInfo.Provider, "conn", connID)
							} else {
								h.comboLockRetryable(ctx, &excludeIDs, connID, modelInfo.Provider, modelInfo.Model, ue)
							}
						}
						retry.note(ue)
						lastErr = ue
						if isKnownNoAuth {
							break
						}
						continue
					}
					lastErr = &upstreamError{StatusCode: http.StatusBadGateway, Body: upstreamErrorBody(fmt.Sprintf("upstream error: %v", fwdErr))}
					if isKnownNoAuth {
						break
					}
					continue
				}

				entrySuccess = true
				break
			}
			if timeoutGate != nil && timeoutGate.finish() && ctx.Err() == nil {
				lastErr = comboTimeoutError()
				modelTimedOut = true
				entrySuccess = false
				h.benchTimedOutModel(comboName, entry, timeoutGrace)
			}

			// A failed smart-pinned model loses its session pin, so the next
			// turn re-evaluates instead of returning to a dead model.
			if !entrySuccess {
				h.clearFailedSmartSticky(ctx, entry)
			}
			if inbandError {
				break
			}
			if entrySuccess || ctx.Err() != nil {
				return
			}
			if noReplay || isGuardrailBlock(lastErr) || isHookRejection(lastErr) {
				// See handleComboFallback: a policy refusal ends the turn.
				break
			}
		}
		if noReplay || isGuardrailBlock(lastErr) || isHookRejection(lastErr) {
			break
		}

		// All entries failed. Retry once only if a bounded wait is available;
		// otherwise fall through to the error response below.
		if lastErr == nil || ctx.Err() != nil || attempt == 1 || modelTimedOut || inbandError {
			break
		}
	}

	if cw.IsCommitted() {
		return
	}

	if lastErr != nil && isRetryableComboError(lastErr) {
		if fallbackCombos := h.comboFallbackCombos(ctx, comboName); len(fallbackCombos) > 0 {
			if visited == nil {
				visited = make(map[string]bool)
			}
			visited[comboName] = true
			for _, fbComboName := range fallbackCombos {
				if visited[fbComboName] {
					continue
				}
				if h.Repo == nil {
					continue
				}
				combo, err := h.Repo.GetComboByNameForRequest(ctx, fbComboName)
				log.Info("combo", "trying fallback combo repo result", "fbComboName", fbComboName, "err", err, "comboNil", combo == nil)
				if err != nil || combo == nil || combo.Models == "" {
					continue
				}
				fbModels := combo.ModelNames()
				if len(fbModels) == 0 {
					if err := json.Unmarshal([]byte(combo.Models), &fbModels); err != nil || len(fbModels) == 0 {
						continue
					}
				}
				flattened, err := h.flattenComboModels(ctx, fbModels)
				if err != nil || len(flattened) == 0 {
					continue
				}
				// The fallback combo's members are fresh entries that never
				// passed the request's steer, so they face the same filter
				// here — an excluded provider must not become reachable
				// through a fallback combo after the primary one failed. A
				// survivor-empty set skips this fallback rather than
				// dispatching to an excluded provider.
				if prefs := providerPreferencesFromContext(ctx); prefs.active() {
					prefixToNode, nerr := h.nodePrefixToIDMap()
					if nerr != nil {
						log.Warn("combo", "fallback combo skipped, provider preferences cannot be enforced", "combo", fbComboName, "error", nerr)
						continue
					}
					kept, ferr := prefs.filterCandidates(flattened, prefixToNode)
					if ferr != nil {
						log.Info("combo", "fallback combo excluded by provider preferences", "combo", fbComboName, "reason", ferr)
						continue
					}
					flattened = kept
				}
				strat, sticky, _ := h.resolveComboRouting(ctx, combo.Name, combo.Strategy)

				nextVisited := make(map[string]bool, len(visited)+1)
				for k, v := range visited {
					nextVisited[k] = v
				}
				nextVisited[fbComboName] = true

				if cw.IsCommitted() {
					return
				}
				clearRouteHeaders(cw)

				h.handleMessagesComboFallbackWithVisited(ctx, cw, translatedReq, flattened, strat, isStream, fbComboName, sticky, nextVisited, false, adapterModels...)
				if cw.IsCommitted() {
					return
				}
			}
		}
	}

	if !isRoot {
		// As a child fallback combo, do not commit terminal error to cw so the parent
		// combo can continue trying its remaining fallbackCombos.
		return
	}

	if cw.IsCommitted() {
		return
	}
	// Same terminal rule as the chat loop: the first member that rejected the
	// request itself outranks a later member's 5xx, which names nothing the
	// client can fix (#5057).
	terminal := firstRequestScoped
	if terminal == nil {
		terminal = lastErr
	}
	if terminal != nil {
		if cw.IsCommitted() {
			log.Error("combo", "upstream error after headers committed", "error", terminal)
			return
		}
		retry.writeError(cw, terminal)
		return
	}
	if cw.IsCommitted() {
		return
	}
	handlerutil.WriteJSONError(cw, http.StatusBadGateway, "all combo models failed: no valid entries")
}
