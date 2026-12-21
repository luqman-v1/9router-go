package chat

// The Anthropic Messages lane: POST /v1/messages, the wire the Claude
// clients speak. It resolves the model, keeps the body in Claude format when
// the upstream can answer in it, and hands the turn to the combo fallback or
// the single-model forwarder.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/executor"
	"9router/proxy/internal/thinking"
	"9router/proxy/internal/translator"
)

// HandleMessages handles POST /v1/messages (Claude format requests).
func (h *ChatHandler) HandleMessages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		log.Error("chat", "read body failed", "error", err)
		middleware.WriteBodyReadError(w, r, err)
		return
	}
	defer func() { _ = r.Body.Close() }()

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
	// Opt-in prompt templates (issue #2706), same seam as the chat lane: the
	// expansion runs before translation so a template:// string content never
	// reaches an upstream.
	expanded, ok := h.expandChatTemplatesOr400(w, body)
	if !ok {
		return
	}
	body = expanded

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

	// Per-key model policy: 403 before any translation work or connection
	// selection.
	// Same holders as the Chat Completions path: one settings row read, one
	// model resolution, and one jailbreak lookup per request, shared by the
	// access gate below and the dispatcher — installed on the request context
	// so the gate sees them.
	r = r.WithContext(withRequestMemos(r.Context()))
	// The caller's wire format is stamped on the context so the forward path
	// can apply Claude-only rewrites (the MCP web-tool dedup) to a body that a
	// later combo member may have left in another shape.
	r = r.WithContext(translator.WithClientFormat(r.Context(), translator.ClientFormatClaude))
	if !h.enforceModelAccess(w, r, modelName) {
		return
	}
	// A Claude Code compaction turn may name a separate compact model. Both
	// models face the access gate before any dispatch: the request's own
	// model passed above, its override here, so a restricted key cannot
	// reach a model through the compaction lane it may not call directly.
	// The header is private to the gateway, including on normal turns, so it
	// comes off the request before anything downstream can read it. The
	// outbound request builds its headers from the provider config and the
	// context, never from this map, so the strip is the only guard needed.
	compactModel := claudeCompactModel(r)
	r.Header.Del(claudeCompactHeader)
	if compactModel != "" {
		if !h.enforceModelAccess(w, r, compactModel) {
			return
		}
		// The context marker is the client's annotation of its own request,
		// not part of the compact model's id (upstream strips it there too).
		compactModel = stripModelContextMarker(compactModel)
		log.Info("chat", "claude compaction turn routed to the compact model", "requested", reqBody.Model, "compact", compactModel)
		modelName = compactModel
		reqBody.Model = compactModel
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
	// Model-based spend budget (#2718): the resolved model's ceiling refuses
	// here, after model resolution and before any dispatch.
	if h.enforceModelBudget(w, r, r.Context(), modelInfo, modelName) {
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
		body = translator.SanitizeClaudePassthroughFor(body, translator.ClaudeIntentionalPrefill(body), modelInfo.Provider, modelInfo.Model)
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
	sessionID := handlerutil.ExtractSessionID(r)
	if sessionID == "" {
		// Claude Code carries its session in metadata.user_id, not a header.
		// Without it the account affinity never binds and a conversation
		// bound upstream (free-pi) lands on a different account next turn.
		sessionID = claudeSessionIDFromBody(body)
	}
	ctx := handlerutil.WithSessionID(r.Context(), sessionID)
	// #2712: the run tag rides the same context the session id does, so the
	// usage bundle below persists it with the request's row.
	ctx = handlerutil.WithRunTag(ctx, r.Header.Get(handlerutil.RunTagHeader))
	// No header or metadata session: a conversation-bound target (free-pi)
	// still needs its opening account pinned, so the body's own stable
	// conversation identity takes the session slot. See withConversationSession.
	ctx = withConversationSession(ctx, modelInfo, body)
	// Same one-settings-holder install as the Chat Completions path.
	ctx = withRequestSettingsHolder(ctx)
	// Same end-to-end bound as the Chat Completions path.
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
	// A Messages client's own beta flags have to reach the upstream: the
	// registry list is the gateway's choice of betas, not the caller's. Without
	// this the Chat Completions handler carried them and this one dropped them,
	// so a Claude Code feature behind a beta it asked for was still refused.
	ctx = handlerutil.WithClientAnthropicBeta(ctx, r.Header.Get("anthropic-beta"))
	// The Claude OAuth fingerprint reads the caller's UA/X-App/beta and, for a
	// native Claude Code client, its per-request ids.
	ctx = handlerutil.WithClientFingerprintHeaders(ctx, r.Header)
	// X-9Router-Token-Saver: off|0|false|bypass opts the whole request out of
	// every token saver; the flag travels on ctx to applyTokenSavers.
	if isTokenSaverBypassValue(r.Header.Get("X-9Router-Token-Saver")) {
		ctx = WithTokenSaverBypass(ctx)
	}
	// Same per-request log-omission headers as the chat lane (#2691).
	ctx = withLogOmission(ctx, r)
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
	// Request-level routing tags (issue #2677): metadata.tags narrows the
	// connection pool; they ride ctx like the provider steer.
	ctx = withRoutingTags(ctx, resolveRequestRoutingTags(body))
	// Tag-based spend budgets (#2716): a tag whose ceiling is spent refuses
	// here, before any dispatch.
	if h.enforceTagBudget(w, r, ctx) {
		return
	}
	// Per-session budget and iteration caps (#2721): the same ceilings on the
	// Messages lane, whose runaway loops are Claude Code agent sessions.
	if h.enforceSessionCaps(w, r, ctx) {
		return
	}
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

	// In-flight budget reservation (#2720): same hold the Chat Completions
	// lane takes, against the working body the trim already shaped.
	releaseBudgetHold, stop := h.reserveBudget(ctx, w, workingBody, modelInfo, modelName)
	if stop {
		return
	}
	if releaseBudgetHold != nil {
		defer releaseBudgetHold()
	}

	requiredCaps := DetectRequiredCapabilities(body)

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
		if cleaned, changed := h.stripLegacyMedia(workingBody, augmented); changed {
			workingBody = cleaned
		}
		if h.comboBudgetExhausted(ctx, reqBody.Model) {
			// Same admission gate as the Chat Completions path: the combo spent
			// its ceiling, so it is withheld rather than reordered, and the
			// first member serves the turn as a plain single-model request.
			log.Info("combo", "budget ceiling reached, combo withheld", "combo", reqBody.Model)
			h.recordComboBudgetCall(ctx, reqBody.Model)
			h.handleMessagesSingleModel(ctx, w, workingBody, h.singleModelFromCombo(ctx, modelInfo, augmented), reqBody.Stream, translateResponse)
			return
		}
		h.recordComboBudgetCall(ctx, reqBody.Model)
		h.handleMessagesComboFallback(ctx, w, workingBody, augmented, comboStrategy, reqBody.Stream, reqBody.Model, modelInfo.StickyLimit, injected...)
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
	if cleaned, changed := h.stripLegacyMedia(workingBody, augmented); changed {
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
	cw.stream = isStream
	cw.responsesClient = translator.IsResponsesClient(ctx)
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
