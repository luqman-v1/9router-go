package chat

import (
	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/guardrails"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/jsonfence"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/promptcache"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/semanticcache"
	"9router/proxy/internal/thinking"
	"9router/proxy/internal/translator"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type cacheCaptureWriter struct {
	http.ResponseWriter
	body       bytes.Buffer
	statusCode int
}

func (c *cacheCaptureWriter) WriteHeader(code int) {
	c.statusCode = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *cacheCaptureWriter) Write(b []byte) (int, error) {
	if c.statusCode == 0 {
		c.statusCode = http.StatusOK
	}
	if c.statusCode == http.StatusOK {
		c.body.Write(b)
	}
	return c.ResponseWriter.Write(b)
}

// HandleChatCompletions handles POST /v1/chat/completions (OpenAI format requests).
func (h *ChatHandler) HandleChatCompletions(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		middleware.WriteBodyReadError(w, r, err)
		return
	}
	defer r.Body.Close()

	var reqBody struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &reqBody); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// Request-level provider preferences (the OpenRouter-style "provider"
	// object). Parsed and stripped here, once, so every later stage — cache
	// keys, resolution, translation, upstream dispatch — sees one body that
	// no longer carries the client-only field.
	prefs, body := takeProviderPreferences(body)
	// Opt-in prompt templates (issue #2706): a message whose whole content is
	// template://<slug> expands here, before anything keys on the body — the
	// caches and resolution must see the expanded content, not the ref.
	expanded, ok := h.expandChatTemplatesOr400(w, body)
	if !ok {
		return
	}
	body = expanded
	// The steer's canonical bytes: both cache keys fold them in, so a
	// request steered away from a provider can never be answered by an
	// entry that provider produced.
	steer := prefs.canonical()

	// A "(level)" suffix is a request override, not part of the model id: it
	// comes off the name before the name is resolved against the aliases and
	// the combos, and the intent it carries travels on the context.
	modelName, suffixIntent := thinking.ParseSuffix(reqBody.Model)

	if reqBody.Model == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing model")
		return
	}
	if !validateModelHeaderValue(w, reqBody.Model) {
		return
	}

	// Bypass synthetic requests (Claude Code naming, warmup, keepalive)
	if handleBypassRequest(w, body, reqBody.Model, reqBody.Stream) {
		return
	}

	// Pre-filter on raw body bytes: only decode/inspect conversation history
	// for stalled tool loops when the request actually carries tool calls.
	// Keeps every non-tool request zero-cost (per §4.A, §4.G).
	if bytes.Contains(body, []byte(`"tool_calls"`)) || bytes.Contains(body, []byte(`"tool_use"`)) {
		var msgBody struct {
			Messages []map[string]any `json:"messages"`
		}
		if err := json.Unmarshal(body, &msgBody); err == nil {
			if h.CheckStalledToolLoopOpenAI(w, msgBody.Messages, reqBody.Model, reqBody.Stream) {
				return
			}
		}
	}

	sessionID := handlerutil.ExtractSessionID(r)
	if sessionID == "" {
		sessionID = claudeSessionIDFromBody(body)
	}
	ctx := handlerutil.WithSessionID(r.Context(), sessionID)
	// #2712: the run tag rides the same context the session id does, so the
	// usage bundle below persists it with the request's row.
	ctx = handlerutil.WithRunTag(ctx, r.Header.Get(handlerutil.RunTagHeader))
	// One settings read, one model resolution, one jailbreak lookup per
	// request: every later helper that needs any of them takes it from these
	// holders instead of querying SQLite again.
	ctx = withRequestMemos(ctx)
	// The access gate reads the holders off the request context, so the
	// request has to carry the context that holds them.
	r = r.WithContext(ctx)
	// Per-key model policy runs after the bypass path — synthetic warmup and
	// keepalive traffic never reaches a provider, so it is not an access
	// request — and before resolveModel, so a denied model never reaches
	// connection selection.
	if !h.enforceModelAccess(w, r, modelName) {
		return
	}
	// The end-to-end bound goes on first, so every later stage shares it: a
	// request parked in a combo fallback or a slow upstream still expires.
	ctx, cancelDeadline := WithTotalRequestDeadline(ctx, h.totalRequestTimeout(ctx))
	defer cancelDeadline()
	// Exclusive-lease headers: the owner identity and the generation fence
	// ride the request, and the lease it claims is released when the request
	// ends (spec: src/lib/exclusiveLeaseIsolation.ts).
	ctx, leaseErr := withExclusiveLeaseRequest(ctx, r, requestKey(r))
	if leaseErr != nil {
		writeLeaseRefusal(w, leaseErr)
		return
	}
	defer releaseExclusiveLeaseFromContext(ctx)
	ctx = executor.WithCodexLiteHeader(ctx, r.Header.Get(executor.CodexResponsesLiteHeader))
	// X-9Router-Token-Saver: off|0|false|bypass opts the whole request out of
	// every token saver; the flag travels on ctx to applyTokenSavers.
	if isTokenSaverBypassValue(r.Header.Get("X-9Router-Token-Saver")) {
		ctx = WithTokenSaverBypass(ctx)
	}
	// Helicone-Omit-Request/Omit-Response (#2691): the caller can stop this
	// request's bodies from being stored; the flags travel on ctx to
	// logUsage/LogFailure.
	ctx = withLogOmission(ctx, r)
	// Provider-scope limit state travels with the request: what one attempt
	// learns (this provider is full) must steer the next one, and must not
	// outlive the request (docs/provider-limits-plan.md D7).
	ctx = withProviderLimitState(ctx)
	ctx = handlerutil.WithClientAnthropicBeta(ctx, r.Header.Get("anthropic-beta"))
	// The Claude OAuth fingerprint reads the caller's UA/X-App/beta and, for a
	// native Claude Code client, its per-request ids.
	ctx = handlerutil.WithClientFingerprintHeaders(ctx, r.Header)
	ctx = handlerutil.WithClientAnthropicVersion(ctx, r.Header.Get("anthropic-version"))
	ctx = translator.WithRequestedModel(ctx, stripModelContextMarker(modelName))
	ctx = thinking.WithSuffixIntent(ctx, suffixIntent)
	// The operator's providerThinking overrides are read once here, not once
	// per connection attempt.
	ctx = h.withProviderThinkingModes(ctx)
	// Record the dispatching key so the outbound guardrail tap can resolve the
	// right policy. A keyless caller leaves it unset and the tap stays inert.
	ctx = withGuardrailKey(ctx, requestKeyID(r))
	// Record that this client wants machine-readable JSON before the request
	// fans out: the answer that has to be unwrapped is written several layers
	// down, behind the combo fallback loop, so the intent has to travel.
	if jsonfence.Wants(body) {
		ctx = jsonfence.With(ctx)
	}
	// Response JSON-schema validation (#2719): a request carrying
	// response_format json_schema arms the outbound check. The schema is
	// compiled here, where the client's own body is in hand — later stages
	// may downgrade json_schema to json_object for providers that cannot
	// honor it, and the answer must still be judged against what the caller
	// asked for. A request without a schema compiles nothing.
	if rs := guardrails.CompileResponseSchemaFromBody(body); rs != nil {
		rs.Audit = h.guardrailAudit()
		ctx = guardrails.WithResponseSchema(ctx, rs)
	}

	// Check prompt/response cache for non-streaming requests before model
	// resolution: a hit answers the turn without touching a provider, so it
	// must not depend on the model resolving. resolveModel below is what turns
	// an unknown model into a 400, and a cached answer for a model that has
	// since been retired is still the answer this client already paid for.
	//
	// The steer rides ctx so both keys below separate steers: a request
	// steered away from a provider must never be answered by an entry that
	// provider produced. The parsed preferences ride the same context so
	// the combo fallback loop can reapply the client's order after the
	// operator's strategy has ranked.
	if len(steer) > 0 {
		ctx = semanticcache.WithSteer(ctx, steer)
	}
	ctx = withProviderPreferences(ctx, prefs)
	// Request-level routing tags (issue #2677): metadata.tags narrows the
	// connection pool; they ride ctx like the provider steer.
	ctx = withRoutingTags(ctx, resolveRequestRoutingTags(body))
	// Per-request cache controls (#2687): X-9Router-Cache no-cache|bypass|
	// force-refresh|no-store plus TTL/namespace headers ride ctx into both
	// cache layers, where they may only narrow what the operator allows.
	cacheCtl := parseCacheControl(r.Header)
	ctx = semanticcache.WithCacheControl(ctx, cacheCtl)
	// Tag-based spend budgets (#2716): a tag whose ceiling is spent refuses
	// here, before any dispatch or cache answer is written.
	if h.enforceTagBudget(w, r, ctx) {
		return
	}
	// Per-session budget and iteration caps (#2721): a key's per-session
	// ceilings refuse here too, before any dispatch or cache answer is
	// written — the same position the tag budget holds.
	if h.enforceSessionCaps(w, r, ctx) {
		return
	}
	if !reqBody.Stream && h.SemanticCache != nil && h.SemanticCache.Enabled() {
		var openAIReq translator.OpenAIRequest
		if err := json.Unmarshal(body, &openAIReq); err == nil {
			if entry, score, hit := h.SemanticCache.Lookup(ctx, &openAIReq); hit {
				w.Header().Set("Content-Type", entry.ContentType)
				w.Header().Set("X-Cache", "HIT")
				w.Header().Set("X-Semantic-Similarity", fmt.Sprintf("%.4f", score))
				w.WriteHeader(http.StatusOK)
				w.Write(entry.ResponseBody)
				log.Info("chat", "semantic cache hit", "model", reqBody.Model, "similarity", fmt.Sprintf("%.4f", score))
				return
			}
			capture := &cacheCaptureWriter{ResponseWriter: w}
			w = capture
			defer func() {
				if capture.statusCode == http.StatusOK && capture.body.Len() > 0 {
					_ = h.SemanticCache.Store(ctx, &openAIReq, capture.body.Bytes(), "application/json")
				}
			}()
			ctx = semanticcache.WithCachedRequest(ctx, &openAIReq)
		}
	}
	// Exact-prompt cache: a second, cheaper layer for a byte-identical request.
	// The semantic layer above answers "close enough"; this one answers
	// "identical", which is what makes its footprint predictable enough to
	// bound in bytes. Each has its own switch: the exact layer can serve an
	// operator who wants no similarity matching at all, and the semantic
	// layer an operator who wants both.
	//
	// Only non-streaming requests: a streamed answer cannot be replayed as a
	// whole, and hashing it would mean buffering the response this layer exists
	// to avoid.
	if !reqBody.Stream && h.PromptCache != nil && h.TokenSaver != nil && h.TokenSaver.PromptCacheEnabled() {
		if key, ok := promptcache.HashRequest(reqBody.Model, body, steer, cacheCtl.Namespace); ok {
			// A bypass or force-refresh request skips the exact layer's
			// lookup too — the capture below still stores the fresh answer.
			if !cacheCtl.Bypass && !cacheCtl.ForceRefresh {
				if entry, hit := h.PromptCache.Get(key); hit {
					w.Header().Set("Content-Type", entry.ContentType)
					w.Header().Set("X-Cache", "HIT")
					w.Header().Set("X-Prompt-Cache", "exact")
					w.WriteHeader(entry.StatusCode)
					_, _ = w.Write(entry.Body)
					log.Info("chat", "prompt cache hit", "model", reqBody.Model, "bytes", len(entry.Body))
					return
				}
			}
			// Store on the way out. The writer is only armed when the request is
			// hashable, so a miss on an unhashable body never allocates a
			// capture for nothing.
			capture := &cacheCaptureWriter{ResponseWriter: w}
			w = capture
			defer func() {
				// no-store opts this response out of the exact layer too.
				if capture.statusCode == http.StatusOK && capture.body.Len() > 0 && !cacheCtl.NoStore {
					// The per-entry cap is read from the cache rather than
					// assumed here, so the two cannot disagree about what is
					// storable.
					if int64(capture.body.Len()) <= h.PromptCache.MaxEntryBytes() {
						h.PromptCache.Set(key, reqBody.Model, "application/json", http.StatusOK, capture.body.Bytes(), false)
					}
				}
			}()
		}
	}

	modelInfo, err := h.resolveModelForRequest(ctx, prefs, modelName)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Model-based spend budget (#2718): the resolved model's ceiling refuses
	// here, after model resolution and before any dispatch or cache answer
	// carries the request to a provider.
	if h.enforceModelBudget(w, r, ctx, modelInfo, modelName) {
		return
	}
	// Same session-slot lift as the Messages lane: a conversation-bound
	// target pins its opening account even when the client sent no session
	// identity at all. See withConversationSession.
	ctx = withConversationSession(ctx, modelInfo, body)

	// The caller's key may carry a context ceiling below the model's own
	// window. It is applied here, once, so every attempt — single model, combo
	// member, fusion leg — is trimmed by the same rule.
	if limit := keyContextLimit(ctx); limit > 0 {
		modelWindow, modelMaxOutput := modelContextLimits(modelInfo.Provider, modelInfo.Model)
		trimmed, limitErr := applyKeyContextLimit(body, limit, modelWindow, modelMaxOutput)
		if limitErr != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, limitErr.Error())
			return
		}
		body = trimmed
	}

	// One decode of the body serves the capability scan below and the
	// single-model rewrite in handleSingleModel. A stage that rewrites the
	// bytes (the key-context trim above, the legacy-media strip below)
	// invalidates the holder automatically — the next scan or rewrite
	// compares the bytes it is handed against the decoded ones and decodes
	// for itself when they differ.
	ctx = withChatBodyDecode(ctx, body)

	// In-flight budget reservation (#2720): the estimated cost is held
	// against every armed budget dimension before dispatch, so a concurrent
	// request's check sees this request before the ledger settles it.
	releaseBudgetHold, stop := h.reserveBudget(ctx, w, peekChatBodyDecode(ctx, body), modelInfo, modelName)
	if stop {
		return
	}
	if releaseBudgetHold != nil {
		defer releaseBudgetHold()
	}

	var requiredCaps map[string]bool
	if m := peekChatBodyDecode(ctx, body); m != nil {
		requiredCaps = DetectRequiredCapabilitiesMap(m)
	} else {
		requiredCaps = DetectRequiredCapabilities(body)
	}

	if len(modelInfo.ComboModels) > 0 {
		augmented, comboStrategy, injected := h.applyCapacityAdapter(ctx, modelInfo.ComboModels, requiredCaps, modelInfo.Strategy, reqBody.Model, requestKeyID(r))
		// The capacity pool can prepend a capable model from a provider the
		// client excluded, so the augmented list faces the same preference
		// filter the combo's own members already passed.
		filtered, stop := h.enforcePrefs(w, prefs, augmented)
		if stop {
			return
		}
		augmented = filtered
		if modelInfo.Strategy == "fusion" {
			// Upstream hands the fusion panel the combo's own models, never the
			// augmented list: a capacity-adapter model is a serial fallback, and
			// adding one would silently change the panel composition.
			h.handleFusion(ctx, w, body, modelInfo.ComboModels, modelInfo.Strategy, reqBody.Stream, false, reqBody.Model, modelInfo.StickyLimit, modelInfo.JudgeModel)
			return
		}
		// Media from old turns rides in the history even when the current turn
		// is text-only. When no candidate can serve it, strip it rather than
		// let a text-only upstream reject the whole conversation on a block
		// this turn does not need.
		body = h.stripLegacyMediaBytes(body, augmented)
		if h.comboBudgetExhausted(ctx, reqBody.Model) {
			// The combo spent its call ceiling inside this window, so it is
			// withheld rather than reordered: a budget exists to stop the spend
			// behind the combo, not to try a different model next. The first
			// member is served as a plain single-model request, which is the
			// same shape the request would have had without the combo.
			log.Info("combo", "budget ceiling reached, combo withheld", "combo", reqBody.Model)
			h.recordComboBudgetCall(ctx, reqBody.Model)
			h.handleSingleModel(ctx, w, body, h.singleModelFromCombo(ctx, modelInfo, augmented), reqBody.Stream, false)
			return
		}
		h.recordComboBudgetCall(ctx, reqBody.Model)
		h.handleComboFallback(ctx, w, body, augmented, comboStrategy, reqBody.Stream, false, reqBody.Model, modelInfo.StickyLimit, injected...)
		return
	}

	// Single model request: check if capacity adapter should auto-switch (e.g. vision for image inputs)
	targetEntry := reqBody.Model
	if !strings.Contains(targetEntry, "/") && modelInfo != nil && modelInfo.Provider != "" {
		targetEntry = modelInfo.Provider + "/" + modelInfo.Model
	}
	augmented, strat := h.AugmentModelsWithCapacityAdapter(ctx, []string{targetEntry}, requiredCaps, requestKeyID(r))
	// The capacity pool can prepend a capable model from a provider the
	// client excluded, so the augmented list faces the same preference
	// filter the target already passed.
	filtered, stop := h.enforcePrefs(w, prefs, augmented)
	if stop {
		return
	}
	augmented = filtered
	body = h.stripLegacyMediaBytes(body, augmented)
	if len(augmented) > 1 {
		injected := augmented[:len(augmented)-1]
		log.Info("chat", "capacity adapter auto-switch", "target", reqBody.Model, "switched_to", augmented[0], "caps", keysString(requiredCaps))
		h.handleComboFallback(ctx, w, body, augmented, strat, reqBody.Stream, false, reqBody.Model, 0, injected...)
		return
	}

	h.handleSingleModel(ctx, w, body, modelInfo, reqBody.Stream, false)
}

// applyCapacityAdapter augments a combo's model list with the capacity-adapter
// pool and reports the strategy that must govern the resulting list.
//
// The pool exists precisely because none of the combo's own models can serve
// the request (a text-only combo receiving an image, say), so it is prepended
// and must be tried before the combo's own list. Handing the combo's own
// strategy to the augmented list instead used to fold the adapter model into
// the combo's rotation: with strategy round-robin, combo-wombo (whose only
// entry is oc/space-bunny-free, which reports no vision) alternated every turn
// between its own model and ag/gemini-3.8-flash-high, so traffic to a provider
// absent from the combo appeared to leak out of it. An augmented list is
// therefore governed by the adapter's own strategy; the combo's strategy
// applies only when nothing was injected.
func (h *ChatHandler) applyCapacityAdapter(ctx context.Context, comboModels []string, required map[string]bool, comboStrategy, requestedModel, keyID string) ([]string, string, []string) {
	augmented, adapterStrategy := h.AugmentModelsWithCapacityAdapter(ctx, comboModels, required, keyID)
	if len(augmented) == len(comboModels) {
		return augmented, comboStrategy, nil
	}
	log.Info("chat", "capacity adapter auto-switch combo",
		"target", requestedModel,
		"switched_to", augmented[0],
		"caps", keysString(required),
		"comboStrategy", comboStrategy,
		"adapterStrategy", adapterStrategy)
	return augmented, adapterStrategy, augmented[:len(augmented)-len(comboModels)]
}

// handleSingleModel resolves a single ModelInfo and forwards the request upstream.
func (h *ChatHandler) handleSingleModel(ctx context.Context, w http.ResponseWriter, body []byte, modelInfo *ModelInfo, isStream bool, translateResponse bool) {
	cw := newCommittedResponseWriter(w)
	cw.stream = isStream
	cw.responsesClient = translator.IsResponsesClient(ctx)
	// The capability scan's decode rides ctx when nothing rewrote the body
	// since; take it once instead of decoding the MB-class body again. Any
	// rewrite in between (a trim, a media strip, a token saver) leaves the
	// holder stale and this decode runs as before.
	upstreamBody, shared := takeChatBodyDecode(ctx, body)
	if !shared {
		if err := json.Unmarshal(body, &upstreamBody); err != nil {
			handlerutil.WriteJSONError(cw, http.StatusBadRequest, "failed to parse request body")
			return
		}
	}
	// The client's model id is the jailbreak key; rewrite the body to the
	// resolved upstream model first, then inject against the original id.
	requestedModel, _ := upstreamBody["model"].(string)
	upstreamBody["model"] = h.wireModelForNode(modelInfo.Provider, modelInfo.Model)
	repairToolCallIDsInMap(upstreamBody)
	ctx = h.applyJailbreak(ctx, upstreamBody, requestedModel, jailbreakLegIDs(modelInfo.Provider, modelInfo.Model)...)
	upstreamJSON, err := json.Marshal(upstreamBody)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to marshal upstream request")
		return
	}
	// The rewrite's map is the decode of the bytes it just produced, so
	// re-stash it for the outbound filter: on this plain path the filter
	// takes that decode instead of paying a third full-body decode. A stage
	// in between that rewrites the bytes leaves the holder stale, and the
	// filter decodes as before.
	ctx = withChatBodyDecodeMap(ctx, upstreamJSON, upstreamBody)

	result := h.handleAccountFallback(ctx, cw, modelInfo.Provider, modelInfo.Model, modelInfo.ConnectionID, upstreamJSON, isStream, translateResponse, "/v1/chat/completions")
	if result != nil {
		if cw.IsCommitted() {
			log.Error("chat", "upstream error after headers committed", "error", result)
			return
		}
		var ue *upstreamError
		if errors.As(result, &ue) {
			// Forward only Retry-After. ue.Header can also carry the failed
			// upstream response's own framing headers (Content-Length,
			// Transfer-Encoding); copying those makes the reply advertise a
			// body length that does not match what we write, and the client
			// sees the response truncated. Retry-After is the one header a
			// caller needs to know when to come back after a temporary
			// condition, and we set it ourselves. A Kiro throttle states its
			// wait in AWS-style milliseconds, so synthesize the header from
			// that carrier when no standard one was sent.
			if ra := clientRetryAfter(ue); ra != "" {
				cw.Header().Set("Retry-After", ra)
			}
			if cw.stream {
				writeSSEError(cw, ue.StatusCode, ue.Body)
				return
			}
			cw.Header().Set("Content-Type", "application/json")
			cw.WriteHeader(ue.StatusCode)
			_, _ = cw.Write(ue.Body)
			return
		}
		handlerutil.WriteJSONError(cw, http.StatusBadGateway, fmt.Sprintf("upstream error: %v", result))
	}
}

// HandleResponsesCompact marks a Responses request as a compaction and runs it
// down the same pipeline as /v1/responses, matching upstream's route, which
// sets body._compact and reuses handleChat rather than picking another wire
// format. Forcing the body through /v1/chat/completions instead would strip
// the Responses format the client spoke.
func (h *ChatHandler) HandleResponsesCompact(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		middleware.WriteBodyReadError(w, r, err)
		return
	}
	defer r.Body.Close()

	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if m == nil {
		// Valid JSON that is not an object (`null`, `4`, `"x"`, `[]`) decodes
		// into a nil map with a nil error, and the write below used to panic
		// with "assignment to entry in nil map" — chi's Recoverer then answered
		// a bare 500 with no payload. The body is client-controlled and checked
		// nowhere else on this endpoint, so the boundary answers 400 the way
		// the invalid-JSON branch above does.
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	m["_compact"] = true
	body, err = json.Marshal(m)
	if err != nil {
		log.Error("chat", "marshal compact body failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to process request")
		return
	}

	newReq, _ := http.NewRequestWithContext(r.Context(), "POST", responsesEndpoint, bytes.NewReader(body))
	newReq.Header = r.Header
	h.HandleResponses(w, newReq)
}

// HandleOllamaChat handles Ollama-compatible /v1/api/chat endpoint.
// POST /v1/api/chat
func (h *ChatHandler) HandleOllamaChat(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		middleware.WriteBodyReadError(w, r, err)
		return
	}
	defer r.Body.Close()

	// Ollama request format is close to OpenAI — forward to chat completions.
	newReq, _ := http.NewRequestWithContext(r.Context(), "POST", "/v1/chat/completions", bytes.NewReader(body))
	newReq.Header = r.Header
	h.HandleChatCompletions(w, newReq)
}
