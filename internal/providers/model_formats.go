package providers

import (
	"slices"
	"strings"
	"sync"
)

// Wire formats a provider endpoint speaks. Upstream open-sse calls these
// FORMATS entries in the same places (open-sse/translator/formats.js), and
// opencode-zen declares one transport per format
// (open-sse/providers/registry/opencode-zen.js transports[]).
const (
	FormatOpenAI          = "openai"
	FormatClaude          = "claude"
	FormatOpenAIResponses = "openai-responses"
	FormatGemini          = "gemini"
)

// ProviderModelFormats is the per-model wire-format metadata upstream carries on
// registry model entries as targetFormat / supportedFormats. Only providers
// with more than one transport declare it; everything else routes on the
// transport its base URL already names.
var ProviderModelFormats = map[string]map[string]ModelFormats{
	"muse":         museModelFormats,
	"kimi":         kimiModelFormats,
	"kimi-coding":  kimiModelFormats,
	"ocz":          openCodeZenModelFormats,
	"opencode-zen": openCodeZenModelFormats,
	"ocg":          openCodeGoModelFormats,
	"opencode-go":  openCodeGoModelFormats,
	// Command Code's Provider API publishes the lane per model in the feed's
	// supported_endpoints, so the table is generated from it rather than guessed
	// from the model family.
	"commandcode-goat": commandcodeGoatModelFormats,
	"cmc-goat":         commandcodeGoatModelFormats,
	"opendesign":       opendesignModelFormats,
	"od":               opendesignModelFormats,
}

// museModelFormats mirrors open-sse/providers/registry/muse.js models[]: Meta
// accepts Chat Completions and Responses on the same key, but Muse Spark
// reasoning only round-trips on /v1/responses, so every Muse Spark model pins
// the Responses lane for both its target and its only supported format.
var museModelFormats = map[string]ModelFormats{
	"muse-spark-1.3":             {TargetFormat: FormatOpenAIResponses, SupportedFormats: []string{FormatOpenAIResponses}},
	"muse-spark-1.2":             {TargetFormat: FormatOpenAIResponses, SupportedFormats: []string{FormatOpenAIResponses}},
	"muse-spark-1.1":             {TargetFormat: FormatOpenAIResponses, SupportedFormats: []string{FormatOpenAIResponses}},
	"muse-spark-1.3-contributor": {TargetFormat: FormatOpenAIResponses, SupportedFormats: []string{FormatOpenAIResponses}},
	"muse-spark-1.2-contributor": {TargetFormat: FormatOpenAIResponses, SupportedFormats: []string{FormatOpenAIResponses}},
}

// kimiFormats is the contract every Kimi Code model declares. Kimi Code
// natively serves the OpenAI Responses API (Codex wire_api = "responses") off
// the same key as Chat Completions, so a client speaking either lane is
// forwarded to it untouched; Responses is the target lane for a client whose
// format matches neither. Upstream's registry models[] entries carry no
// supportedFormats, which is why the sourceFormat-matched transport wins for
// both lanes here (open-sse/handlers/chatCore.js resolveTransport).
func kimiFormats() ModelFormats {
	return ModelFormats{
		TargetFormat:     FormatOpenAIResponses,
		SupportedFormats: []string{FormatOpenAI, FormatOpenAIResponses},
	}
}

// kimiModelFormats mirrors open-sse/providers/registry/kimi.js models[].
var kimiModelFormats = map[string]ModelFormats{
	"kimi-k3":                   kimiFormats(),
	"k3":                        kimiFormats(),
	"kimi-for-coding":           kimiFormats(),
	"kimi-for-coding-highspeed": kimiFormats(),
	"kimi-k2.7-code":            kimiFormats(),
	"kimi-k2.7-code-highspeed":  kimiFormats(),
	"kimi-k2.6":                 kimiFormats(),
	"kimi-k2.5":                 kimiFormats(),
	"kimi-k2.5-thinking":        kimiFormats(),
	"kimi-latest":               kimiFormats(),
}

// ModelFormats is one registry model's declared format contract.
type ModelFormats struct {
	// TargetFormat is where the request is translated to when the client
	// format has no matching transport ("openai-responses" | "claude").
	TargetFormat string
	// SupportedFormats lists the wire formats the upstream endpoint serves

	// directly. A client speaking one of them is forwarded without
	// translation; any other client is translated to TargetFormat.
	SupportedFormats []string
}

// DynamicModelFormats holds lane contracts a provider feed itself declared
// (OpenCode's `api` + `recommended_api`, for example). Routing consults it
// before the static registry so a newly released Responses-only model does
// not need a code change. Keys are canonical provider ids; values are keyed
// by bare model id. The map is replaced wholesale on every refresh.
var (
	dynamicFormatsMu sync.RWMutex
	dynamicFormats   = map[string]map[string]ModelFormats{}
)

// SetDynamicModelFormats replaces every feed-declared lane contract. Passing
// no model for a provider drops its previous declaration.
func SetDynamicModelFormats(provider string, models map[string]ModelFormats) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return
	}
	next := make(map[string]ModelFormats, len(models))
	for model, formats := range models {
		model = strings.TrimSpace(model)
		if model == "" || formats.TargetFormat == "" || len(formats.SupportedFormats) == 0 {
			continue
		}
		formats.SupportedFormats = slices.Clone(formats.SupportedFormats)
		next[model] = formats
	}
	dynamicFormatsMu.Lock()
	if len(next) == 0 {
		delete(dynamicFormats, provider)
	} else {
		dynamicFormats[provider] = next
	}
	dynamicFormatsMu.Unlock()
}

// ClearDynamicModelFormats drops one provider's feed-declared contracts.
func ClearDynamicModelFormats(provider string) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return
	}
	dynamicFormatsMu.Lock()
	delete(dynamicFormats, provider)
	dynamicFormatsMu.Unlock()
}

func dynamicModelFormats(provider, model string) (ModelFormats, bool) {
	dynamicFormatsMu.RLock()
	defer dynamicFormatsMu.RUnlock()
	byModel, ok := dynamicFormats[strings.ToLower(provider)]
	if !ok {
		return ModelFormats{}, false
	}
	mf, ok := byModel[model]
	if !ok {
		return ModelFormats{}, false
	}
	mf.SupportedFormats = slices.Clone(mf.SupportedFormats)
	return mf, true
}

// DynamicModelFormatsFor returns only the contract a provider feed itself
// declared, without the static tables or family fallbacks. Callers that must
// know whether the feed spoke (rather than whether the gateway has a static
// opinion) use this.
func DynamicModelFormatsFor(provider, model string) (ModelFormats, bool) {
	return dynamicModelFormats(provider, baseModelID(model))
}

func openCodeZenFormats(target string, supported ...string) ModelFormats {
	return ModelFormats{TargetFormat: target, SupportedFormats: supported}
}

// openCodeZenModelFormats mirrors open-sse/providers/registry/opencode-zen.js
// models[]. Claude and Qwen live on /zen/v1/messages, the GPT/Grok/Muse Spark
// family on /zen/v1/responses, and the rest on /zen/v1/chat/completions.
var openCodeZenModelFormats = map[string]ModelFormats{
	// Claude (messages)
	"claude-fable-5":    openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-fable-5-1":  openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-opus-5":     openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-opus-4-8":   openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-opus-4-7":   openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-opus-4-6":   openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-opus-4-5":   openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-sonnet-5":   openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-sonnet-4-6": openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-sonnet-4-5": openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-sonnet-4":   openCodeZenFormats(FormatClaude, FormatClaude),
	"claude-haiku-4-5":  openCodeZenFormats(FormatClaude, FormatClaude),
	// Gemini (own path, via chat completions transport)
	"gemini-3.6-flash":      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"gemini-3.8-flash":      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"gemini-3.7-flash":      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"gemini-3.5-flash-lite": openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"gemini-3.5-flash":      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"gemini-3.1-pro":        openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"gemini-3-flash":        openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	// GPT / Grok / Muse Spark / Muse Ember / Muse Wonder paid (responses).
	// Ember's and Wonder's roster entries list Responses as their only API
	// (zen/v1/models api={responses}, recommended_api=responses, probed
	// live 2026-12-10), so the chat adapter's tool round-trip break applies
	// to them exactly as it does to Muse Spark.
	"gpt-6-astra":         openCodeZenResponsesFormat,
	"gpt-5.6-sol":         openCodeZenResponsesFormat,
	"gpt-5.6-terra":       openCodeZenResponsesFormat,
	"gpt-5.6-luna":        openCodeZenResponsesFormat,
	"gpt-5.5":             openCodeZenResponsesFormat,
	"gpt-5.5-pro":         openCodeZenResponsesFormat,
	"gpt-5.4":             openCodeZenResponsesFormat,
	"gpt-5.4-pro":         openCodeZenResponsesFormat,
	"gpt-5.4-mini":        openCodeZenResponsesFormat,
	"gpt-5.4-nano":        openCodeZenResponsesFormat,
	"gpt-5.3-codex-spark": openCodeZenResponsesFormat,
	"gpt-5.3-codex":       openCodeZenResponsesFormat,
	"gpt-5.2":             openCodeZenResponsesFormat,
	"gpt-5.2-codex":       openCodeZenResponsesFormat,
	"gpt-5.1":             openCodeZenResponsesFormat,
	"gpt-5.1-codex-max":   openCodeZenResponsesFormat,
	"gpt-5.1-codex":       openCodeZenResponsesFormat,
	"gpt-5.1-codex-mini":  openCodeZenResponsesFormat,
	"gpt-5":               openCodeZenResponsesFormat,
	"gpt-5-codex":         openCodeZenResponsesFormat,
	"gpt-5-nano":          openCodeZenResponsesFormat,
	"grok-build-0.1":      openCodeZenResponsesFormat,
	"grok-4.6":            openCodeZenResponsesFormat,
	"grok-4.5":            openCodeZenResponsesFormat,
	"muse-spark-1.3":      openCodeZenResponsesFormat,
	"muse-spark-1.2":      openCodeZenResponsesFormat,
	"muse-ember-1.0":      openCodeZenResponsesFormat,
	"muse-wonder-1.0":     openCodeZenResponsesFormat,
	// Qwen paid (messages)
	"qwen3.6-plus": openCodeZenFormats(FormatClaude, FormatClaude),
	"qwen3.5-plus": openCodeZenFormats(FormatClaude, FormatClaude),
	// DeepSeek / GLM / MiniMax / Kimi / Big Pickle (chat completions)
	"deepseek-v4-pro":              openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"deepseek-v4-flash":            openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"deepseek-v4-flash-vision-exp": openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"glm-5.3-flash":                openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"glm-5.3":                      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"glm-5.2":                      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"glm-5.1":                      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"glm-5":                        openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"minimax-m3":                   openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"minimax-m2.7":                 openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"minimax-m2.5":                 openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"kimi-k3":                      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"kimi-k2.7-code":               openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"kimi-k2.6":                    openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"kimi-k2.5":                    openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"big-pickle":                   openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"union-alpha":                  openCodeZenFormats(FormatClaude, FormatClaude),
	// Free tier on the keyed lane (chat completions)
	"deepseek-v4-flash-free":      openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"mimo-v2.6-flash-free":        openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"mimo-v2.5-free":              openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"ling-3.0-flash-fin-free":     openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"nemotron-3-ultra-free":       openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"nemotron-3.5-lightning-free": openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	// Free tier on the keyed lane (responses)
	"muse-spark-1.3-contributor-free": openCodeZenResponsesFormat,
	"muse-spark-1.2-contributor-free": openCodeZenResponsesFormat,
	"muse-ember-1.1-free":             openCodeZenResponsesFormat,
	// SubQ Savant's roster entry lists Responses as its only API; the chat
	// adapter answers every tool round-trip with a 400 validation_error
	// (input/N/output), so the id must never route on /chat/completions.
	"subq-savant-1.4-free": openCodeZenResponsesFormat,
}

// openCodeGoModelFormats mirrors open-sse/providers/registry/opencode-go.js models[].
// The deepseek-v4.1-flash entry is upstream-curated: the family fallback only
// matches /^deepseek-v4-(pro|flash)/, so without it the id falls to the
// chat-only default and never reaches the /responses lane it serves.
var openCodeGoModelFormats = map[string]ModelFormats{
	"claude-haiku-5-5":           openCodeZenFormats(FormatClaude, FormatClaude),
	"gemini-4-argon-contributor": openCodeZenFormats(FormatGemini, FormatGemini),
	"longcat-2.5-preview-free":   openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"step-5-preview":             openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"beam-free":                  openCodeZenFormats(FormatOpenAI, FormatOpenAI),
	"deepseek-v4.1-flash":        openCodeZenFormats(FormatOpenAI, FormatOpenAI, FormatClaude, FormatOpenAIResponses),
	"subq-savant-1.4-free":       openCodeZenResponsesFormat,
	"muse-ember-1.1-free":        openCodeZenResponsesFormat,
}

var openCodeZenResponsesFormat = openCodeZenFormats(FormatOpenAIResponses, FormatOpenAIResponses)

// openCodeFamilyFormats is the unknown-id fallback for the OpenCode endpoint
// families (open-sse/providers/models/helpers.js OPENCODE_FAMILIES). Ids that
// arrive through modelsFetcher or passthroughModels are not in the curated
// table, and guessing the wrong lane sends them to an endpoint that 404s.
var openCodeFamilyFormats = []struct {
	prefix  string
	matches ModelFormats
}{
	{"grok", openCodeZenResponsesFormat},
	{"gpt", openCodeZenResponsesFormat},
	{"muse-spark", openCodeZenResponsesFormat},
	{"muse_spark", openCodeZenResponsesFormat},
	{"muse-ember", openCodeZenResponsesFormat},
	{"muse_ember", openCodeZenResponsesFormat},
	{"muse-wonder", openCodeZenResponsesFormat},
	{"muse_wonder", openCodeZenResponsesFormat},
	{"subq-savant", openCodeZenResponsesFormat},
	{"subqsavant", openCodeZenResponsesFormat},
	{"subq_savant", openCodeZenResponsesFormat},
	{"deepseek-v4-pro", openCodeZenFormats(FormatOpenAI, FormatOpenAI, FormatClaude, FormatOpenAIResponses)},
	{"deepseek-v4-flash", openCodeZenFormats(FormatOpenAI, FormatOpenAI, FormatClaude, FormatOpenAIResponses)},
	{"minimax", openCodeZenFormats(FormatOpenAI, FormatOpenAI, FormatClaude)},
	{"qwen", openCodeZenFormats(FormatOpenAI, FormatOpenAI, FormatClaude)},
	{"claude-", openCodeZenFormats(FormatClaude, FormatClaude)},
	{"gemini-", openCodeZenFormats(FormatGemini, FormatGemini)},
}

// isOpenCodeProvider reports whether a provider id/alias is one of the OpenCode
// endpoints, which are the only ones with the family fallback above
// (open-sse/config/providerModels.js isOpenCodeAlias).
func isOpenCodeProvider(aliasOrID string) bool {
	switch aliasOrID {
	case "oc", "opencode", "ocg", "opencode-go", "ocz", "opencode-zen":
		return true
	}
	return false
}

// baseModelID strips the 9router thinking suffix "model(level)" so catalog
// lookups hit the base id (open-sse config/providerModels.js findModel).
func baseModelID(modelID string) string {
	if idx := strings.LastIndexByte(modelID, '('); idx > 0 && strings.HasSuffix(modelID, ")") {
		modelID = modelID[:idx]
	}
	return strings.TrimSpace(modelID)
}

// GetModelFormats returns the declared format contract for a model, and
// whether the model has one at all. ok=false means "no declaration": callers
// keep the provider's default transport, which is what upstream does for
// undeclared ids outside the OpenCode family fallback.
//
// A feed-declared contract wins over the static tables: the roster itself
// states each model's lanes. That is what makes a newly released
// Responses-only id route correctly without a code change.
func GetModelFormats(aliasOrID, modelID string) (ModelFormats, bool) {
	base := baseModelID(modelID)
	if mf, ok := dynamicModelFormats(aliasOrID, base); ok {
		return mf, true
	}
	if canon := ResolveAlias(aliasOrID); canon != "" && canon != aliasOrID {
		if mf, ok := dynamicModelFormats(canon, base); ok {
			return mf, true
		}
	}
	if byModel, ok := ProviderModelFormats[aliasOrID]; ok {
		if mf, ok := byModel[base]; ok {
			return mf, true
		}
	}
	if canon := ResolveAlias(aliasOrID); canon != "" && canon != aliasOrID {
		if byModel, ok := ProviderModelFormats[canon]; ok {
			if mf, ok := byModel[base]; ok {
				return mf, true
			}
		}
	}
	if isOpenCodeProvider(aliasOrID) {
		if mf := openCodeFamilyFormatsFor(base); mf != nil {
			return *mf, true
		}
		// Upstream defaults an unknown OpenCode id to the chat lane so an
		// auto-fetched model never wrongly takes the source-format transport.
		return openCodeZenFormats(FormatOpenAI, FormatOpenAI), true
	}
	return ModelFormats{}, false
}

func openCodeFamilyFormatsFor(base string) *ModelFormats {
	lower := strings.ToLower(base)
	for _, family := range openCodeFamilyFormats {
		if strings.HasPrefix(lower, family.prefix) {
			mf := family.matches
			return &mf
		}
	}
	return nil
}

// openCodeFreeTierModels lists the curated free-tier ids. Live upstream
// behavior (403 "free tier can only be used from within OpenCode" for keyed
// /zen/v1 requests) plus the upstream free-executor routing show these ids
// answer behind the keyless /inference/v1 gate, so the keyed zen lane
// forwards them there with public credentials instead of the user key.
// big-pickle is deliberately absent: it has no live 403 evidence and the lane
// table carries it as paid chat, so moving it could break working calls.
// This map answers "which gate serves it", not "what does it cost" — pricing is
// internal/pricing.KnownFreeModels, where big-pickle is billed at zero while it
// stays on this paid lane (#410). The disagreement runs both ways: the -free
// suffix here does not by itself mean the price table has no row, and
// deepseek-v4-flash-free resolves to a paid row through the deepseek-v* glob
// while this map serves it keyless. Both ids are recorded in
// model_formats_pricing_divergence_test.go, which reconciles the two lists
// instead of editing one to match the other.
var openCodeFreeTierModels = map[string]bool{
	// opencode (free provider)
	"muse-spark-1.2-contributor-free": true,
	"muse-spark-1.3-contributor-free": true,
	"muse-ember-1.1-free":             true,
	"jev-1.13-free":                   true,
	// opencode-zen free tier on the keyed lane
	"deepseek-v4-flash-free":      true,
	"mimo-v2.6-flash-free":        true,
	"mimo-v2.5-free":              true,
	"ling-3.0-flash-fin-free":     true,
	"nemotron-3-ultra-free":       true,
	"nemotron-3.5-lightning-free": true,
	// opencode-go free tier on the paid lane
	"space-bunny-free": true,
}

// IsOpencodeFreeTierModel reports whether a bare model id is one of the
// OpenCode free-tier ids, so executors can pick the /inference/v1 prefix.
// The model must either be in openCodeFreeTierModels or carry the "-free" suffix
// on one of the OpenCode providers (opencode, opencode-zen, opencode-go),
// allowing newly released or uncataloged free models (e.g. longcat-2.5-preview-free)
// to automatically route to the keyless /inference/v1 gate.
func IsOpencodeFreeTierModel(provider, baseModelID string) bool {
	isFree := openCodeFreeTierModels[baseModelID] || strings.HasSuffix(baseModelID, "-free")
	if !isFree {
		return false
	}
	switch provider {
	case "opencode", "opencode-zen", "opencode-go", "oc", "ocz", "ocg":
		if strings.HasSuffix(baseModelID, "-free") {
			return true
		}
	default:
		return false
	}
	models := ProviderModels[provider]
	for _, m := range models {
		if m == baseModelID {
			return true
		}
	}
	return false
}

// SupportsFormat reports whether the model serves a client format directly.
func (m ModelFormats) SupportsFormat(format string) bool {
	for _, f := range m.SupportedFormats {
		if f == format {
			return true
		}
	}
	return false
}

// Open Design Cloud's OpenAI-compatible model plane serves every model on all
// three lanes; each model's declared lane is only its default (amr-link
// answers chat completions, Responses and Anthropic messages for any id).
// claude-haiku-5.5 and deepseek-v4-pro default to Responses; glm-5.3-flash
// defaults to Anthropic's messages; everything else defaults to chat.
var opendesignModelFormats = map[string]ModelFormats{
	"claude-haiku-5.5": openCodeZenFormats(FormatOpenAIResponses, FormatOpenAIResponses),
	"deepseek-v4-pro":  openCodeZenFormats(FormatOpenAIResponses, FormatOpenAIResponses),
	"glm-5.3-flash":    openCodeZenFormats(FormatClaude, FormatClaude),
}
