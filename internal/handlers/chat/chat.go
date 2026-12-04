package chat

import (
	"9router/proxy/internal/changelogfrag"
	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/jsonfence"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/promptcache"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/semanticcache"
	"9router/proxy/internal/thinking"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/updater"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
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

	ctx := handlerutil.WithSessionID(r.Context(), handlerutil.ExtractSessionID(r))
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
	ctx = executor.WithCodexLiteHeader(ctx, r.Header.Get(executor.CodexResponsesLiteHeader))
	// X-9Router-Token-Saver: off|0|false|bypass opts the whole request out of
	// every token saver; the flag travels on ctx to applyTokenSavers.
	if isTokenSaverBypassValue(r.Header.Get("X-9Router-Token-Saver")) {
		ctx = WithTokenSaverBypass(ctx)
	}
	// Provider-scope limit state travels with the request: what one attempt
	// learns (this provider is full) must steer the next one, and must not
	// outlive the request (docs/provider-limits-plan.md D7).
	ctx = withProviderLimitState(ctx)
	ctx = handlerutil.WithClientAnthropicBeta(ctx, r.Header.Get("anthropic-beta"))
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
		if key, ok := promptcache.HashRequest(reqBody.Model, body, steer); ok {
			if entry, hit := h.PromptCache.Get(key); hit {
				w.Header().Set("Content-Type", entry.ContentType)
				w.Header().Set("X-Cache", "HIT")
				w.Header().Set("X-Prompt-Cache", "exact")
				w.WriteHeader(entry.StatusCode)
				_, _ = w.Write(entry.Body)
				log.Info("chat", "prompt cache hit", "model", reqBody.Model, "bytes", len(entry.Body))
				return
			}
			// Store on the way out. The writer is only armed when the request is
			// hashable, so a miss on an unhashable body never allocates a
			// capture for nothing.
			capture := &cacheCaptureWriter{ResponseWriter: w}
			w = capture
			defer func() {
				if capture.statusCode == http.StatusOK && capture.body.Len() > 0 {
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

	requiredCaps := DetectRequiredCapabilities(body)

	if len(modelInfo.ComboModels) > 0 {
		augmented, comboStrategy, injected := h.applyCapacityAdapter(modelInfo.ComboModels, requiredCaps, modelInfo.Strategy, reqBody.Model, requestKeyID(r))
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
		body = maybeStripLegacyMediaBytes(body, augmented)
		if h.comboBudgetExhausted(reqBody.Model) {
			// The combo spent its call ceiling inside this window, so it is
			// withheld rather than reordered: a budget exists to stop the spend
			// behind the combo, not to try a different model next. The first
			// member is served as a plain single-model request, which is the
			// same shape the request would have had without the combo.
			log.Info("combo", "budget ceiling reached, combo withheld", "combo", reqBody.Model)
			h.recordComboBudgetCall(reqBody.Model)
			h.handleSingleModel(ctx, w, body, h.singleModelFromCombo(ctx, modelInfo, augmented), reqBody.Stream, false)
			return
		}
		h.recordComboBudgetCall(reqBody.Model)
		h.handleComboFallback(ctx, w, body, augmented, comboStrategy, reqBody.Stream, false, reqBody.Model, modelInfo.StickyLimit, injected...)
		return
	}

	// Single model request: check if capacity adapter should auto-switch (e.g. vision for image inputs)
	targetEntry := reqBody.Model
	if !strings.Contains(targetEntry, "/") && modelInfo != nil && modelInfo.Provider != "" {
		targetEntry = modelInfo.Provider + "/" + modelInfo.Model
	}
	augmented, strat := h.AugmentModelsWithCapacityAdapter([]string{targetEntry}, requiredCaps, requestKeyID(r))
	// The capacity pool can prepend a capable model from a provider the
	// client excluded, so the augmented list faces the same preference
	// filter the target already passed.
	filtered, stop := h.enforcePrefs(w, prefs, augmented)
	if stop {
		return
	}
	augmented = filtered
	body = maybeStripLegacyMediaBytes(body, augmented)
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
func (h *ChatHandler) applyCapacityAdapter(comboModels []string, required map[string]bool, comboStrategy, requestedModel, keyID string) ([]string, string, []string) {
	augmented, adapterStrategy := h.AugmentModelsWithCapacityAdapter(comboModels, required, keyID)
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
	var upstreamBody map[string]any
	if err := json.Unmarshal(body, &upstreamBody); err != nil {
		handlerutil.WriteJSONError(cw, http.StatusBadRequest, "failed to parse request body")
		return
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

	result := h.handleAccountFallback(ctx, cw, modelInfo.Provider, modelInfo.Model, modelInfo.ConnectionID, upstreamJSON, isStream, translateResponse, "/v1/chat/completions")
	if result != nil {
		if cw.IsCommitted() {
			log.Error("chat", "upstream error after headers committed", "error", result)
			return
		}
		var ue *upstreamError
		if errors.As(result, &ue) {
			cw.Header().Set("Content-Type", "application/json")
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
			cw.WriteHeader(ue.StatusCode)
			cw.Write(ue.Body)
			return
		}
		handlerutil.WriteJSONError(cw, http.StatusBadGateway, fmt.Sprintf("upstream error: %v", result))
	}
}

// HandleMessages handles POST /v1/messages (Claude format requests).
func (h *ChatHandler) HandleMessages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		log.Error("chat", "read body failed", "error", err)
		middleware.WriteBodyReadError(w, r, err)
		return
	}
	defer r.Body.Close()

	var reqBody struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &reqBody); err != nil {
		log.Error("chat", "parse JSON failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	// Request-level provider preferences, same contract as the chat lane:
	// parsed and stripped before translation so the client-only field never
	// rides the translated body upstream.
	prefs, body := takeProviderPreferences(body)

	// A "(level)" suffix is a request override, not part of the model id: it
	// comes off the name before the name is resolved against the aliases and
	// the combos, and the intent it carries travels on the context.
	modelName, suffixIntent := thinking.ParseSuffix(reqBody.Model)

	if reqBody.Model == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing model")
		return
	}

	// Per-key model policy: 403 before any translation work or connection
	// selection.
	// Same holders as the Chat Completions path: one settings row read, one
	// model resolution, and one jailbreak lookup per request, shared by the
	// access gate below and the dispatcher — installed on the request context
	// so the gate sees them.
	r = r.WithContext(withRequestMemos(r.Context()))
	r = r.WithContext(translator.WithClientFormat(r.Context(), translator.ClientFormatClaude))
	if !h.enforceModelAccess(w, r, modelName) {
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
			if h.CheckStalledToolLoopClaude(w, msgBody.Messages, reqBody.Model, reqBody.Stream) {
				return
			}
		}
	}

	modelInfo, err := h.resolveModelForRequest(r.Context(), prefs, modelName)
	if err != nil {
		log.Error("chat", "resolve model failed", "error", err, "model", reqBody.Model)
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	translateResponse := true
	var workingBody map[string]any
	// A provider whose registry entry declares the Claude Messages format is
	// answered in that format, so a /v1/messages client is forwarded as-is
	// instead of being converted to OpenAI first. Anthropic itself is the
	// historical case; minimax-code serves the same wire on MiniMax's mavis
	// gateway (open-sse/config/providers.js transport.format).
	claudeNative := modelInfo.Provider == "claude" || modelInfo.Provider == "anthropic"
	var providerCfg *providers.ProviderConfig
	if cfg, err := h.getProviderConfigCtx(r.Context(), modelInfo.Provider, nil); err == nil {
		providerCfg = cfg
		if !claudeNative {
			claudeNative = cfg != nil && (cfg.Format == providers.FormatClaude ||
				// A provider with a second, Messages-shaped endpoint serves a
				// /v1/messages caller on it (upstream transports[]), so the
				// body stays Claude instead of being converted to Chat and
				// back. The OpenAI lane declares no such endpoint.
				cfg.ClaudeMessagesURL != "")
		}
	}
	// A multi-lane provider (opencode-zen, kimi, commandcode-goat, …) has no
	// single Format, so the model's own declaration decides: converting this
	// body to OpenAI here would hand a Messages-lane model a shape its endpoint
	// rejects. Same rule tryForwardWithConnection applies below.
	if !claudeNative {
		claudeNative = executor.ServesMessagesEndpoint(modelInfo.Provider, modelInfo.Model)
	}
	if claudeNative {
		translateResponse = false
		body = translator.SanitizeClaudePassthrough(body, translator.ClaudeIntentionalPrefill(body))
		if providerCfg != nil && providerCfg.RequireClaudeToolType {
			body = translator.DefaultClaudeToolType(body)
		}
		body = translator.AnchorClaudeCacheWithTTL(body, h.claudeCacheTTL())
		if err := json.Unmarshal(body, &workingBody); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	} else {
		openaiBody, err := translator.TranslateClaudeToOpenAI(body, modelInfo.Provider, modelInfo.Model)
		if err != nil {
			log.Error("chat", "translate failed", "error", err)
			handlerutil.WriteJSONError(w, http.StatusBadRequest, fmt.Sprintf("translation error: %v", err))
			return
		}
		if err := json.Unmarshal(openaiBody, &workingBody); err != nil {
			log.Error("chat", "parse translated failed", "error", err)
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to parse translated request")
			return
		}
	}
	workingBody["stream"] = reqBody.Stream
	// Translated upstreams only report streaming usage when the request asks
	// for it (stream_options.include_usage), and a Claude client cannot ask —
	// the field does not exist in the Anthropic dialect. Without it the
	// terminal message_delta reports zeros, the client's context meter never
	// moves, and auto-compact never fires. Claude-format upstreams strip the
	// key again (ensureMessagesFor), so combos with mixed member formats stay
	// clean.
	if reqBody.Stream && !claudeNative {
		if _, ok := workingBody["stream_options"]; !ok {
			workingBody["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	ctx := handlerutil.WithSessionID(r.Context(), handlerutil.ExtractSessionID(r))
	// Same one-settings-holder install as the Chat Completions path.
	ctx = withRequestSettingsHolder(ctx)
	// Same end-to-end bound as the Chat Completions path.
	ctx, cancelDeadline := WithTotalRequestDeadline(ctx, h.totalRequestTimeout(ctx))
	defer cancelDeadline()
	// A Messages client's own beta flags have to reach the upstream: the
	// registry list is the gateway's choice of betas, not the caller's. Without
	// this the Chat Completions handler carried them and this one dropped them,
	// so a Claude Code feature behind a beta it asked for was still refused.
	ctx = handlerutil.WithClientAnthropicBeta(ctx, r.Header.Get("anthropic-beta"))
	// X-9Router-Token-Saver: off|0|false|bypass opts the whole request out of
	// every token saver; the flag travels on ctx to applyTokenSavers.
	if isTokenSaverBypassValue(r.Header.Get("X-9Router-Token-Saver")) {
		ctx = WithTokenSaverBypass(ctx)
	}
	ctx = withProviderLimitState(ctx)
	ctx = handlerutil.WithClientAnthropicVersion(ctx, r.Header.Get("anthropic-version"))
	ctx = translator.WithRequestedModel(ctx, stripModelContextMarker(modelName))
	ctx = thinking.WithSuffixIntent(ctx, suffixIntent)
	// The operator's providerThinking overrides are read once here, not once
	// per connection attempt.
	ctx = h.withProviderThinkingModes(ctx)
	// Record the dispatching key so the outbound guardrail tap can resolve the
	// policy scoped to it. A keyless caller leaves it unset and the tap stays
	// inert.
	ctx = withGuardrailKey(ctx, requestKeyID(r))
	// The parsed provider preferences ride ctx so the combo fallback loop
	// can reapply the client's order after the operator's strategy ranked.
	ctx = withProviderPreferences(ctx, prefs)
	// Body-size input estimate for streams whose upstream ignores
	// include_usage: the translator falls back to it in the terminal usage
	// block so the client's meter still moves. Inline base64 media makes the
	// raw byte count meaningless, so those requests go unestimated rather
	// than wildly over.
	if reqBody.Stream && !claudeNative && !bytes.Contains(body, []byte(";base64,")) {
		ctx = translator.WithPromptEstimate(ctx, (len(body)+3)/4)
	}

	// The caller's key may carry a context ceiling below the model's own
	// window. It is applied here, once, so every attempt — single model, combo
	// member, fusion leg — is trimmed by the same rule.
	if limit := keyContextLimit(ctx); limit > 0 {
		modelWindow, modelMaxOutput := modelContextLimits(modelInfo.Provider, modelInfo.Model)
		trimmed, limitErr := applyKeyContextLimitMap(workingBody, limit, modelWindow, modelMaxOutput)
		if limitErr != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, limitErr.Error())
			return
		}
		if trimmed != nil {
			workingBody = trimmed
		}
	}

	requiredCaps := DetectRequiredCapabilities(body)

	if len(modelInfo.ComboModels) > 0 {
		augmented, comboStrategy, injected := h.applyCapacityAdapter(modelInfo.ComboModels, requiredCaps, modelInfo.Strategy, reqBody.Model, requestKeyID(r))
		// The capacity pool can prepend a capable model from a provider the
		// client excluded, so the augmented list faces the same preference
		// filter the combo's own members already passed.
		filtered, stop := h.enforcePrefs(w, prefs, augmented)
		if stop {
			return
		}
		augmented = filtered
		if modelInfo.Strategy == "fusion" {
			bodyJSON, err := json.Marshal(workingBody)
			if err != nil {
				handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to marshal request body")
				return
			}
			h.handleFusion(ctx, w, bodyJSON, modelInfo.ComboModels, modelInfo.Strategy, reqBody.Stream, translateResponse, reqBody.Model, modelInfo.StickyLimit, modelInfo.JudgeModel)
			return
		}
		// Media from old turns rides in the history even when the current turn
		// is text-only. When no candidate can serve it, strip it rather than
		// let a text-only upstream reject the whole conversation on a block
		// this turn does not need.
		if cleaned, changed := maybeStripLegacyMedia(workingBody, augmented); changed {
			workingBody = cleaned
		}
		if h.comboBudgetExhausted(reqBody.Model) {
			// Same admission gate as the Chat Completions path: the combo spent
			// its ceiling, so it is withheld rather than reordered, and the
			// first member serves the turn as a plain single-model request.
			log.Info("combo", "budget ceiling reached, combo withheld", "combo", reqBody.Model)
			h.recordComboBudgetCall(reqBody.Model)
			h.handleMessagesSingleModel(ctx, w, workingBody, h.singleModelFromCombo(ctx, modelInfo, augmented), reqBody.Stream, translateResponse)
			return
		}
		h.recordComboBudgetCall(reqBody.Model)
		h.handleMessagesComboFallback(ctx, w, workingBody, augmented, comboStrategy, reqBody.Stream, reqBody.Model, modelInfo.StickyLimit, injected...)
		return
	}

	// Single model request: check if capacity adapter should auto-switch (e.g. vision for image inputs)
	targetEntry := reqBody.Model
	if !strings.Contains(targetEntry, "/") && modelInfo != nil && modelInfo.Provider != "" {
		targetEntry = modelInfo.Provider + "/" + modelInfo.Model
	}
	augmented, strat := h.AugmentModelsWithCapacityAdapter([]string{targetEntry}, requiredCaps, requestKeyID(r))
	// The capacity pool can prepend a capable model from a provider the
	// client excluded, so the augmented list faces the same preference
	// filter the target already passed.
	filtered, stop := h.enforcePrefs(w, prefs, augmented)
	if stop {
		return
	}
	augmented = filtered
	if cleaned, changed := maybeStripLegacyMedia(workingBody, augmented); changed {
		workingBody = cleaned
	}
	if len(augmented) > 1 {
		injected := augmented[:len(augmented)-1]
		log.Info("chat", "capacity adapter auto-switch messages", "target", reqBody.Model, "switched_to", augmented[0], "caps", keysString(requiredCaps))
		h.handleMessagesComboFallback(ctx, w, workingBody, augmented, strat, reqBody.Stream, reqBody.Model, 0, injected...)
		return
	}

	h.handleMessagesSingleModel(ctx, w, workingBody, modelInfo, reqBody.Stream, translateResponse)
}

// handleMessagesSingleModel forwards a translated Claude request for a single model.
func (h *ChatHandler) handleMessagesSingleModel(ctx context.Context, w http.ResponseWriter, translatedReq map[string]any, modelInfo *ModelInfo, isStream bool, translateResponse bool) {
	cw := newCommittedResponseWriter(w)
	// The client's model id is the jailbreak key; rewrite the body to the
	// resolved upstream model first, then inject against the original id.
	requestedModel, _ := translatedReq["model"].(string)
	translatedReq["model"] = h.wireModelForNode(modelInfo.Provider, modelInfo.Model)
	ctx = h.applyJailbreak(ctx, translatedReq, requestedModel, jailbreakLegIDs(modelInfo.Provider, modelInfo.Model)...)
	finalBody, err := json.Marshal(translatedReq)
	if err != nil {
		handlerutil.WriteJSONError(cw, http.StatusInternalServerError, "failed to marshal translated request")
		return
	}

	result := h.handleAccountFallback(ctx, cw, modelInfo.Provider, modelInfo.Model, modelInfo.ConnectionID, finalBody, isStream, translateResponse, "/v1/v1/messages")
	if result != nil {
		if cw.IsCommitted() {
			log.Error("chat", "upstream error after headers committed", "error", result)
			return
		}
		var ue *upstreamError
		if errors.As(result, &ue) {
			cw.Header().Set("Content-Type", "application/json")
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
			cw.WriteHeader(ue.StatusCode)
			cw.Write(ue.Body)
			return
		}
		handlerutil.WriteJSONError(cw, http.StatusBadGateway, fmt.Sprintf("upstream error: %v", result))
	}
}

// HandleHealth responds with a simple health check status.
func (h *ChatHandler) HandleHealth(w http.ResponseWriter, r *http.Request) {
	handlerutil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// HandleVersion responds with the proxy version details and update status.
func (h *ChatHandler) HandleVersion(w http.ResponseWriter, r *http.Request) {
	info := updater.GetCachedInfo()
	handlerutil.WriteJSON(w, http.StatusOK, info)
}

// HandleVersionStatus responds with the full updater engine status and auto-update configuration.
func (h *ChatHandler) HandleVersionStatus(w http.ResponseWriter, r *http.Request) {
	status := updater.GetStatus()
	handlerutil.WriteJSON(w, http.StatusOK, status)
}

// HandleChangelog serves the changelog the dashboard renders: the released
// CHANGELOG.md plus the pending per-PR fragments in .changes/, so work merged
// but not yet released is still visible. See internal/changelogfrag for why
// entries live in fragments rather than at the top of CHANGELOG.md.
//
// Each candidate directory is tried in turn because the binary runs from the
// repository root in a dev checkout but from its own directory once installed;
// the remote copy stays the last resort for a packaged build that ships neither.
func (h *ChatHandler) HandleChangelog(w http.ResponseWriter, r *http.Request) {
	for _, dir := range changelogDirs() {
		result := changelogfrag.Assemble(dir)
		if result.Err == nil && result.Markdown != "" {
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(result.Markdown))
			return
		}
	}

	urls := []string{
		"https://raw.githubusercontent.com/luqman-v1/9router-go/main/CHANGELOG.md",
		"https://raw.githubusercontent.com/decolua/9router/refs/heads/master/CHANGELOG.md",
	}
	client := &http.Client{Timeout: 5 * time.Second}
	for _, u := range urls {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			data, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr == nil && len(data) > 0 {
				w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
				return
			}
		} else if resp != nil {
			_ = resp.Body.Close()
		}
	}

	handlerutil.WriteJSONError(w, http.StatusNotFound, "changelog not found")
}

// changelogDirs lists the directories that may hold CHANGELOG.md and .changes/,
// nearest first. It stays relative to the working directory rather than
// resolving from the executable path, which is what lets a dev run started
// from a subdirectory find the repository root.
func changelogDirs() []string {
	return []string{".", "..", "../.."}
}

// HandleToggleAutoUpdate enables or disables automatic updates in settings and runtime.
func (h *ChatHandler) HandleToggleAutoUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.UnmarshalRead(r.Body, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	updater.SetAutoUpdate(body.Enabled)
	if h.Repo != nil {
		if err := h.Repo.SetAutoUpdate(body.Enabled); err != nil {
			log.Warn("chat", "persist auto-update setting failed", "error", err)
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success":           true,
		"autoUpdateEnabled": body.Enabled,
	})
}

// HandleCheckUpdate fetches fresh update info from remote release server.
func (h *ChatHandler) HandleCheckUpdate(w http.ResponseWriter, r *http.Request) {
	info, err := updater.CheckUpdate(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, fmt.Sprintf("check update failed: %v", err))
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, info)
}

// HandleTriggerUpdate performs immediate self-updating if an update is available and restarts gracefully.
func (h *ChatHandler) HandleTriggerUpdate(w http.ResponseWriter, r *http.Request) {
	info, err := updater.CheckUpdate(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, fmt.Sprintf("check update failed: %v", err))
		return
	}
	if !info.HasUpdate {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"status":  "up_to_date",
			"message": "9router-go is already on the latest version",
			"version": info.CurrentVersion,
		})
		return
	}
	if err := updater.PerformSelfUpdate(info.DownloadURL, info.SHA256); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, fmt.Sprintf("self-update failed: %v", err))
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":  "updated",
		"message": "Update installed successfully. Process is restarting...",
		"version": info.LatestVersion,
	})

	// Schedule process restart shortly after HTTP response is flushed
	go func() {
		time.Sleep(1 * time.Second)
		updater.RestartSelf()
	}()
}

// modelsListModeFromQuery reads the listing scope from the request. Absent
// params keep the upstream default (modeListAll) so existing clients are
// unaffected: `?connected=1` narrows to usable providers, `?all=1` forces the
// full catalog.
func modelsListModeFromQuery(r *http.Request) ModelsListMode {
	q := r.URL.Query()
	if queryFlagEnabled(q.Get("connected")) {
		return modeListConnected
	}
	if queryFlagEnabled(q.Get("all")) {
		return modeListCatalog
	}
	return modeListAll
}

// queryFlagEnabled treats an explicit "1"/"true" as on, matching the loose
// boolean parsing the rest of the dashboard API uses. An absent value is off,
// so `?all` alone (no value) also reads as false and the default applies.
func queryFlagEnabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// HandleModels responds with the list of available model identifiers.
//
// Scope is controlled by query parameters:
//   - default        upstream behaviour: full static catalog on a fresh
//     install, connection-scoped once connections exist
//   - ?connected=1   only providers with an active connection, plus registry
//     noAuth providers — the set a client can actually call
//   - ?all=1         always the full static catalog, connections ignored
//
// The response always carries `mode` and `connections` so a caller can tell a
// candidate catalog from a usable model list.
func (h *ChatHandler) HandleModels(w http.ResponseWriter, r *http.Request) {
	mode := modelsListModeFromQuery(r)
	result := h.buildModelsListResult(r.Context(), mode)
	visible, err := h.filterModelsByAccess(requestKey(r), result.Models)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	modelsJSON, err := json.Marshal(visible)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode models")
		return
	}
	handlerutil.WriteModelsList(w, http.StatusOK, map[string]any{
		"object":      "list",
		"mode":        result.Mode,
		"connections": result.Connections,
	}, modelsJSON)
}

// HandleModelsInfo returns metadata for a specific model.
// GET /v1/models/info?id={modelId}
func (h *ChatHandler) HandleModelsInfo(w http.ResponseWriter, r *http.Request) {
	modelID := r.URL.Query().Get("id")
	if modelID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing id query parameter")
		return
	}

	// Per-key policy: a key that cannot dispatch the model gets no metadata
	// for it either, so /v1/models/info cannot be used to probe the catalog.
	if err := h.checkModelAccess(requestKey(r), modelID); err != nil {
		writeModelAccessError(w, err)
		return
	}

	modelInfo, err := h.resolveModel(r.Context(), modelID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, fmt.Sprintf("model not found: %s", modelID))
		return
	}

	ctxLen, maxOut := h.declaredTokenLimitsFor(modelInfo.Provider, modelID)
	if ctxLen == 0 || maxOut == 0 {
		// Same chain `capabilities` is built from in /v1/models, so the two
		// endpoints agree (per-model caps → catalog → substring table).
		caps := providers.GetCapabilitiesDetailForModel(modelInfo.Provider, modelID)
		if ctxLen == 0 {
			ctxLen = caps.ContextWindow
		}
		if maxOut == 0 {
			maxOut = caps.MaxOutput
		}
		ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, modelID)
	}

	info := map[string]any{
		"id":                    modelID,
		"object":                "model",
		"owned_by":              modelInfo.Provider,
		"endpoint":              "/v1/chat/completions",
		"context_length":        ctxLen,
		"context_window":        ctxLen,
		"max_completion_tokens": maxOut,
		"max_input_tokens":      ctxLen - maxOut,
		"max_output_tokens":     maxOut,
	}
	if len(modelInfo.ComboModels) > 0 {
		info["combo"] = true
		info["strategy"] = modelInfo.Strategy
		info["models"] = modelInfo.ComboModels
	}

	handlerutil.WriteJSON(w, http.StatusOK, info)
}

// HandleModelsByKind returns models filtered by service kind.
// GET /v1/models/{kind}
func (h *ChatHandler) HandleModelsByKind(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing kind")
		return
	}

	var data []map[string]any
	now := time.Now().Unix()

	// A web provider is the search/fetch lane itself, so upstream publishes one
	// entry per lane — `<alias>/search` when the provider has a searchConfig and
	// `<alias>/fetch` when it has a fetchConfig (src/app/api/v1/models/route.js
	// :612-631). Answering `match = false` for the whole kind left the listing
	// empty and every web client without a model to call.
	if kind == "web" {
		for id, cfg := range providers.KnownProviders {
			alias := providers.GetProviderAlias(id)
			if cfg.SearchURL != "" {
				data = append(data, map[string]any{
					"id":       alias + "/search",
					"object":   "model",
					"kind":     "webSearch",
					"owned_by": alias,
					"endpoint": "/v1/search",
					"created":  now,
				})
			}
			if cfg.FetchURL != "" {
				data = append(data, map[string]any{
					"id":       alias + "/fetch",
					"object":   "model",
					"kind":     "webFetch",
					"owned_by": alias,
					"endpoint": "/v1/web/fetch",
					"created":  now,
				})
			}
		}
		sort.Slice(data, func(i, j int) bool {
			return data[i]["id"].(string) < data[j]["id"].(string)
		})
	} else {
		for id, cfg := range providers.KnownProviders {
			var match bool
			switch kind {
			case "image":
				match = cfg.ImageURL != ""
			case "tts":
				match = cfg.TTSURL != ""
			case "stt":
				match = cfg.STTURL != ""
			case "systemone":
				match = cfg.SystemoneURL != ""
			case "embedding":
				match = strings.Contains(cfg.BaseURL, "/embeddings")
			case "rerank":
				// Rerank shares the provider's OpenAI-compatible base, so the
				// lane is derived rather than declared: a provider that serves
				// embeddings serves rerank on the same host. Matching on the
				// embeddings marker keeps the listing honest without a second
				// registry column nothing else reads.
				match = strings.Contains(cfg.BaseURL, "/embeddings")
			case "image-to-text":
				match = true
			}
			if !match {
				continue
			}
			// For image generation the provider name alone is not a usable id:
			// the generation endpoint resolves "{provider}/{model}" and rejects
			// a bare alias ("could not resolve model: xai"). List the provider's
			// actual image models, so discovery output can be fed straight back
			// into POST /v1/images/generations.
			if kind == "image" {
				if imageModels := providers.ImageModelsForProvider(id); len(imageModels) > 0 {
					for _, modelID := range imageModels {
						data = append(data, map[string]any{
							"id":       id + "/" + modelID,
							"object":   "model",
							"kind":     kind,
							"owned_by": id,
							"endpoint": kindEndpoint(kind),
							"created":  now,
						})
					}
					continue
				}
				// An ImageURL with no recognisable catalog entry (a relay, a
				// user-defined node) still needs an addressable id.
				data = append(data, map[string]any{
					"id":       id + "/" + providers.DefaultImageModel(id),
					"object":   "model",
					"kind":     kind,
					"owned_by": id,
					"endpoint": kindEndpoint(kind),
					"created":  now,
				})
				continue
			}
			data = append(data, map[string]any{
				"id":       id,
				"object":   "model",
				"kind":     kind,
				"owned_by": id,
				"endpoint": kindEndpoint(kind),
				"created":  now,
			})
		}
	}

	// Per-key policy applies to the kind listing too — it is the same
	// catalogue under a different filter, so it goes through the same filter.
	visible, err := h.filterModelsByAccess(requestKey(r), kindEntriesAsModelInfo(data))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	data = kindEntriesFromModelInfo(visible, kind, now)

	if data == nil {
		data = []map[string]any{}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

// HandleModelLookup handles GET /v1/models/* catch-all for both kind filtering and provider/model lookup.
// Port of Next.js src/app/api/v1/models/[...model]/route.js (#3588).
// - GET /v1/models/{kind} -> list filtered by capability (image, tts, stt, embedding, image-to-text, web)
// - GET /v1/models/{provider}/{model} -> single model lookup (e.g. cc/claude-sonnet-5)
func (h *ChatHandler) HandleModelLookup(w http.ResponseWriter, r *http.Request) {
	// Extract suffix after /models
	path := r.URL.Path
	idx := strings.Index(path, "/models")
	if idx == -1 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid path")
		return
	}
	suffix := strings.TrimPrefix(path[idx+len("/models"):], "/")
	// Handle wildcard "*" when no suffix (chi may pass "*")
	if suffix == "*" || suffix == "" {
		suffix = r.PathValue("*")
		if suffix == "" {
			suffix = r.PathValue("kind")
		}
	}
	// Fallback to chi wildcard or kind param
	if suffix == "" {
		if v := r.PathValue("*"); v != "" {
			suffix = v
		} else if v := r.PathValue("kind"); v != "" {
			suffix = v
		}
	}
	suffix = strings.Trim(suffix, "/")
	if decoded, err := url.PathUnescape(suffix); err == nil {
		suffix = decoded
	}
	// Normalize: handle encoded slash in single segment e.g. "cc%2Fclaude-sonnet-5"
	suffix = strings.TrimSpace(suffix)
	if suffix == "" {
		h.HandleModels(w, r)
		return
	}

	// Known kind slugs
	kindSlugMap := map[string]bool{
		"image":         true,
		"tts":           true,
		"stt":           true,
		"embedding":     true,
		"image-to-text": true,
		"web":           true,
	}
	// If suffix is a known kind without slash, delegate to kind handling
	if kindSlugMap[suffix] && !strings.Contains(suffix, "/") {
		// Reuse HandleModelsByKind logic by setting path value
		r.SetPathValue("kind", suffix)
		h.HandleModelsByKind(w, r)
		return
	}

	// Per-key policy before the lookup, so a denied model answers 403 instead
	// of the 404 the client could not act on.
	if err := h.checkModelAccess(requestKey(r), suffix); err != nil {
		writeModelAccessError(w, err)
		return
	}
	// Otherwise treat as provider/model ID lookup.
	if m, ok := h.findModelForLookup(r.Context(), suffix); ok {
		handlerutil.WriteJSON(w, http.StatusOK, m)
		return
	}
	// Also try without provider prefix? No, must be exact.

	handlerutil.WriteJSON(w, http.StatusNotFound, map[string]any{
		"error": map[string]any{
			"message": fmt.Sprintf("The model '%s' does not exist or you do not have access to it.", suffix),
			"type":    "invalid_request_error",
			"code":    "model_not_found",
		},
	})
}

// findModelForLookup resolves a provider/model id against the default list,
// then against the connected-mode list.
//
// The default list is connection-scoped as soon as any connection row exists,
// so a registry noAuth model that /v1/models?connected=1 advertises would 404
// here — the listing endpoint and the lookup endpoint would disagree about
// whether the same model exists. Falling back keeps this route additive in both
// directions: on a fresh install the default list is the full catalog, which
// already contains everything connected mode offers, and on a configured
// install connected mode is the superset. Replacing the lookup outright with
// connected mode would instead make a fresh install stricter, turning the
// credentialed-provider lookups that resolve today into 404s.
func (h *ChatHandler) findModelForLookup(ctx context.Context, modelID string) (ModelInfoObject, bool) {
	if m, ok := findModelByID(h.buildModelsList(ctx), modelID); ok {
		return m, true
	}
	return findModelByID(h.buildModelsListResult(ctx, modeListConnected).Models, modelID)
}

// findModelByID scans the published list for an exact provider/model id.
func findModelByID(data []ModelInfoObject, modelID string) (ModelInfoObject, bool) {
	for _, m := range data {
		if m.ID == modelID {
			return m, true
		}
	}
	return ModelInfoObject{}, false
}

// HandleAudioVoices lists available TTS voices for a provider.
// GET /v1/audio/voices?provider={alias}
func (h *ChatHandler) HandleAudioVoices(w http.ResponseWriter, r *http.Request) {
	provider := r.URL.Query().Get("provider")
	if provider == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider query parameter")
		return
	}

	p := resolveProviderAlias(provider)
	cfg, ok := providers.KnownProviders[p]
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusNotFound, fmt.Sprintf("unknown provider: %s", provider))
		return
	}

	voicesURL := cfg.VoicesURL
	if voicesURL == "" && cfg.TTSURL != "" {
		voicesURL = strings.TrimSuffix(cfg.TTSURL, "/text-to-speech") + "/voices"
	}
	if voicesURL == "" {
		handlerutil.WriteJSONError(w, http.StatusNotFound, fmt.Sprintf("no voices endpoint for provider: %s", provider))
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), "GET", voicesURL, nil)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create request: %v", err))
		return
	}
	if cfg.AuthHeader != "" && cfg.DefaultAPIKey != "" {
		handlerutil.SetAuthHeader(req, cfg.DefaultAPIKey, cfg.AuthHeader, cfg.AuthScheme)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, fmt.Sprintf("upstream error: %v", err))
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

// HandleCountTokens estimates Anthropic-format token count.
// POST /v1/messages/count_tokens
func (h *ChatHandler) HandleCountTokens(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		middleware.WriteBodyReadError(w, r, err)
		return
	}
	defer r.Body.Close()

	inputTokens := estimateAnthropicTokens(body)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"input_tokens": inputTokens,
	})
}

// EstimateAnthropicTokens estimates input token count from Claude-format body.
func EstimateAnthropicTokens(body []byte) int {
	return estimateAnthropicTokens(body)
}

// estimateAnthropicTokens estimates input token count from Claude-format body.
// Matches JS estimateAnthropicInputTokens in count_tokens/route.js.
func estimateAnthropicTokens(body []byte) int {
	var msg struct {
		System any   `json:"system"`
		Tools  []any `json:"tools"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		return 0
	}

	var totalChars int
	if sysStr, ok := msg.System.(string); ok {
		totalChars += len(sysStr)
	} else if sysArr, ok := msg.System.([]any); ok {
		for _, item := range sysArr {
			totalChars += countValueChars(item)
		}
	}

	var req struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err == nil {
		for _, m := range req.Messages {
			totalChars += messageContentChars(m.Content)
		}
	}

	var toolsReq struct {
		Tools []any `json:"tools"`
	}
	if err := json.Unmarshal(body, &toolsReq); err == nil {
		for _, t := range toolsReq.Tools {
			totalChars += countValueChars(t)
		}
	}

	if totalChars == 0 {
		totalChars = len(body)
	}
	return (totalChars + 3) / 4
}

// CountValueChars counts text characters in a generic JSON value.
func CountValueChars(v any) int {
	return countValueChars(v)
}

func countValueChars(v any) int {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case string:
		return len(val)
	case []byte:
		return len(val)
	case float64:
		return len(fmt.Sprintf("%v", val))
	case bool:
		if val {
			return 4
		}
		return 5
	case []any:
		n := 0
		for _, item := range val {
			n += countValueChars(item)
		}
		return n
	case map[string]any:
		n := 0
		for k, item := range val {
			n += len(k) + countValueChars(item)
		}
		return n
	}
	return 0
}

func messageContentChars(content any) int {
	if content == nil {
		return 0
	}
	switch c := content.(type) {
	case string:
		return len(c)
	case []any:
		n := 0
		for _, block := range c {
			n += contentBlockChars(block)
		}
		return n
	}
	return countValueChars(content)
}

// MessageContentChars counts characters in a message content field.
func MessageContentChars(msg any) int {
	return messageContentChars(msg)
}

// ContentBlockChars counts characters in a single content block.
func ContentBlockChars(block any) int {
	return contentBlockChars(block)
}

func contentBlockChars(block any) int {
	if block == nil {
		return 0
	}
	m, ok := block.(map[string]any)
	if !ok {
		return countValueChars(block)
	}
	switch m["type"] {
	case "text":
		return countValueChars(m["text"])
	case "tool_use":
		return countValueChars(m["name"]) + countValueChars(m["input"])
	case "tool_result":
		return countValueChars(m["content"])
	case "thinking":
		return countValueChars(m["thinking"])
	default:
		return countValueChars(block)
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
