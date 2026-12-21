package chat

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	internalproxy "9router/proxy/internal/proxy"
	"9router/proxy/internal/tokensaver"
	"9router/proxy/internal/translator"
)

// comboVisited is the set of combos this turn has already dispatched. The
// turn and its hedged member share one set: a clone taken when the hedge was
// armed misses every mark the turn makes after that, so both could dispatch
// the same fallback combo — two upstream spends for one answer.
type comboVisited struct {
	mu  sync.Mutex
	set map[string]bool
}

func newComboVisited() *comboVisited { return &comboVisited{set: make(map[string]bool)} }

func (v *comboVisited) mark(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.set[name] = true
}

func (v *comboVisited) marked(name string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.set[name]
}

// claim marks name as dispatched and reports whether this caller is the one
// that gets to dispatch it: the check and the mark are one atomic step, so a
// raced sibling cannot dispatch the same combo between them.
func (v *comboVisited) claim(name string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.set[name] {
		return false
	}
	v.set[name] = true
	return true
}

// handleComboFallback iterates through combo model entries, trying each one.
// Auto-capability-switch: floats vision/pdf-capable models to the front.
// adapterModels holds the capacity-adapter entries injected for this request;
// their history is trimmed to their context window before forwarding.
func (h *ChatHandler) handleComboFallback(ctx context.Context, w http.ResponseWriter, body []byte, comboModels []string, strategy string, isStream bool, translateResponse bool, comboName string, stickyLimit int, adapterModels ...string) {
	if FallbackAttemptRecorderFrom(ctx) == nil {
		ctx = WithFallbackAttemptRecorder(ctx, NewFallbackAttemptRecorder())
	}
	// Inject the combo's own custom system prompt before any model attempt, so
	// every member of the combo carries the same operator instructions. When
	// set, the global system prompt prefix/suffix is skipped for this request
	// (the combo prompt replaces it, it does not stack on top).
	// handleComboFallback serves /v1/chat/completions, so the body is OpenAI
	// format: inject into messages[] with claudeNative=false.
	if h.Repo != nil && comboName != "" {
		if combo, err := h.Repo.GetComboByNameForRequest(ctx, comboName); err == nil && combo != nil && combo.CustomPrompt != "" {
			if next, did := tokensaver.InjectPrefixSystemPrompt(body, combo.CustomPrompt, false); did {
				body = next
				ctx = WithComboCustomPrompt(ctx)
			}
		}
	}
	cw := newCommittedResponseWriter(w)
	cw.stream = isStream
	cw.responsesClient = translator.IsResponsesClient(ctx)
	h.handleComboFallbackWithVisited(ctx, cw, body, comboModels, strategy, isStream, translateResponse, comboName, stickyLimit, nil, true, adapterModels...)
}

func (h *ChatHandler) handleComboFallbackWithVisited(ctx context.Context, cw *committedResponseWriter, body []byte, comboModels []string, strategy string, isStream bool, translateResponse bool, comboName string, stickyLimit int, visited *comboVisited, isRoot bool, adapterModels ...string) {
	if visited == nil {
		visited = newComboVisited()
	}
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
	// Connections that failed with a retryable status this request; remaining
	// combo models must not re-select them (same account = same 429 quota).
	var excludeIDs []string

	settings := h.settingsForRequest(ctx)

	var models []string
	comboModels, adapterModels = h.filterAvailableComboModels(ctx, comboModels, adapterModels)
	if len(comboModels) == 0 {
		lastErr = allComboModelsUnavailableError()
	} else {
		// 1. Apply combo rotation strategy first. The smart strategy orders the
		// models itself (System One evaluation + session stickiness) and carries
		// its routing state on the context for the failure loop below.
		//
		// RespectStoredOrder skips the rotation and walks the stored list as-is,
		// so the order the operator arranged in the editor is the fallback chain.
		// The smart, tokenmaxxing, expiry-first, and cascade strategies are
		// exempt: they compute dynamic ranking (by task suitability, quota
		// allowance, quota deadline, and unit price respectively), so honoring
		// stored order would defeat the evaluation they exist to perform.
		if strategy == "smart" {
			ctx, models = h.applySmartRouting(ctx, body, comboModels, comboName)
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
			if narrowed, _, _changed := h.applyIntentRouting(ctx, comboName, comboModels, body); _changed {
				comboModels = narrowed
			}
			models = h.applyComboStrategyForConversation(ctx, strategy, comboModels, comboName, stickyLimit, detectNewTurn(body), conversationFingerprint(body), comboOwn)
		}

		// 2. Auto-capability-switch: float models that satisfy the request's required capabilities to the front.
		// This ensures that if the rotated model lacks required capabilities (e.g., vision), a capable model overrides it.
		if required := DetectRequiredCapabilities(body); len(required) > 0 && len(models) > 0 {
			reordered := h.reorderComboByCapabilities(models, required)
			if len(reordered) > 0 && reordered[0] != models[0] {
				log.Info("combo", "auto-switch", "caps", keysString(required), "model", reordered[0])
			}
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

		// The entry tried last is the last one this pass can actually send a
		// request for, not the last one stored: unresolved entries, a
		// model-locked provider and a provider with nothing left to dial are
		// all skipped before anything is forwarded. The tracker recomputes
		// when this pass excludes another connection, so a member that the
		// pass itself takes out of reach stops counting as the last one.
		lastTried := newComboLastTried(ctx, h, models)

		// The delayed hedge spends the member that races beside this one, so
		// the loop must not send it again (opt82 raced members are decided:
		// winner, loser, or failed).
		hedgeSpent := -1
		// At most one hedge per turn: a second one would pay for two extra
		// upstream requests inside a single answer.
		hedged := false

		for i, entry := range models {
			if i == hedgeSpent {
				continue
			}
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
			var seatBudgetMs int
			if settings != nil {
				seatBudgetMs = settings.SeatAttemptBudgetMs
				if settings.ProviderOverrides != nil {
					if ov, ok := settings.ProviderOverrides[modelInfo.Provider]; ok {
						if ov.SeatBudgetMs > 0 {
							seatBudgetMs = ov.SeatBudgetMs
						}
						candidateCtx = attachProviderRetryPolicy(candidateCtx, ov)
					}
				}
			}
			if seatBudgetMs > 0 {
				candidateCtx = internalproxy.WithSeatBudget(candidateCtx, seatBudgetMs)
			}
			// The raced member's own context: the gate cancels it when the
			// hedged member answers first, which is the only way a streaming
			// member's upstream request is cut off mid-answer.
			candidateCtx, candidateCancel := context.WithCancel(candidateCtx)
			defer candidateCancel()
			// Delayed hedge (opt82): both members of a race write through
			// this gate, which relays the first bytes to the client and
			// cancels the loser. It stays transparent until a race is armed.
			hedge := newComboHedgeRace(cw, candidateCancel)
			defer hedge.stop()
			candidateWriter := http.ResponseWriter(hedge.primaryWriter())
			// The candidate tried last keeps the global deadline: the response
			// timeout only advances a combo, it never makes one fail sooner
			// than it would without the setting (#744).
			var timeoutGate *comboResponseTimeout
			// A streaming member that sends no response within
			// comboFirstResponseWindow is abandoned for the next one (Pro
			// pro.19 opt78). The default only fills in when the operator
			// left this combo's firstTokenTimeoutMs unset, and the gate is
			// disarmed by the first byte, so a stream that has begun is
			// never cut. Non-streaming members are not armed: their headers
			// and body arrive together, so a first-response bound there
			// would only shorten a healthy slow answer.
			window := responseTimeout
			if window <= 0 && isStream {
				window = comboFirstResponseWindow
			}
			if window > 0 && !isLastModel {
				// The hedge and the timeout gate share one writer face: the
				// first-response bound must not cut a stream the hedge won.
				timeoutGate = newComboResponseTimeout(candidateCtx, hedge.primaryWriter(), window)
				defer timeoutGate.finish()
				candidateCtx, candidateWriter = timeoutGate.ctx, timeoutGate
			}
			var entrySuccess bool
			// Connections this entry already sent the request to. A failure
			// that does not lock the account (a 400, a 500, a busy endpoint)
			// left it selectable, so without this the next connection attempt
			// picked the same account and resent the same request.
			var tried []string
			// memberCap bounds the failed accounts this entry may spend before
			// the combo moves on; 0 keeps the exhaustive ten-connection walk.
			memberCap := db.ComboMemberAttemptCapFor(settings, modelInfo.Provider)
			// The trim is a pure function of (body, entry, adapterModels), none
			// of which the walk changes: compute it once per entry, not once per
			// connection attempt. The per-attempt unmarshal stays — applyJailbreak
			// mutates the decoded map, so a fresh parse per attempt is load-bearing.
			upstreamBodyJSON := adapterTrimmedBody(body, entry, adapterModels)
			// Try up to 10 connections for this model entry
			for connAttempt := 0; connAttempt < 10; connAttempt++ {
				// The cap counts failed accounts, not iterations: a connection
				// skipped as locked or unavailable costs no attempt, so only
				// `tried` is compared against it. Breaking here leaves the
				// entry to the next combo member, which is the whole point of
				// the setting.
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
						// A node the gateway refuses on purpose — expired contract,
						// spent lifetime quota — must reach the client as that
						// refusal rather than as an anonymous "all combo models
						// failed": an operator can act on the first and not on the
						// second.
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
				// Skip a connection that is already locked for this model.
				// picked.Data is already in memory — the repo call re-fetched
				// and re-parsed the same row per connection attempt.
				// ignoreRateLimit lifts the lock: the operator chose to ride
				// out rate-limit windows on this connection instead of
				// skipping them (recordModelCooldown still writes the lock,
				// and the dashboard badge keeps showing it).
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

				var upstreamBody map[string]any

				if err := json.Unmarshal(upstreamBodyJSON, &upstreamBody); err != nil {
					handlerutil.WriteJSONError(cw, http.StatusBadRequest, "failed to parse request body")
					return
				}
				upstreamBody["model"] = h.wireModelForNode(modelInfo.Provider, modelInfo.Model)
				repairToolCallIDsInMap(upstreamBody)
				candidateCtx = h.applyJailbreak(candidateCtx, upstreamBody, comboName, jailbreakLegIDs(modelInfo.Provider, modelInfo.Model)...)
				upstreamJSON, err := json.Marshal(upstreamBody, json.Deterministic(true))
				if err != nil {
					break
				}

				var fwdErr error
				fwdCtx := candidateCtx
				targetWriter := candidateWriter
				var streamPeeker *internalproxy.StreamContentPeeker
				customJSON := isCustomJSONConn(connData)
				if customJSON && hedge.isArmed() {
					if hedge.wonByHedge() {
						// The hedged member already answered the client, so
						// sending the business call now would repeat its
						// operation: the turn is over.
						entrySuccess = true
						break
					}
					// A custom JSON node is a business call whose operation
					// may not be repeated, so a second member may never be
					// sent beside it.
					hedge.abort()
				}
				if !hedged && !customJSON && comboHedgeArms(isStream, i, len(models), responseTimeout) {
					next := models[i+1 : i+2]
					// The hedge shares the turn's visited set: a clone taken
					// here would miss the fallback marks the turn makes after
					// arming, so both could dispatch the same fallback combo.
					hedge.arm(ctx, responseTimeout, func(hedgeCtx context.Context) {
						h.handleComboFallbackWithVisited(hedgeCtx, newCommittedResponseWriter(hedge.hedgeWriter()), body, next, strategy, isStream, translateResponse, comboName, stickyLimit, visited, false, adapterModels...)
					})
					hedged = true
				}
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
				attemptStart := time.Now()
				if modelInfo.Provider == "mimo-free" {
					comboMetrics := &streamMetrics{}
					upstreamJSON = clampMimoFreeReasoning(upstreamJSON, modelInfo.Model)
					fwdErr = h.MimoFreeChat(fwdCtx, targetWriter, upstreamJSON, isStream, comboMetrics)
				} else {
					comboParams := forwardRequestParams{
						Ctx: fwdCtx, W: targetWriter, Provider: modelInfo.Provider, Model: modelInfo.Model,
						RequestedModel: comboName, ComboName: comboName, Attempts: attemptCount(ctx),
						ConnectionID: connID, ConnName: connObjName(picked), ConnEmail: connObjEmail(picked),
						ConnData: connData, Body: upstreamJSON,
						IsStream: isStream, TranslateResponse: translateResponse,
						Endpoint: forwardEndpoint(ctx, "/v1/chat/completions"),
					}
					fwdErr = h.tryForwardWithConnection(comboParams)
					if fwdErr != nil && (timeoutGate == nil || !timeoutGate.timedOut()) {
						fwdErr = h.walkPoolOnFreeTierRefusalFor(comboParams, connID, connObjName(picked), connObjEmail(picked), fwdErr)
					}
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
						// A 200 stream whose first frame is a structured
						// billing-quota code is credential-scoped: the
						// stream was never committed, so the failure is
						// reversible. Park the sick account for the quota
						// cooldown and rotate to the next combo member
						// instead of stopping the chain.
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
						// Anti-flaky guard: a finished 200 that is empty
						// or degenerate is retried on another account of
						// the same model (tried already excludes this one).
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
						// A policy refusal is final: every other connection and
						// model in the combo would receive the same prompt and
						// answer with the same refused content, so continuing
						// would spread it across every provider the combo names.
						log.Warn("combo", "guardrail block, stopping turn", "provider", modelInfo.Provider, "conn", connID)
						var ue *upstreamError
						errors.As(fwdErr, &ue)
						lastErr = ue
						break
					}
					if _, refused := providerLimitRefusal(fwdErr); customJSON && !refused {
						log.Warn("combo", "custom JSON attempt failed, not replaying", "provider", modelInfo.Provider, "conn", connID)
						lastErr = customJSONTerminalError(fwdErr)
						noReplay = true
						break
					}
					if attempt, refused := providerLimitRefusal(fwdErr); refused {
						// A provider at its own capacity is neither an account
						// fault nor a bad model: cooling the connection down
						// would park a healthy account, and the next candidate
						// may be free. Keep the refusal as the terminal error for
						// when none is left.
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
						// A 410 naming a dead model is a routing fact, not an account
						// fault: every connection to this provider answers the same
						// way. Record it, then leave this entry for the next combo
						// model (#179).
						//
						// The connection is deliberately NOT added to excludeIDs:
						// that list spans the whole pass, so excluding it here would
						// starve every later entry on a single-account provider —
						// exactly the case the failover exists to rescue. The model
						// lock recordModelDeprecation writes is per provider/model,
						// which is the scope that actually matters.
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
						// A 4xx outside 429 rejects the request itself, so the
						// account's other connections answer the same way:
						// advance to the next combo member instead of re-sending
						// here, and keep the first such refusal as the terminal
						// error — it is the only one that names what to change.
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
			if hedge.settle() {
				hedgeSpent = i + 1
			}
			if hedge.wonByHedge() {
				// The hedged member answered first: the client already has
				// its stream, this candidate's output is discarded, and
				// its upstream request was cancelled by the race. Nothing
				// below may run — the loser never served a byte, so its
				// failure must not cool the account or bench the model.
				return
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
				// A policy refusal ends the whole turn, not just this entry: the
				// next model would be sent the same prompt and answer with the
				// same refused content.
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
			visited.mark(comboName)
			for _, fbComboName := range fallbackCombos {
				if visited.marked(fbComboName) {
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

				if cw.IsCommitted() {
					return
				}
				// The claim is atomic with the mark, so a raced sibling
				// (the hedge member) that dispatches the same fallback
				// combo cannot slip between the check and this dispatch.
				// Claiming at the dispatch point, not at the check above,
				// keeps a repo miss from spending the combo.
				if !visited.claim(fbComboName) {
					continue
				}
				clearRouteHeaders(cw)

				h.handleComboFallbackWithVisited(ctx, cw, body, flattened, strat, isStream, translateResponse, fbComboName, sticky, visited, false, adapterModels...)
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
	// The pass is over with nothing committed. The terminal error is the first
	// member that rejected the request itself — a 400/404/422 — and not the
	// last failure: a later member failing with a 5xx says nothing the client
	// can act on, while the 4xx names the parameter or the model to change
	// (#5057).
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
