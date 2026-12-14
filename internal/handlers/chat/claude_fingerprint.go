package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/providers"
)

// Claude OAuth fingerprint — port of the request-shaping half of upstream
// decolua/9router 85e9243f ("fix(claude): align OAuth fingerprint and request
// shaping with the CLI"). Where the old code sent one static beta superset and
// a stable-from-key billing header, the CLI presents a per-request profile:
// betas assembled from the model and body, a build hash sampled from the first
// user message, a cch signed over the final body, and a connection-bound
// account identity.

// claudeEntrypoint is the entrypoint the gateway presents on every Claude
// OAuth request (UA + billing header). Upstream CLAUDE_CODE_ENTRYPOINT.
const claudeEntrypoint = "cli"

const (
	// claudeBillingPrefix begins every billing text block.
	claudeBillingPrefix = "x-anthropic-billing-header:"
	// claudeFingerprintSalt is Claude Code's build fingerprint salt; the three
	// sampled UTF-16 units are positions 4, 7 and 20 of the first user text.
	claudeFingerprintSalt = "59cf53e54c78"
	// claudeCchSeed is the xxHash64 seed the CLI uses for the conversation
	// content hash.
	claudeCchSeed = 0x4D659218E32A3268
	// claudeCchPlaceholder signs the billing block before the final body is
	// known; signClaudeBilling replaces it with the computed value.
	claudeCchPlaceholder = "00000"
	// maxClaudeRateLimitWindowMs caps a unified-window reset at 7d + 1h.
	maxClaudeRateLimitWindowMs = (7*24*60*60 + 60*60) * 1000
)

// claudeFingerprintPositions are the character positions sampled from the
// first user message text for the build hash.
var claudeFingerprintPositions = []int{4, 7, 20}

// claudeRequestForwardHeaders are the per-request ids a native Claude Code
// client attaches. Device identity (UA, Stainless versions) is never
// forwarded: one OAuth account always presents the gateway fingerprint.
var claudeRequestForwardHeaders = []string{
	"x-client-request-id",
	"x-claude-code-agent-id",
	"x-claude-code-parent-agent-id",
}

// Anthropic beta flags the CLI profile assembles from (upstream
// ANTHROPIC_BETA_* in open-sse/utils/claudeCloaking.js).
const (
	betaClaudeCode               = "claude-code-20250219"
	betaOAuth                    = "oauth-2025-04-20"
	betaContext1M                = "context-1m-2025-08-07"
	betaInterleavedThinking      = "interleaved-thinking-2025-05-14"
	betaRedactThinking           = providers.AnthropicBetaRedactThinking
	betaThinkingTokenCount       = "thinking-token-count-2026-05-13"
	betaContextManagement        = "context-management-2025-06-27"
	betaMidConversationSystem    = "mid-conversation-system-2026-04-07"
	betaMidConversationOutputCfg = "mid-conversation-output-config-2026-07-01"
	betaPerTurnControl           = "per-turn-control-2026-07-01"
	betaTiming                   = "timing-2026-09-09"
	betaMidConversationTools     = "mid-conversation-tool-changes-2026-07-01"
	betaInlineTools              = "inline-tools-2026-09-15"
	betaMidConversationClearAt   = "mid-conversation-system-clear-at-2026-08-21"
	betaDangerousToolUse         = "dangerous-tool-use-2026-09-03"
	betaAdvisorTool              = "advisor-tool-2026-03-01"
	betaAdvancedToolUse          = "advanced-tool-use-2025-11-20"
	betaEffort                   = "effort-2025-11-24"
	betaServerSideFallback       = "server-side-fallback-2026-06-01"
	betaFallbackCredit           = "fallback-credit-2026-06-01"
	betaStructuredOutputs        = "structured-outputs-2025-12-15"
	betaThinkingDisplayUpdates   = "thinking-display-updates-2026-08-18"
	betaThinkingBinding          = "thinking-binding-controls-2026-08-01"
	betaThinkingResumption       = "thinking-resumption-2026-07-17"
	betaExtendedCacheTTL         = "extended-cache-ttl-2025-04-11"
	betaPromptCachingEvict       = "prompt-caching-evict-2026-05-12"
	betaCacheDiagnosis           = "cache-diagnosis-2026-04-07"
	betaFastMode                 = "fast-mode-2026-02-01"
	betaAFKMode                  = "afk-mode-2026-01-31"
)

// claudeNativeEntrypoints are the entrypoints the real Claude Code family
// presents in its UA (upstream CLAUDE_NATIVE_ENTRYPOINTS).
var claudeNativeEntrypoints = map[string]bool{
	"cli": true, "sdk-cli": true, "sdk-ts": true, "claude-vscode": true,
}

var (
	claudeUserAgentEntrypointRE = regexp.MustCompile(`(?i)claude-cli/\d+\.\d+\.\d+\s+\(external,\s*([^,)]+)`)
	claudeUUIDRE                = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	claudeCchRE                 = regexp.MustCompile(`\bcch=[0-9a-f]{5};`)
	claudeHeavyAgentModelRE     = regexp.MustCompile(`^claude-(opus|sonnet)`)
	claudeSonnet5RE             = regexp.MustCompile(`^claude-sonnet-5($|-)`)
	claudeModelSuffixRE         = regexp.MustCompile(`\[[^\]]*\]$`)
	claudeTransportResetRE      = regexp.MustCompile(`(?i)ECONNRESET|EPIPE|UND_ERR_SOCKET|UND_ERR_CONNECT_TIMEOUT|ETIMEDOUT|socket hang up|other side closed|did not send response headers`)
)

// --- xxHash64 (pure Go, no native dependency) ---

const (
	xxhMask64    = (1 << 64) - 1
	xxhPrime64_1 = 0x9E3779B185EBCA87
	xxhPrime64_2 = 0xC2B2AE3D27D4EB4F
	xxhPrime64_3 = 0x165667B19E3779F9
	xxhPrime64_4 = 0x85EBCA77C2B2AE63
	xxhPrime64_5 = 0x27D4EB2F165667C5
)

func xxhRotl64(v uint64, r uint) uint64 { return (v << r) | (v >> (64 - r)) }

func xxhRound64(acc, input uint64) uint64 {
	acc += input * xxhPrime64_2
	return xxhRotl64(acc, 31) * xxhPrime64_1
}

func xxhMergeRound64(acc, val uint64) uint64 {
	return (acc^xxhRound64(0, val))*xxhPrime64_1 + xxhPrime64_4
}

func xxRead64(b []byte, i int) uint64 {
	return uint64(b[i]) | uint64(b[i+1])<<8 | uint64(b[i+2])<<16 | uint64(b[i+3])<<24 |
		uint64(b[i+4])<<32 | uint64(b[i+5])<<40 | uint64(b[i+6])<<48 | uint64(b[i+7])<<56
}

func xxRead32(b []byte, i int) uint64 {
	return uint64(b[i]) | uint64(b[i+1])<<8 | uint64(b[i+2])<<16 | uint64(b[i+3])<<24
}

// xxHash64Bytes computes the 64-bit xxHash over data with the given seed.
func xxHash64Bytes(data []byte, seed uint64) uint64 {
	n := len(data)
	var h uint64
	i := 0
	if n >= 32 {
		v1 := seed + xxhPrime64_1 + xxhPrime64_2
		v2 := seed + xxhPrime64_2
		v3 := seed
		v4 := seed - xxhPrime64_1
		for i <= n-32 {
			v1 = xxhRound64(v1, xxRead64(data, i))
			v2 = xxhRound64(v2, xxRead64(data, i+8))
			v3 = xxhRound64(v3, xxRead64(data, i+16))
			v4 = xxhRound64(v4, xxRead64(data, i+24))
			i += 32
		}
		h = xxhRotl64(v1, 1) + xxhRotl64(v2, 7) + xxhRotl64(v3, 12) + xxhRotl64(v4, 18)
		h = xxhMergeRound64(h, v1)
		h = xxhMergeRound64(h, v2)
		h = xxhMergeRound64(h, v3)
		h = xxhMergeRound64(h, v4)
	} else {
		h = seed + xxhPrime64_5
	}
	h += uint64(n)
	for i+8 <= n {
		h ^= xxhRound64(0, xxRead64(data, i))
		h = xxhRotl64(h, 27)*xxhPrime64_1 + xxhPrime64_4
		i += 8
	}
	if i+4 <= n {
		h ^= xxRead32(data, i) * xxhPrime64_1
		h = xxhRotl64(h, 23)*xxhPrime64_2 + xxhPrime64_3
		i += 4
	}
	for i < n {
		h ^= uint64(data[i]) * xxhPrime64_5
		h = xxhRotl64(h, 11) * xxhPrime64_1
		i++
	}
	h ^= h >> 33
	h *= xxhPrime64_2
	h ^= h >> 29
	h *= xxhPrime64_3
	h ^= h >> 32
	return h
}

// --- billing header ---

// extractFirstUserMessageText returns the text of the first user turn,
// skipping <system-reminder> preamble blocks a harness injects. Mirrors
// upstream extractFirstUserMessageText: the build hash samples it.
func extractFirstUserMessageText(req map[string]any) string {
	messages, _ := req["messages"].([]any)
	for _, raw := range messages {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "user" {
			continue
		}
		switch content := msg["content"].(type) {
		case string:
			return content
		case []any:
			fallback := ""
			for _, block := range content {
				b, ok := block.(map[string]any)
				if !ok {
					continue
				}
				if t, _ := b["type"].(string); t != "text" {
					continue
				}
				text, _ := b["text"].(string)
				if fallback == "" {
					fallback = text
				}
				if !strings.HasPrefix(strings.TrimSpace(text), "<system-reminder>") {
					return text
				}
			}
			if fallback != "" {
				return fallback
			}
		}
	}
	return ""
}

// computeClaudeBuildHash is Claude Code's cc_version build suffix:
// SHA256(salt + text[4] + text[7] + text[20] + version)[:3], with 0x30
// standing in for positions past the end of the text (upstream
// computeBuildHash).
func computeClaudeBuildHash(messageText, version string) string {
	sampled := make([]byte, 0, len(claudeFingerprintPositions))
	for _, pos := range claudeFingerprintPositions {
		if pos < len(messageText) {
			sampled = append(sampled, byte(messageText[pos]))
		} else {
			sampled = append(sampled, 0x30)
		}
	}
	sum := sha256Sum(claudeFingerprintSalt + string(sampled) + version)
	return sum[:3]
}

// sha256Sum returns the hex SHA-256 digest of s.
func sha256Sum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// buildClaudeBillingText renders the billing block for the request, with the
// cch placeholder still unsigned — signClaudeBilling fills it once the final
// body is known.
func buildClaudeBillingText(req map[string]any, version string) string {
	build := computeClaudeBuildHash(extractFirstUserMessageText(req), version)
	return fmt.Sprintf("%s cc_version=%s.%s; cc_entrypoint=%s; cch=%s;",
		claudeBillingPrefix, version, build, claudeEntrypoint, claudeCchPlaceholder)
}

// findClaudeBillingText locates the billing text in a system block, the
// system string, or the legacy top-level key.
func findClaudeBillingText(req map[string]any) string {
	if sys, ok := req["system"].([]any); ok {
		for _, block := range sys {
			if m, ok := block.(map[string]any); ok {
				if text, _ := m["text"].(string); strings.HasPrefix(text, claudeBillingPrefix) {
					return text
				}
			}
		}
	}
	if text, _ := req["system"].(string); strings.HasPrefix(text, claudeBillingPrefix) {
		return text
	}
	if text, _ := req["x-anthropic-billing-header"].(string); strings.HasPrefix(text, claudeBillingPrefix) {
		return text
	}
	return ""
}

func setClaudeBillingText(req map[string]any, text string) {
	if sys, ok := req["system"].([]any); ok {
		for i, block := range sys {
			if m, ok := block.(map[string]any); ok {
				if t, _ := m["text"].(string); strings.HasPrefix(t, claudeBillingPrefix) {
					m["text"] = text
					sys[i] = m
					return
				}
			}
		}
		return
	}
	if t, _ := req["system"].(string); strings.HasPrefix(t, claudeBillingPrefix) {
		req["system"] = text
		return
	}
	if t, _ := req["x-anthropic-billing-header"].(string); strings.HasPrefix(t, claudeBillingPrefix) {
		req["x-anthropic-billing-header"] = text
	}
}

// stripClaudeBillingBlock removes any billing text block so the gateway always
// rebuilds it from the current fingerprint (mirrors upstream stripBillingHeader).
func stripClaudeBillingBlock(req map[string]any) bool {
	changed := false
	if sys, ok := req["system"].([]any); ok {
		kept := make([]any, 0, len(sys))
		for _, block := range sys {
			if m, ok := block.(map[string]any); ok {
				if text, _ := m["text"].(string); strings.HasPrefix(text, claudeBillingPrefix) {
					changed = true
					continue
				}
			}
			kept = append(kept, block)
		}
		if changed {
			if len(kept) > 0 {
				req["system"] = kept
			} else {
				delete(req, "system")
			}
		}
	} else if text, _ := req["system"].(string); strings.HasPrefix(text, claudeBillingPrefix) {
		delete(req, "system")
		changed = true
	}
	if text, _ := req["x-anthropic-billing-header"].(string); strings.HasPrefix(text, claudeBillingPrefix) {
		delete(req, "x-anthropic-billing-header")
		changed = true
	}
	return changed
}

// prependClaudeSystemBlock puts a text block at the head of the system field,
// preserving whatever the client sent.
func prependClaudeSystemBlock(req map[string]any, block map[string]any) {
	switch sys := req["system"].(type) {
	case []any:
		req["system"] = append([]any{block}, sys...)
	case string:
		if strings.TrimSpace(sys) != "" {
			req["system"] = []any{block, map[string]any{"type": "text", "text": sys}}
		} else {
			req["system"] = []any{block}
		}
	default:
		req["system"] = []any{block}
	}
}

// signClaudeBilling replaces the cch placeholder with the hash of the final
// body's view (model strings emptied, max_tokens members removed). Only the
// billing block's own cch is touched. Upstream signClaudeBody.
func signClaudeBilling(req map[string]any) {
	billing := findClaudeBillingText(req)
	if billing == "" {
		return
	}
	placeholder := claudeCchPlaceholder
	if !strings.Contains(billing, "cch="+placeholder+";") {
		normalized := claudeCchRE.ReplaceAllString(billing, "cch="+placeholder+";")
		if normalized == billing {
			entrypoint := regexp.MustCompile(`cc_entrypoint=[^;]+;`).FindString(billing)
			if entrypoint == "" {
				return
			}
			normalized = strings.Replace(billing, entrypoint, entrypoint+" cch="+placeholder+";", 1)
		}
		billing = normalized
	}
	setClaudeBillingText(req, billing)
	raw, err := json.Marshal(req)
	if err != nil {
		return
	}
	cch := computeClaudeCCH(raw)
	setClaudeBillingText(req, strings.Replace(billing, "cch="+placeholder+";", "cch="+cch+";", 1))
}

// computeClaudeCCH hashes the server-visible view of the serialized body:
// model strings emptied and max_tokens members removed, xxHash64 under the
// CLI's seed, the low 21 bits as five lowercase hex chars. Upstream
// computeCch. The body is marshaled deterministically (map members sorted),
// which is the stable serialization this gateway has on hand.
func computeClaudeCCH(body []byte) string {
	view := claudeModelViewRE.ReplaceAllString(string(body), `"model":""`)
	view = claudeMaxTokensViewRE.ReplaceAllString(view, "")
	sum := xxHash64Bytes([]byte(view), claudeCchSeed)
	return fmt.Sprintf("%05x", sum&0xFFFFF)
}

var (
	claudeModelViewRE     = regexp.MustCompile(`"model":"[^"]*"`)
	claudeMaxTokensViewRE = regexp.MustCompile(`"max_tokens":\d+,|,?"max_tokens":\d+`)
)

// --- official-Anthropic base check ---

// isOfficialAnthropicBase reports whether a base URL is first-party Anthropic.
// A custom gateway must not receive the CLI fingerprint just because its URL
// contains the Anthropic hostname. Upstream isOfficialAnthropicBase.
func isOfficialAnthropicBase(baseURL string) bool {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Hostname() == "api.anthropic.com" &&
		(u.Port() == "" || u.Port() == "443")
}

// --- Claude Code request detection ---

// claudeCodeDetection is the strong-signal verdict upstream
// detectClaudeCodeRequest returns. It decides fingerprint handling only,
// never auth.
type claudeCodeDetection struct {
	Confirmed         bool
	Strong            bool
	Native            bool
	Entrypoint        string
	HasClaudeCodeBeta bool
	Billing           bool
	UserID            bool
}

// detectClaudeCodeRequest recognises a native Claude Code client: X-App: cli
// plus a real claude-cli/<version> (external, <entrypoint>) UA, a claude-code
// beta or a billing header, metadata.user_id, and a native entrypoint.
func detectClaudeCodeRequest(headers http.Header, req map[string]any) claudeCodeDetection {
	userAgent := headers.Get("User-Agent")
	entrypoint := ""
	if m := claudeUserAgentEntrypointRE.FindStringSubmatch(userAgent); m != nil {
		entrypoint = strings.TrimSpace(m[1])
	}
	xApp := strings.ToLower(strings.TrimSpace(headers.Get("X-App")))
	betaFlags := splitBetaFlags(headers.Get("Anthropic-Beta"))
	hasBeta := sliceHas(betaFlags, betaClaudeCode)
	d := claudeCodeDetection{
		Entrypoint:        entrypoint,
		Native:            claudeNativeEntrypoints[entrypoint],
		HasClaudeCodeBeta: hasBeta,
		Billing:           findClaudeBillingText(req) != "",
		UserID:            hasClaudeUserID(req),
	}
	d.Strong = xApp == "cli" && entrypoint != "" && (hasBeta || d.Billing)
	d.Confirmed = d.Strong && d.Native && (d.UserID || d.Billing)
	return d
}

func hasClaudeUserID(req map[string]any) bool {
	meta, _ := req["metadata"].(map[string]any)
	userID, _ := meta["user_id"].(string)
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	if strings.HasPrefix(userID, "{") {
		var parsed struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(userID), &parsed); err != nil {
			return false
		}
		return strings.TrimSpace(parsed.SessionID) != ""
	}
	return len(userID) >= 7 && strings.EqualFold(userID[:7], "claude:")
}

func splitBetaFlags(value string) []string {
	flags := []string{}
	for _, flag := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(flag); trimmed != "" {
			flags = append(flags, trimmed)
		}
	}
	return flags
}

// --- per-request beta assembly ---

type claudeBetaOptions struct {
	OAuth      bool
	ClientBeta string
	RawHeaders http.Header
	FirstParty bool
}

// selectClaudeBeta builds the Anthropic-Beta header per request, matching the
// current Claude Code wire shape instead of sending one static superset. A
// confirmed native client owns its own beta list; body-derived flags it
// cannot know about are still added. Translated clients get the assembled
// profile. Upstream selectClaudeBeta.
func selectClaudeBeta(model string, req map[string]any, opts claudeBetaOptions) string {
	confirmedNative := detectClaudeCodeRequest(opts.RawHeaders, req).Confirmed
	requested := splitBetaFlags(opts.ClientBeta)
	flags := []string{}
	if confirmedNative && len(requested) > 0 {
		for _, flag := range requested {
			if flag != betaRedactThinking || !shouldDropRedactThinking(req) {
				flags = append(flags, flag)
			}
		}
	}
	if confirmedNative && opts.OAuth && !sliceHas(flags, betaOAuth) {
		at := sliceIndex(flags, betaClaudeCode)
		if at >= 0 {
			flags = append(flags[:at+1], append([]string{betaOAuth}, flags[at+1:]...)...)
		} else {
			flags = append([]string{betaOAuth}, flags...)
		}
	}

	canonical := canonicalClaudeModel(model)
	heavy := claudeHeavyAgentModelRE.MatchString(canonical)
	thinkingDisabled := claudeThinkingType(req) == "disabled"
	midConversation := bodyHasMidConversationSystem(req) || sliceHas(requested, betaMidConversationSystem)
	sonnet5 := claudeSonnet5RE.MatchString(canonical)

	addFlag := func(flag string) {
		if !sliceHas(flags, flag) {
			flags = append(flags, flag)
		}
	}

	addFlag(betaClaudeCode)
	if opts.OAuth {
		addFlag(betaOAuth)
	}
	if sliceHas(requested, betaContext1M) || strings.Contains(strings.ToLower(model), "[1m]") {
		addFlag(betaContext1M)
	}
	addFlag(betaInterleavedThinking)
	addFlag(betaThinkingTokenCount)
	addFlag(betaContextManagement)
	if midConversation {
		addFlag(betaMidConversationSystem)
	}
	if !sonnet5 && ((opts.FirstParty && heavy) || midConversation) {
		addFlag(betaMidConversationTools)
	}
	if sliceHas(requested, betaMidConversationOutputCfg) || bodyHasMessageOutputConfig(req) {
		addFlag(betaMidConversationOutputCfg)
	}
	if canonical == "claude-opus-5-5" || strings.Contains(canonical, "fable-5-1") ||
		sliceHas(requested, betaPerTurnControl) {
		addFlag(betaPerTurnControl)
	}
	if sliceHas(requested, betaTiming) {
		addFlag(betaTiming)
	}
	if sliceHas(requested, betaInlineTools) || (opts.FirstParty && heavy) {
		addFlag(betaInlineTools)
	}
	if sliceHas(requested, betaAdvisorTool) || (opts.FirstParty && heavy) ||
		bodyHasToolType(req, func(typ, name string) bool {
			return strings.HasPrefix(typ, "advisor_") || strings.HasPrefix(name, "advisor_")
		}) {
		addFlag(betaAdvisorTool)
	}
	if sliceHas(requested, betaAdvancedToolUse) ||
		bodyHasToolType(req, func(typ, name string) bool {
			return strings.Contains(typ, "tool_search") || strings.Contains(name, "tool_search")
		}) {
		addFlag(betaAdvancedToolUse)
	}
	if heavy {
		addFlag(betaAdvancedToolUse)
	}
	if sliceHas(requested, betaMidConversationClearAt) || bodyHasClearAt(req) {
		addFlag(betaMidConversationClearAt)
	}
	if sliceHas(requested, betaDangerousToolUse) || req["safeguards"] != nil {
		addFlag(betaDangerousToolUse)
	}
	if heavy {
		addFlag(betaEffort)
	}
	if sliceHas(requested, betaServerSideFallback) || req["fallbacks"] != nil {
		addFlag(betaServerSideFallback)
	}
	if sliceHas(requested, betaFallbackCredit) || req["fallback_credit_token"] != nil ||
		(opts.OAuth && req["fallbacks"] != nil) {
		addFlag(betaFallbackCredit)
	}
	if sliceHas(requested, betaStructuredOutputs) || bodyHasStructuredOutput(req) {
		addFlag(betaStructuredOutputs)
	}
	if sliceHas(requested, betaThinkingBinding) || claudeThinkingField(req, "block_binding") != nil {
		addFlag(betaThinkingBinding)
	}
	if !thinkingDisabled && (sliceHas(requested, betaThinkingDisplayUpdates) ||
		claudeThinkingField(req, "display") == "updates") {
		addFlag(betaThinkingDisplayUpdates)
	}
	if sliceHas(requested, betaThinkingResumption) {
		addFlag(betaThinkingResumption)
	}
	if sliceHas(requested, betaFastMode) || req["speed"] == "fast" {
		addFlag(betaFastMode)
	}
	if sliceHas(requested, betaAFKMode) {
		addFlag(betaAFKMode)
	}
	if opts.OAuth || sliceHas(requested, betaExtendedCacheTTL) || bodyHas1hCacheTTL(req) {
		addFlag(betaExtendedCacheTTL)
	}
	if sliceHas(requested, betaPromptCachingEvict) || truthy(req["evict_on_complete"]) {
		addFlag(betaPromptCachingEvict)
	}
	if sliceHas(requested, betaCacheDiagnosis) || req["diagnostics"] != nil {
		addFlag(betaCacheDiagnosis)
	}
	// Newer clients can ship betas this profile does not know yet; forward them.
	for _, flag := range requested {
		addFlag(flag)
	}
	return strings.Join(flags, ",")
}

// claudeIsClaudeBetaLane reports whether the per-request beta assembly owns
// this lane (upstream applyClaudeRequestHeaders' gate).
func claudeIsClaudeBetaLane(provider, model string) bool {
	if provider == "claude" {
		return true
	}
	return strings.HasPrefix(provider, "anthropic-compatible-") && strings.HasPrefix(model, "claude-")
}

func shouldDropRedactThinking(req map[string]any) bool {
	display, _ := claudeThinkingField(req, "display").(string)
	return display == "summarized" || display == "updates"
}

func bodyHasMidConversationSystem(req map[string]any) bool {
	messages, _ := req["messages"].([]any)
	sawUser := false
	for _, raw := range messages {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch role, _ := msg["role"].(string); role {
		case "user":
			sawUser = true
		case "system":
			if sawUser {
				return true
			}
		}
	}
	return false
}

func bodyHasMessageOutputConfig(req map[string]any) bool {
	messages, _ := req["messages"].([]any)
	for _, raw := range messages {
		if msg, ok := raw.(map[string]any); ok {
			if _, ok := msg["output_config"]; ok {
				return true
			}
		}
	}
	return false
}

func bodyHasClearAt(req map[string]any) bool {
	messages, _ := req["messages"].([]any)
	for _, raw := range messages {
		if msg, ok := raw.(map[string]any); ok {
			if msg["clear_at"] != nil {
				return true
			}
			if blocks, ok := msg["content"].([]any); ok {
				for _, b := range blocks {
					if block, ok := b.(map[string]any); ok && block["clear_at"] != nil {
						return true
					}
				}
			}
		}
	}
	return false
}

func bodyHasStructuredOutput(req map[string]any) bool {
	if oc, ok := req["output_config"].(map[string]any); ok {
		if format, ok := oc["format"].(map[string]any); ok && format["type"] == "json_schema" {
			return true
		}
	}
	_, ok := req["response_format"].(map[string]any)
	return ok
}

func bodyHasToolType(req map[string]any, pred func(typ, name string) bool) bool {
	tools, _ := req["tools"].([]any)
	for _, raw := range tools {
		if tool, ok := raw.(map[string]any); ok {
			typ, _ := tool["type"].(string)
			name, _ := tool["name"].(string)
			if pred(strings.ToLower(typ), strings.ToLower(name)) {
				return true
			}
		}
	}
	return false
}

func bodyHas1hCacheTTL(req map[string]any) bool {
	hasTTL := func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok {
			return false
		}
		cc, ok := m["cache_control"].(map[string]any)
		return ok && cc["ttl"] == "1h"
	}
	if sys, ok := req["system"].([]any); ok {
		for _, block := range sys {
			if hasTTL(block) {
				return true
			}
		}
	}
	if tools, ok := req["tools"].([]any); ok {
		for _, tool := range tools {
			if hasTTL(tool) {
				return true
			}
		}
	}
	messages, _ := req["messages"].([]any)
	for _, raw := range messages {
		if msg, ok := raw.(map[string]any); ok {
			if blocks, ok := msg["content"].([]any); ok {
				for _, b := range blocks {
					if hasTTL(b) {
						return true
					}
				}
			}
		}
	}
	return false
}

func canonicalClaudeModel(model string) string {
	canonical := strings.ToLower(strings.TrimSpace(model))
	canonical = claudeModelSuffixRE.ReplaceAllString(canonical, "")
	if i := strings.LastIndex(canonical, "/"); i >= 0 {
		canonical = canonical[i+1:]
	}
	return canonical
}

func claudeThinkingType(req map[string]any) string {
	thinking, ok := req["thinking"].(map[string]any)
	if !ok {
		return ""
	}
	t, _ := thinking["type"].(string)
	return t
}

func claudeThinkingField(req map[string]any, field string) any {
	thinking, ok := req["thinking"].(map[string]any)
	if !ok {
		return nil
	}
	return thinking[field]
}

func claudeThinkingActive(req map[string]any) bool {
	switch claudeThinkingType(req) {
	case "enabled", "adaptive":
		return true
	}
	return false
}

// --- request param sanitisation ---

// sanitizeClaudeRequestParams drops the parameter combinations Anthropic
// answers with HTTP 400: a forced tool_choice while thinking is on, the
// deprecated top_k, and top_p below 0.95 while thinking is on or next to
// temperature. Upstream sanitizeClaudeRequestParams.
func sanitizeClaudeRequestParams(req map[string]any, provider string) {
	caps := providers.GetCapabilitiesForModel(provider, canonicalClaudeModel(modelOf(req)))
	if claudeIsForcedToolChoice(req["tool_choice"]) &&
		(!caps.CanForceToolChoice() || claudeThinkingActive(req)) {
		if !caps.CanForceToolChoice() || !caps.CanDisableThinking() {
			req["tool_choice"] = claudeAutoToolChoice(req["tool_choice"])
		} else {
			delete(req, "thinking")
			if oc, ok := req["output_config"].(map[string]any); ok {
				if _, has := oc["effort"]; has {
					delete(oc, "effort")
					if len(oc) == 0 {
						delete(req, "output_config")
					}
				}
			}
		}
	}
	delete(req, "top_k")
	if topP, ok := req["top_p"]; ok {
		low := !isJSONNumber(topP) || jsonFloat(topP) < 0.95
		if (claudeThinkingActive(req) && low) || req["temperature"] != nil {
			delete(req, "top_p")
		}
	}
}

func claudeIsForcedToolChoice(toolChoice any) bool {
	switch tc := toolChoice.(type) {
	case string:
		return tc == "any"
	case map[string]any:
		return tc["type"] == "any" || tc["type"] == "tool"
	}
	return false
}

func claudeAutoToolChoice(toolChoice any) map[string]any {
	auto := map[string]any{"type": "auto"}
	if tc, ok := toolChoice.(map[string]any); ok {
		if v, has := tc["disable_parallel_tool_use"]; has {
			auto["disable_parallel_tool_use"] = v
		}
	}
	return auto
}

func modelOf(req map[string]any) string {
	model, _ := req["model"].(string)
	return model
}

// --- fingerprint request headers ---

// claudeStainlessArch maps the server's GOARCH to the Stainless spelling.
func claudeStainlessArch() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "x64"
}

// claudeStainlessOs maps the server's GOOS to the Stainless spelling.
func claudeStainlessOs() string {
	switch runtime.GOOS {
	case "darwin":
		return "MacOS"
	case "windows":
		return "Windows"
	default:
		return "Linux"
	}
}

// applyClaudeFingerprintHeaders stamps the Stainless platform pair on every
// Claude request and, for a confirmed native Claude Code client, forwards
// that client's own per-request ids. Device identity (UA, Stainless
// versions) is never forwarded. Upstream applyClaudeFingerprintHeaders.
func applyClaudeFingerprintHeaders(dst map[string]string, client http.Header, req map[string]any) {
	dst["X-Stainless-Arch"] = claudeStainlessArch()
	dst["X-Stainless-Os"] = claudeStainlessOs()
	if !detectClaudeCodeRequest(client, req).Confirmed {
		return
	}
	for _, name := range claudeRequestForwardHeaders {
		if value := client.Get(name); value != "" {
			dst[name] = value
		}
	}
}

// --- unified rate-limit classification ---

type claudeErrorVerdict struct {
	// RequestScoped marks a failure that belongs to this request: rotating
	// accounts or cooling the credential would evict a healthy connection.
	RequestScoped bool
	ResetsAtMs    int64
	CooldownMs    int
	ErrorScope    string
}

// isUnifiedRateLimitRejection reports whether the unified 5h/7d windows mark
// this credential rejected. An overage-only or Fable-only rejection leaves
// the shared windows allowed and reads healthy for ordinary traffic.
// Upstream isUnifiedRateLimitRejection.
func isUnifiedRateLimitRejection(h http.Header) bool {
	status := strings.ToLower(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-status")))
	status5h := strings.ToLower(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-5h-status")))
	status7d := strings.ToLower(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-7d-status")))
	if status5h == "rejected" || status7d == "rejected" {
		return true
	}
	if status != "rejected" {
		return false
	}
	status7dOI := strings.ToLower(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-7d_oi-status")))
	overageStatus := strings.ToLower(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-overage-status")))
	overageReason := strings.TrimSpace(h.Get("anthropic-ratelimit-unified-overage-disabled-reason"))
	representative := strings.ToLower(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-representative-claim")))
	overageRejected := status7dOI == "rejected" || overageStatus == "rejected" ||
		overageReason != "" || strings.Contains(representative, "overage")
	sharedAllowed := func(v string) bool { return v == "allowed" || v == "allowed_warning" }
	if overageRejected && sharedAllowed(status5h) && sharedAllowed(status7d) {
		return false
	}
	return true
}

func parseClaudeResetValue(raw string, nowMs int64) int64 {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0
	}
	if numeric, err := strconv.ParseFloat(value, 64); err == nil {
		// Small values are relative seconds; large values are Unix seconds.
		if numeric < 1_000_000_000 {
			return nowMs + int64(numeric*1000)
		}
		return int64(numeric * 1000)
	}
	if t, err := http.ParseTime(value); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t.UnixMilli()
	}
	return 0
}

// parseClaudeResetMs reads the earliest future reset across the rejected
// unified windows, clamped to the maximum window. Upstream parseClaudeResetMs.
func parseClaudeResetMs(h http.Header) (int64, bool) {
	if !isUnifiedRateLimitRejection(h) {
		return 0, false
	}
	nowMs := time.Now().UnixMilli()
	var candidates []int64
	add := func(name string) {
		if v := parseClaudeResetValue(h.Get(name), nowMs); v > nowMs {
			candidates = append(candidates, v)
		}
	}
	add("retry-after")
	if strings.EqualFold(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-5h-status")), "rejected") {
		add("anthropic-ratelimit-unified-5h-reset")
	}
	if strings.EqualFold(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-7d-status")), "rejected") {
		add("anthropic-ratelimit-unified-7d-reset")
	}
	if strings.EqualFold(strings.TrimSpace(h.Get("anthropic-ratelimit-unified-7d_oi-status")), "rejected") {
		add("anthropic-ratelimit-unified-7d_oi-reset")
	}
	add("anthropic-ratelimit-unified-reset")
	if len(candidates) == 0 {
		return 0, false
	}
	earliest := candidates[0]
	for _, c := range candidates[1:] {
		if c < earliest {
			earliest = c
		}
	}
	if cap := nowMs + maxClaudeRateLimitWindowMs; earliest > cap {
		earliest = cap
	}
	return earliest, true
}

// classifyClaudeError tells a healthy credential from a shared-quota
// rejection. Returns nil when the error is not Claude-specific and follows
// the generic fallback rules. Upstream classifyClaudeError.
func classifyClaudeError(status int, errorText string, header http.Header) *claudeErrorVerdict {
	text := errorText
	lower := strings.ToLower(text)
	if status == http.StatusBadGateway && claudeTransportResetRE.MatchString(lower) {
		return &claudeErrorVerdict{RequestScoped: true, ErrorScope: "transport"}
	}
	if status != http.StatusTooManyRequests {
		return nil
	}
	if isUnifiedRateLimitRejection(header) {
		resetsAtMs, ok := parseClaudeResetMs(header)
		cooldownMs := providers.TransientCooldownMs
		if ok {
			cooldownMs = int(max(resetsAtMs-time.Now().UnixMilli(), 1000))
		}
		return &claudeErrorVerdict{
			ResetsAtMs: resetsAtMs,
			CooldownMs: cooldownMs,
			ErrorScope: "quota",
		}
	}
	entitlement := strings.Contains(lower, "fast request rejected") ||
		(strings.Contains(lower, "fast") &&
			(strings.Contains(lower, "usage credits") || strings.Contains(lower, "credits are required")))
	scope := "model"
	if entitlement {
		scope = "entitlement"
	}
	return &claudeErrorVerdict{RequestScoped: true, ErrorScope: scope}
}

// --- small helpers ---

func sliceHas(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func sliceIndex(values []string, want string) int {
	for i, v := range values {
		if v == want {
			return i
		}
	}
	return -1
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		b, err := strconv.ParseBool(t)
		return err == nil && b
	case float64:
		return t != 0
	}
	return v != nil
}

func isJSONNumber(v any) bool {
	switch v.(type) {
	case float64, float32, int, int64, uint64:
		return true
	}
	return false
}

func jsonFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case uint64:
		return float64(n)
	}
	return 0
}
