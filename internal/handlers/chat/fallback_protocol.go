package chat

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"strings"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
)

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

// claudeSessionIDFromBody reads the session id the cloak wrote into
// metadata.user_id, so it can be echoed in x-claude-code-session-id.
// claudeBetaBody parses the outbound body for the per-request beta assembly.
// A nil map reads as "no body signals": the assembly then carries the
// model-derived profile alone, which is the safe default.
func claudeBetaBody(body []byte) map[string]any {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return nil
	}
	return req
}

func claudeSessionIDFromBody(body []byte) string {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}
	meta, _ := req["metadata"].(map[string]any)
	if meta == nil {
		return ""
	}
	// LiteLLM's metadata.session_id (#2721): a client-named session id rides
	// the same metadata object the Claude Code user_id does, and this one
	// decode serves both. An explicit session_id wins over the parsed
	// user_id shape.
	if sid, _ := meta["session_id"].(string); sid != "" {
		return sid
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
	case "opencode", "opencode-zen", "opencode-go", "opencode-acp":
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

// isConversationOwnedRefusal reports whether a failure says the CONVERSATION was
// opened by another account. Like the OpenCode free-tier refusal it is not a
// verdict on the credential: the account still serves any other conversation,
// so the failover loops exclude it for the rest of the pass and write no lock.
// The shapes and the status are the provider's own (providers.FreePi…).
func isConversationOwnedRefusal(ue *upstreamError) bool {
	return ue != nil && providers.FreePiIsConversationOwnershipRefusal(ue.StatusCode, ue.Body)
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
