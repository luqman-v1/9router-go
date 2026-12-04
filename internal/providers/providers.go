package providers

import (
	"net/http"
	"strings"
	"time"
)

// ProviderConfig describes how to reach an upstream provider.
type ProviderConfig struct {
	BaseURL       string
	ValidateURL   string            // endpoint used to validate credentials/models
	AuthHeader    string            // "Authorization" or "x-api-key"
	AuthScheme    string            // "bearer" or "raw"
	NoAuth        bool              // true = no API key required
	DefaultAPIKey string            // fallback API key when none provided
	StaticHeaders map[string]string // extra headers to set on every request
	Format        string            // "" (OpenAI standard), "gemini-native"
	ImageURL      string            // override /images/generations endpoint
	TTSURL        string            // override /audio/speech endpoint
	STTURL        string            // override /audio/transcriptions endpoint
	VideoURL      string            // override /videos/generations endpoint
	VoicesURL     string            // override /audio/voices listing endpoint
	SystemoneURL  string            // override /systemone endpoint (System One structured evaluation)
	SystemonePath string            // registry path a saved host override is joined with (empty: override is a full URL)
	FetchURL      string            // override /web/fetch endpoint (Jina, Firecrawl, etc.)
	FetchMethod   string            // HTTP method for fetch: GET or POST (default POST)
	SearchURL     string            // /v1/search endpoint. Empty means the provider has no search lane.
	SearchMethod  string            // HTTP method for search: GET or POST (default POST)
	UsageURL      string            // override /usage endpoint (quota tracker)
	// ClaudeMessagesURL is the Claude Messages endpoint of a provider that
	// serves both wires on one credential (upstream registry `transports[]`,
	// e.g. alitp-intl). Empty means the provider has a single OpenAI lane and
	// BaseURL is the only endpoint; set, a /v1/messages request is dialled
	// here instead of BaseURL, with no other routing change.
	ClaudeMessagesURL string
	// ThinkingFormat mirrors the upstream registry's transport.thinkingFormat:
	// the wire dialect this provider expects for reasoning fields ("" = the
	// model's capability decides). Consumed by internal/thinking.resolveFormat.
	ThinkingFormat string

	// PreserveCacheControl mirrors the upstream registry's
	// quirks.preserveCacheControl: a provider registered with it keeps the
	// cache_control markers on its content blocks, so the OpenAI filter must
	// not strip them.
	PreserveCacheControl bool

	// HeaderOverrides is the operator's per-provider Custom Headers, kept apart
	// from StaticHeaders so a forwarder can apply it last. StaticHeaders is
	// written by both the registry and an executor; an override is the operator
	// correcting that value, and an executor that rebuilds its own header map
	// would otherwise drop it. Upstream applies these after buildHeaders for
	// exactly that reason (open-sse/executors/base.js:132).
	HeaderOverrides map[string]string

	// UpstreamIsAnthropic marks an entry whose upstream speaks Anthropic Messages while
	// the client may speak OpenAI, on a host that is not api.anthropic.com. The existing
	// detection keys off that host, so a gateway like Bedrock needs its own flag for the
	// response to be translated rather than passed through.
	UpstreamIsAnthropic bool

	// LocalByDesign marks a provider whose upstream endpoint is intended to run on the
	// local host or loopback network (e.g. ollama-local on localhost:11434).
	LocalByDesign bool

	// BindsConversations marks a provider that ties a conversation to the
	// ACCOUNT that opened it and refuses a later turn arriving from a different
	// one. The gateway must then keep a conversation on one connection: a
	// mid-conversation account switch is rejected upstream no matter which
	// session id is presented, because the verdict is about the account.
	BindsConversations bool

	// Hidden keeps a provider out of the lists a person scans — the provider
	// pickers, the quota page — while leaving it fully reachable: connections
	// still resolve it and requests still route to it. The MMF entries use it
	// because they exist to serve traffic, not to be chosen.
	Hidden bool

	// RequireClaudeToolType marks providers whose Anthropic-compatible Messages
	// endpoint strictly rejects tool declarations that omit the `type` field
	// (e.g. MiniMax). When true, DefaultClaudeToolType will inject `type: "custom"`.
	RequireClaudeToolType bool

	// RelayURL is the edge relay (vercel/cloudflare/deno/netlify) an assigned
	// proxy pool puts in front of this provider, or "" when the request leaves
	// directly. It is a hint for the executors, not a rewrite: BaseURL stays the
	// real provider endpoint and the connection's client moves the dial to the
	// relay (internal/proxy.RelayTransport). Upstream expresses the same thing as
	// proxyOptions.vercelRelayUrl.
	//
	// An executor reads it only to opt OUT of something the relay cannot carry.
	// Opencode's stealth TLS client owns the socket, so it stands aside when a
	// relay fronts the request; everything else needs no provider-specific code,
	// which is the point.
	RelayURL string

	// ProxyPoolID is the proxy pool this connection routed through, or "" when
	// the request leaves directly. It is the gateway's own identity for the
	// egress, not a request header: the breaker and the semaphore key on
	// provider+pool so one dead pool opens its own gate instead of taking every
	// other egress for that provider with it (internal/handlers/chat
	// resilienceProxyKey).
	//
	// It is deliberately NOT written into HeaderOverrides: that map is applied
	// to the outbound request (internal/proxy/openai.go ApplyHeaderOverrides),
	// so an internal key there would be sent to every upstream provider.
	ProxyPoolID string
	// StallTimeoutMs is the optional per-provider stall timeout in milliseconds.
	StallTimeoutMs int `json:"stallTimeoutMs,omitempty"`
}

// AnthropicAPIVersion is the anthropic-version value an Anthropic-shaped
// endpoint requires (upstream ANTHROPIC_API_VERSION in providers/shared.js).
const AnthropicAPIVersion = "2023-06-01"

// Bedrock protocol constants. Region is substituted per request by the executor, so the
// BaseURL below documents the shape rather than being dialed directly.
const (
	BedrockService          = "bedrock"
	BedrockAnthropicVersion = "bedrock-2023-05-31"
	BedrockStreamPath       = "invoke-with-response-stream"
	BedrockInvokePath       = "invoke"
	// BedrockChunkEvent is the only event type InvokeModelWithResponseStream defines
	// today; each chunk payload is {"bytes": "<base64 of one Anthropic event>"}.
	BedrockChunkEvent = "chunk"
	// BedrockTerminalEvent is how Anthropic closes a well-formed Bedrock stream.
	// Tracking it is what lets us tell a finished answer from an upstream that hung up
	// cleanly halfway through one.
	BedrockTerminalEvent = "message_stop"

	// BedrockProbePath is ListFoundationModels on the control-plane host, used by the
	// dashboard's validate and Test paths.
	BedrockProbePath         = "foundation-models"
	BedrockErrorTypeHeader   = "x-amzn-errortype"
	BedrockAccessDeniedError = "AccessDeniedException"
)

// BedrockModelFamily reports whether a Bedrock model id belongs to the family this
// provider entry serves, and what to tell the user when it does not.
//
// Bedrock model families use different request and response shapes, so each gets its own
// provider entry. Rejecting the wrong family here beats letting it sail through and fail
// mid-stream, after the call has already been billed.
func BedrockModelFamily(providerID, model string) (ok bool, hint string) {
	// Inference-profile ids look like "us.anthropic.claude-…" or "global.xai.grok-…";
	// the family is whatever follows the region prefix, or is the whole id when bare.
	family := model
	if idx := strings.IndexAny(model, "./"); idx >= 0 {
		family = model[idx+1:]
	}
	switch providerID {
	case "bedrock":
		return strings.HasPrefix(family, "anthropic."),
			`an Anthropic model, e.g. "us.anthropic.claude-sonnet-5"`
	case "bedrock-xai":
		return strings.HasPrefix(family, "xai."), `an xAI model, e.g. "us.xai.grok-4.6"`
	default:
		return true, ""
	}
}

// IsGeminiNative returns true if provider uses Gemini-native format.
func (p *ProviderConfig) IsGeminiNative() bool {
	// Cloud Code Assist speaks the same Gemini envelope with a different
	// wrapper, so it routes through the same native handler.
	return p.Format == "gemini-native" || p.Format == "gemini-cli"
}

// IsGeminiOpenAICompat returns true if provider is Gemini behind an
// OpenAI-compatible endpoint whose tool schema validation is as strict as the
// native one (e.g. the "gemini" provider at /v1beta/openai/chat/completions).
func (p *ProviderConfig) IsGeminiOpenAICompat() bool { return p.Format == "gemini-openai" }

// WithStaticHeader returns cfg with one static header set, copying the config
// and the header map so a shared catalog entry is never mutated. A header the
// config already carries is replaced in the copy.
func WithStaticHeader(cfg *ProviderConfig, name, value string) *ProviderConfig {
	if cfg == nil {
		return nil
	}
	cloned := *cfg
	cloned.StaticHeaders = make(map[string]string, len(cfg.StaticHeaders)+1)
	for k, v := range cfg.StaticHeaders {
		cloned.StaticHeaders[k] = v
	}
	cloned.StaticHeaders[name] = value
	return &cloned
}

// WithoutStaticHeader returns cfg with one static header removed, copying both
// the config and the map. It answers cfg unchanged when the header is absent,
// so the common path allocates nothing.
func WithoutStaticHeader(cfg *ProviderConfig, name string) *ProviderConfig {
	if cfg == nil {
		return nil
	}
	if _, present := cfg.StaticHeaders[name]; !present {
		return cfg
	}
	cloned := *cfg
	cloned.StaticHeaders = make(map[string]string, len(cfg.StaticHeaders)-1)
	for k, v := range cfg.StaticHeaders {
		if k != name {
			cloned.StaticHeaders[k] = v
		}
	}
	return &cloned
}

// modelsListURL is the OpenAI-compatible /v1/models endpoint of providers whose
// catalogue is fetched live for the dashboard's "Suggested free models" import.
// It is the same set upstream wires into PROVIDER_MODELS_CONFIG
// (src/app/api/providers/[id]/models/route.js, v0.5.91).
var modelsListURL = map[string]string{
	// free-pi publishes its catalog at /client-version rather than the standard
	// /v1/models shape. The suggested-models handler has a "free-pi" filter that
	// reads the `models` array from this response.
	"free-pi":     "https://api.freepi.ai/client-version",
	"tokenharbor": "https://tokenharbor.ai/v1/models",
	"dahl":        "https://inference.dahl.global/v1/models",
	"atria":       "https://api.atria-asi.ai/v1/models",
	"agnes":       "https://apihub.agnes-ai.com/v1/models",
	"bai":         "https://api.b.ai/v1/models",
	// Meta's Model API refuses /v1/models without the protocol version header,
	// so the live-catalog fetch carries it on top of the bearer token
	// (upstream PROVIDER_MODELS_CONFIG.muse).
	"muse": "https://api.meta.ai/v1/models",
	// SumoPod exposes the standard OpenAI /v1/models catalogue (auth required,
	// same contract as tokenharbor/dahl).
	"sumopod": "https://ai.sumopod.com/v1/models",
	"nous":    "https://inference-api.nousresearch.com/v1/models",
	// Command Code publishes its whole Provider API catalogue on the standard
	// OpenAI /v1/models shape, keyless: every id it sells, the free tiers
	// included (reflection/beam:free, stealth/glyph-cluster:free,
	// poolside/laguna-s-2.1-free) and the paid ones added since the registry
	// snapshot (minimax/minimax-m3.1-flash, z-ai/glm-5.3-flash, …). The
	// registry catalog is a fixed 22-model list, so without this entry the
	// dashboard cannot discover anything the snapshot predates.
	"commandcode": "https://api.commandcode.ai/provider/v1/models",
	// The documented Provider API entry reads the same keyless feed. It lists
	// every id the provider serves (97 at the 2026-11-11 snapshot), which is
	// what the generated catalogue in commandcode_goat_catalog.go was built
	// from; the live fetch is what keeps a new release discoverable.
	"commandcode-goat": "https://api.commandcode.ai/provider/v1/models",
	"cmc-goat":         "https://api.commandcode.ai/provider/v1/models",
	// Five more providers whose catalogue is reachable without a valid
	// credential, so the discovery path that fixed commandcode covers them
	// unchanged: "Check Latest Models", "Import from /models" and "Sync Models"
	// all read this one map.
	//
	// They split on whether the endpoint *validates* the bearer the handler
	// always sends, and the difference is only in how a revoked key reports:
	//
	//   - nvidia, ollama and openrouter answer 200 to any Authorization header,
	//     bogus token included, so discovery survives a revoked credential and
	//     still lists what the provider serves.
	//   - vercel-ai-gateway and chutes answer 200 with no header at all but 401
	//     as soon as one is sent, so a revoked key reports a failed fetch
	//     exactly like the keyed aggregators do.
	//
	// Either way a connection must exist first — writeConnectionModels refuses
	// a provider with no stored key before it dials anything.
	//
	// vercel-ai-gateway and chutes ship no static catalog at all (absent from
	// ProviderModels and from web/src/lib/models.ts), so before this entry the
	// dashboard could not list a single model for either. nvidia and ollama
	// carry 11 and 8 static rows against 84 and 23 live ones. openrouter
	// already had a web modelsFetcher for its free tier, but no backend entry,
	// so its "Check Latest Models" button never rendered.
	"vercel-ai-gateway": "https://ai-gateway.vercel.sh/v1/models",
	"chutes":            "https://llm.chutes.ai/v1/models",
	"nvidia":            "https://integrate.api.nvidia.com/v1/models",
	// Ollama's cloud library is not an OpenAI /v1/models endpoint: it answers
	// {models:[{name, model, …}]}. writeConnectionModels accepts either `data`
	// or `models`, and the dashboard falls back to the `model` field when `id`
	// is absent, so the shape needs no special case here.
	"ollama":     "https://ollama.com/api/tags",
	"openrouter": "https://openrouter.ai/api/v1/models",
	"hcnsec":     "https://api.hcnsec.cn/v1/models",
}

// modelsListHeaders carries the extra headers one live-catalogue endpoint
// needs beyond the connection's bearer token. Upstream keys the same values
// off PROVIDER_MODELS_CONFIG per provider (src/app/api/providers/[id]/models/
// route.js), which sets headers per entry — the flat Go map only has room for
// the ones that actually differ.
var modelsListHeaders = map[string]map[string]string{
	"muse": {"x-api-version": "1.0.0", "Content-Type": "application/json"},
}

// ModelsListHeaders returns the extra headers the live catalogue endpoint of a
// provider requires, or nil when it needs none. The map is shared by every
// request, so a caller must not mutate it.
func ModelsListHeaders(provider string) map[string]string {
	return modelsListHeaders[strings.ToLower(provider)]
}

// ModelsListURL returns the live catalogue endpoint for a provider, or "" when
// the provider has none.
func ModelsListURL(provider string) string {
	return modelsListURL[strings.ToLower(provider)]
}

// AnthropicBetaRedactThinking asks Anthropic to return thinking blocks as a
// signature only. That is right for clients that never render thinking, but it
// blanks the very summaries a client requested with
// `thinking.display: "summarized"`, so it is dropped per request when the body
// asks for them. Upstream: ANTHROPIC_BETA_REDACT_THINKING in
// open-sse/providers/shared.js.
const AnthropicBetaRedactThinking = "redact-thinking-2026-02-12"

// WithoutBetaFlag returns a copy of headers with one Anthropic-Beta flag
// removed. The registry's header map is shared by every request, so a
// request-scoped edit has to copy rather than mutate.
func WithoutBetaFlag(headers map[string]string, flag string) map[string]string {
	current, ok := headers["Anthropic-Beta"]
	if !ok {
		return headers
	}
	kept := make([]string, 0, 8)
	for _, existing := range strings.Split(current, ",") {
		if trimmed := strings.TrimSpace(existing); trimmed != "" && trimmed != flag {
			kept = append(kept, trimmed)
		}
	}
	res := make(map[string]string, len(headers))
	for k, v := range headers {
		res[k] = v
	}
	res["Anthropic-Beta"] = strings.Join(kept, ",")
	return res
}

// MergeAnthropicBeta unions any number of comma-separated beta flag lists into
// one de-duplicated header value, keeping the order they were seen in. The
// caller's own flags are merged in rather than dropped: a client asking for a
// beta the gateway does not list would otherwise be refused without ever being
// told why. Port of mergeAnthropicBeta in open-sse/providers/shared.js.
func MergeAnthropicBeta(values ...string) string {
	seen := make(map[string]bool, 8)
	merged := make([]string, 0, 8)
	for _, value := range values {
		for _, flag := range strings.Split(value, ",") {
			flag = strings.TrimSpace(flag)
			if flag == "" || seen[flag] {
				continue
			}
			seen[flag] = true
			merged = append(merged, flag)
		}
	}
	return strings.Join(merged, ",")
}

// WithHeader returns a copy of headers with one entry set. The registry's
// header map is shared by every request, so a request-scoped change has to
// copy rather than mutate — the same reason WithoutBetaFlag copies.
func WithHeader(headers map[string]string, key, value string) map[string]string {
	res := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		res[k] = v
	}
	res[key] = value
	return res
}

// MergeHeaderOverrides returns a copy of headers with the operator's
// per-provider overrides applied on top. It is the Go shape of upstream's
// `Object.assign(headers, providerOverrides.headers)`
// (decolua/9router v0.5.95, open-sse/executors/base.js:132) — an override
// wins over what the registry set, which is the whole point: the operator is
// correcting a header the gateway sends, not adding a second opinion.
//
// The registry's header map is shared by every request, so this copies rather
// than mutating, for the same reason WithHeader copies.
func MergeHeaderOverrides(headers, overrides map[string]string) map[string]string {
	if len(overrides) == 0 {
		return headers
	}
	res := make(map[string]string, len(headers)+len(overrides))
	for k, v := range headers {
		res[k] = v
	}
	for k, v := range overrides {
		res[k] = v
	}
	return res
}

// ApplyHeaderOverrides returns a copy of headers with the operator's overrides
// applied last, matching an existing name case-insensitively.
//
// MergeHeaderOverrides replaces by exact key, which is enough for the generic
// forward path because both sides spell the header the same way. An executor
// that assembles its own map is the different case: CodeBuddy writes
// `X-IDE-Type` while an operator's entry may be `x-ide-type`, and a
// case-sensitive set would leave both keys in the map, where which one wins
// depends on map iteration order. Matching the key already present keeps
// exactly one entry per name, which is what the operator's correction means.
func ApplyHeaderOverrides(headers, overrides map[string]string) map[string]string {
	if len(overrides) == 0 {
		return headers
	}
	res := make(map[string]string, len(headers)+len(overrides))
	for k, v := range headers {
		res[k] = v
	}
	for name, value := range overrides {
		applied := false
		for existing := range res {
			if strings.EqualFold(existing, name) {
				res[existing] = value
				applied = true
				break
			}
		}
		if !applied {
			res[name] = value
		}
	}
	return res
}

// KnownProviders maps provider IDs to their upstream configuration.
var KnownProviders = map[string]ProviderConfig{
	"openai": {
		BaseURL:    "https://api.openai.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"agnes": {
		BaseURL:    "https://apihub.agnes-ai.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// Muse — Meta's Model API. Dual auth upstream (Muse Code subscription
	// device-code key and a dev.meta.ai pay-as-you-go key); both ride the same
	// bearer transport, and only an account-issued (OAuth) key needs the
	// protocol version header. Every Muse Spark model declares
	// targetFormat "openai-responses" (see museModelFormats), so /v1/responses
	// is the transport the executor dials for this provider.
	"muse": {
		BaseURL:    "https://api.meta.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "openai-responses",
		StaticHeaders: map[string]string{
			"x-api-version": "1.0.0",
		},
	},
	// v1m System One — a calibrated decision engine, not a chat model. Its
	// two registry models carry kind "systemone", so the only endpoint it
	// answers is /v1/systemone. BaseURL is empty because the port has no
	// chat lane for this provider; an empty base never resolves a connection.
	"v1m": {
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SystemoneURL: "https://v1m.ir/v1/systemone",
	},
	// Nace Drex — decision models on the System One protocol, the same lane
	// shape as v1m: a state plus typed questions (noul / choice / score) in,
	// calibrated probabilities out. The lane forwards the body and the JSON
	// reply untouched, so a score answer's `legend` array and every
	// `confidence` reach the client as Drex returns them. drex-max also reads
	// a top-level `images` array; the text-only drex-v2.0 answers 422 when it
	// is non-empty, so nothing rewrites images here (upstream v0.5.112,
	// f7f6f5e; catalog verified live against console.nace.ai/v1/models).
	"nace": {
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SystemoneURL: "https://console.nace.ai/v1/systemone",
	},
	"anthropic": {
		BaseURL:    "https://api.anthropic.com/v1/messages",
		AuthHeader: "x-api-key",
		AuthScheme: "raw",
	},
	"dahl": {
		BaseURL:    "https://inference.dahl.global/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"bai": {
		BaseURL:    "https://api.b.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"atria": {
		BaseURL:    "https://api.atria-asi.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"deepseek": {
		BaseURL:    "https://api.deepseek.com/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// DeepSeek Web: the consumer chat site reached with the credential a browser
	// login leaves behind, mirrored from OmniRoute
	// open-sse/config/providers/registry/deepseek/web/index.ts. It is a distinct
	// deployment with its own credential and quota, so it is never aliased onto
	// the API-key `deepseek` above (AGENTS.md section 3.A). Unlike grok-web and
	// perplexity-web it does not send the pasted value as a raw cookie: the
	// userToken is exchanged for a short-lived Bearer access token first, which
	// is why it keeps the Authorization/bearer shape.
	"deepseek-web": {
		BaseURL:    "https://chat.deepseek.com/api/v0/chat/completion",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// SumoPod — Indonesian AI gateway (ai.sumopod.com), OpenAI-compatible
	// chat completions with 60+ models across Claude, Gemini, GPT, DeepSeek,
	// Qwen, GLM, Kimi, MiniMax, Seed, Grok, Hy and Mimo.
	"hcnsec": {
		BaseURL:        "https://api.hcnsec.cn/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
		TTSURL:         "https://api.hcnsec.cn/v1/audio/speech",
	},
	"sumopod": {
		BaseURL:    "https://ai.sumopod.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"groq": {
		BaseURL:    "https://api.groq.com/openai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"nvidia": {
		BaseURL:    "https://integrate.api.nvidia.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"openrouter": {
		BaseURL:        "https://openrouter.ai/api/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
		ImageURL:       "https://openrouter.ai/api/v1/images/generations",
		VideoURL:       "https://openrouter.ai/api/v1/videos",
		SystemoneURL:   "https://openrouter.ai/api/v1/systemone",
		StaticHeaders: map[string]string{
			"HTTP-Referer": "https://endpoint-proxy.local",
			"X-Title":      "Endpoint Proxy",
		},
	},
	"cerebras": {
		BaseURL:    "https://api.cerebras.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"together": {
		BaseURL:    "https://api.together.xyz/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"fireworks": {
		BaseURL:    "https://api.fireworks.ai/inference/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"opencode": {
		BaseURL:       "https://opencode.ai/inference/openai/v1/chat/completions",
		AuthHeader:    "Authorization",
		AuthScheme:    "bearer",
		DefaultAPIKey: "public",
		NoAuth:        true,
		SystemoneURL:  "https://opencode.ai/zen/v1/systemone",
		StaticHeaders: map[string]string{"x-opencode-client": "cli", "User-Agent": "opencode/latest/2.1.4/cli"},
	},
	// Pay-as-you-go lane (upstream open-sse/providers/registry/opencode-zen.js):
	// a key is required, and the same key answers /chat/completions, /messages
	// and /responses. NoAuth stays false so a connection with no key is refused
	// instead of silently falling back to the free tier's "public" placeholder.
	"opencode-zen": {
		BaseURL:      "https://opencode.ai/zen/v1/chat/completions",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		UsageURL:     "https://opencode.ai/zen/v1/usage",
		SystemoneURL: "https://opencode.ai/zen/v1/systemone",
		StaticHeaders: map[string]string{
			"x-opencode-client": "desktop",
			"User-Agent":        "opencode/1.19.4",
		},
	},
	// Open Design OpenDesign Cloud (open-design.ai) / AMR:
	// https://open-design.ai/amr. Two planes on two hosts: model traffic rides
	// the runtime key (`sk-amr-…`) at https://amr-link.open-design.ai/v1 on the
	// lane each model declares (chat completions default; Responses for
	// claude-haiku-5.5 / deepseek-v4-pro; Claude Messages for glm-5.3-flash),
	// while plan/wallet/allowance read from https://amr-api.open-design.ai on the
	// control key (`vela_ctrl_…`). ConnectionData.APIKey holds whichever
	// credential was pasted; a pasted `vela_ctrl_…` value is a control key and
	// rides no model request. The control key (PSD `controlKey`) and the read
	// workspace id travel in ProviderSpecificData.
	"opendesign": {
		BaseURL:    "https://amr-link.open-design.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// Quota reads live on the control plane, not the model plane: the
		// dashboard fetcher builds it from the control host explicitly (it is
		// never derived from this BaseURL).
		StaticHeaders: map[string]string{
			"User-Agent": "9router-go",
		},
	},
	"gemini": {
		BaseURL:    "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "gemini-openai",
	},
	// Gemini Web: gemini.google.com reached directly over HTTP, the way the
	// page's own JavaScript reaches it. This was never an API — but it is an
	// HTTP surface, and the executor drives it without a browser.
	//
	// NoAuth because the site answers an anonymous visitor: one model is served
	// with no credential at all. A pasted __Secure-1PSID cookie is honored when
	// one is configured, and the only thing it buys is the choice of model — an
	// anonymous session is served one, a signed-in one several. Requiring a
	// cookie would turn a plug-and-play provider into one that is not, for no
	// gain.
	"gemini-web": {
		BaseURL:       "https://gemini.google.com/app",
		AuthHeader:    "Authorization",
		AuthScheme:    "bearer",
		DefaultAPIKey: "anonymous",
		NoAuth:        true,
	},
	"antigravity": {
		BaseURL:    "https://daily-cloudcode-pa.googleapis.com",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "gemini-native",
	},
	"github": {
		BaseURL:    "https://api.githubcopilot.com/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// CLI identity, not the VS Code extension identity: Copilot exposes a
		// wider entitled catalogue to `copilot-developer-cli` than to
		// `vscode-chat`, so the old headers imported fewer models than the
		// account owns and advertised ones it is not entitled to. See
		// GitHubCopilotChatHeaders for why the header set is exactly the CLI's.
		StaticHeaders: GitHubCopilotChatHeaders("", ""),
	},
	"mistral": {
		BaseURL:    "https://api.mistral.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"perplexity": {
		BaseURL:    "https://api.perplexity.ai/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"xai": {
		BaseURL:    "https://api.x.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://api.x.ai/v1/images/generations",
		VideoURL:   "https://api.x.ai/v1/videos",
	},
	"cohere": {
		BaseURL:    "https://api.cohere.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// Ollama Cloud, not a self-hosted daemon. This entry used to carry
	// http://localhost:11434, which sent every ollama.com API-key connection to
	// a loopback port that only exists on a machine running `ollama serve`
	// (#192). Upstream keeps the two apart as well: registry ollama.js dials
	// ollama.com and only ollama-local.js points at 11434.
	//
	// ollama.com serves the OpenAI-compatible lane at /v1, verified live: an
	// unknown path 404s, /v1/models answers 200, and a bad key draws a 401 with
	// an OpenAI-shaped error body. That is the lane ForwardOpenAI already speaks,
	// so the fix needs no native-translator port.
	"ollama": {
		BaseURL:      "https://ollama.com/v1/chat/completions",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		FetchURL:     "https://ollama.com/api/web_fetch",
		FetchMethod:  "POST",
		SystemoneURL: "https://ollama.com/v1/systemone",
	},
	"siliconflow": {
		BaseURL:        "https://api.siliconflow.com/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
	},
	"sensenova": {
		BaseURL:    "https://token.sensenova.cn/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://token.sensenova.cn/v1/images/generations",
	},
	"sensenova-intl": {
		// International site host (upstream registry/sensenova-intl.js
		// transport + imageConfig). China keys answer 401 here and vice versa.
		BaseURL:    "https://token.sensenova.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://token.sensenova.ai/v1/images/generations",
	},
	"synthetic": {
		// Upstream registry/synthetic.js transport. /openai/v1/models is public,
		// so validation must hit /v2/quotas (validate.go case "synthetic"), not
		// the derived /models URL.
		BaseURL:    "https://api.synthetic.new/openai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"cloudflare-ai": {
		BaseURL:        "https://api.cloudflare.com/client/v4/accounts/{accountId}/ai/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
		SystemoneURL:   "https://api.cloudflare.com/client/v4/accounts/{accountId}/ai/run/{model}",
	},
	"mimo-free": {
		BaseURL:       "https://api.xiaomimimimo.com/api/free-ai/openai/chat",
		AuthHeader:    "Authorization",
		AuthScheme:    "bearer",
		DefaultAPIKey: "mimo-dynamic",
		NoAuth:        true,
		Hidden:        true,
	},
	"blackbox": {
		BaseURL:        "https://api.blackbox.ai/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
	},
	"featherless": {
		BaseURL:    "https://api.featherless.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"hyperbolic": {
		BaseURL:    "https://api.hyperbolic.xyz/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"kilocode": {
		BaseURL:    "https://api.kilo.ai/api/openrouter/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"nanobanana": {
		BaseURL:    "https://api.nanobananaapi.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"opencode-go": {
		BaseURL:    "https://opencode.ai/inference/go/openai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"venice": {
		BaseURL:        "https://api.venice.ai/api/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
	},
	"vercel-ai-gateway": {
		BaseURL:        "https://ai-gateway.vercel.sh/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
	},
	"volcengine-ark": {
		BaseURL:    "https://ark.cn-beijing.volces.com/api/coding/v3/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"xiaomi-mimo": {
		BaseURL:    "https://api.xiaomimimo.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"xiaomi-tokenplan": {
		BaseURL:    "https://token-plan-sgp.xiaomimimo.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"chutes": {
		BaseURL:    "https://llm.chutes.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"cline": {
		BaseURL:    "https://api.cline.bot/api/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// No StaticHeaders: the 9Router client identity (upstream
		// buildClineHeaders) carries the linked version, which a registry
		// literal cannot see (import cycle). getProviderConfig injects it
		// per request via ClineIdentityHeaders.
	},
	"alicode": {
		BaseURL:    "https://coding.dashscope.aliyuncs.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// Upstream registers the preserveCacheControl quirk for the alicode
		// family: these gateways answer 400 when the cache_control markers are
		// stripped from the content blocks.
		PreserveCacheControl: true,
	},
	"alicode-intl": {
		// Coding Plan keys live on the coding-intl host; dashscope-intl is the
		// Model Studio (alims-intl) host and rejects them
		// (upstream registry/alicode-intl.js:17).
		BaseURL:              "https://coding-intl.dashscope.aliyuncs.com/v1/chat/completions",
		AuthHeader:           "Authorization",
		AuthScheme:           "bearer",
		PreserveCacheControl: true,
	},
	"byteplus": {
		BaseURL:    "https://ark.ap-southeast.bytepluses.com/api/coding/v3/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"codebuddy-cn": {
		BaseURL:        "https://copilot.tencent.com/v2/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
		StaticHeaders: map[string]string{
			"User-Agent":          "CLI/2.133.1 CodeBuddy/2.133.1",
			"X-Product":           "SaaS",
			"X-IDE-Type":          "CLI",
			"X-IDE-Name":          "CLI",
			"X-IDE-Version":       "2.133.1",
			"X-Domain":            "www.codebuddy.cn",
			"x-requested-with":    "XMLHttpRequest",
			"x-codebuddy-request": "1",
		},
	},
	"codebuddy-intl": {
		BaseURL:        "https://www.codebuddy.ai/v2/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
		StaticHeaders: map[string]string{
			"User-Agent":          "CLI/2.108.1 CodeBuddy/2.108.1",
			"X-Product":           "SaaS",
			"X-IDE-Type":          "CLI",
			"X-IDE-Name":          "CLI",
			"x-requested-with":    "XMLHttpRequest",
			"x-codebuddy-request": "1",
		},
	},
	"gitlab": {
		BaseURL:    "https://gitlab.com/api/v4/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Hidden:     true,
	},
	"glm-cn": {
		BaseURL:    "https://open.bigmodel.cn/api/coding/paas/v4/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"glm": {
		BaseURL:    "https://api.z.ai/api/coding/paas/v4/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// zcode: ZCode start-plan lane. Auth is the plan JWT stored on each
	// connection (device-flow login), never a shared key — the same shape as
	// kimi and muse. Format=claude: the plan endpoint speaks Anthropic Messages,
	// so the dispatcher converts OpenAI bodies and flags the reply lane.
	"zcode": {
		BaseURL: "https://zcode.z.ai/api/v1/zcode-plan/anthropic/v1/messages",
		Format:  FormatClaude,
	},
	"kimchi": {
		BaseURL:    "https://llm.kimchi.dev/openai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"User-Agent": "kimchi/0.1.50",
		},
	},
	"iflow": {
		BaseURL:        "https://apis.iflow.cn/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
		Hidden:         true,
	},
	"kenari": {
		BaseURL:    "https://kenari.id/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"alitp-intl": {
		// Token Plan is served from the .maas host under the compatible-mode
		// path, not the bare /v1 path (upstream registry/alitp-intl.js:23).
		BaseURL: "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1/chat/completions",
		// Second lane on the same key: the Anthropic-shaped endpoint from
		// upstream's transports[] entry of format "claude". A /v1/messages
		// request is dialled here and keeps the caller's Claude body.
		ClaudeMessagesURL:    "https://token-plan.ap-southeast-1.maas.aliyuncs.com/apps/anthropic/v1/messages",
		AuthHeader:           "Authorization",
		AuthScheme:           "bearer",
		PreserveCacheControl: true,
	},
	"qwencloud": {
		BaseURL:              "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1/chat/completions",
		ValidateURL:          "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1/models",
		AuthHeader:           "Authorization",
		AuthScheme:           "bearer",
		Format:               "openai",
		PreserveCacheControl: true,
	},
	"autoclaw": {
		BaseURL:    "https://autoglm-api.autoglm.ai",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "openai",
	},
	"fish-audio": {
		BaseURL:    "https://api.fish.audio/v1/tts",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},

	"nebius": {
		BaseURL:    "https://api.studio.nebius.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"nous": {
		BaseURL:    "https://inference-api.nousresearch.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"minimax": {
		BaseURL:               "https://api.minimax.io/v1/chat/completions",
		AuthHeader:            "Authorization",
		AuthScheme:            "bearer",
		RequireClaudeToolType: true,
	},
	"kimi": {
		BaseURL:    "https://api.kimi.com/coding/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"clinepass": {
		BaseURL:    "https://api.cline.bot/api/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// No StaticHeaders: see "cline" above.
	},
	"perplexity-agent": {
		BaseURL:    "https://api.perplexity.ai/v1/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "openai-responses",
	},
	"commandcode": {
		BaseURL:    "https://api.commandcode.ai/alpha/generate",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			// Static identity headers of command-code@1.88.5
			// buildCommandAuthHeaders() (upstream decolua/9router b1effa03,
			// version aligned to CLI v1.88.5 in decolua/9router@b114fa9f).
			"User-Agent":             "cli",
			"x-command-code-version": "1.88.5",
			"x-cli-environment":      "production",
			"x-cli-surface":          "cli",
			"x-taste-learning":       "false",
		},
	},
	// Command Code's documented Provider API (commandcode.ai/docs/provider):
	// standard OpenAI Chat/Responses and Anthropic Messages lanes on one bearer,
	// no CLI identity spoofing. It is a separate entry from `commandcode`
	// because both product surfaces exist on the same host and key, but only
	// this one follows the published schemas. The executor picks the lane from
	// the model's supported_endpoints (commandcode_goat_catalog.go); BaseURL is
	// the shared /provider/v1 prefix.
	"commandcode-goat": {
		BaseURL:       "https://api.commandcode.ai/provider/v1/chat/completions",
		AuthHeader:    "Authorization",
		AuthScheme:    "bearer",
		SystemoneURL:  "https://api.commandcode.ai/provider/v1/systemone",
		SystemonePath: "/systemone",
	},
	"ollama-local": {
		BaseURL:       "http://localhost:11434/v1/chat/completions",
		AuthHeader:    "Authorization",
		AuthScheme:    "bearer",
		LocalByDesign: true,
		// Phonon speech synthesis: the OpenAI-compatible /v1/audio/speech
		// endpoint on the local daemon (upstream ollama-local.js ttsConfig,
		// commit 31a9d262). Used when the connection has no custom base URL.
		TTSURL:       "http://localhost:11434/v1/audio/speech",
		SystemoneURL: "http://localhost:11434/v1/systemone",
		// Saved host (providerSpecificData.baseUrl) is joined with this path.
		SystemonePath: "/v1/systemone",
	},
	"minimax-cn": {
		BaseURL:               "https://api.minimaxi.com/v1/chat/completions",
		AuthHeader:            "Authorization",
		AuthScheme:            "bearer",
		RequireClaudeToolType: true,
	},
	// MiniMax Code (mcode) — the coding-subscription credits lane, served as a
	// provider. Anthropic Messages on MiniMax's agent gateway, signed in with
	// MiniMax Code's own OAuth device flow (PKCE S256, client mcode-public) but
	// with tokens of our own: ~/.minimax is never touched, so a sign-in here
	// neither signs the CLI out nor collides with another account.
	//
	// Global is the same protocol on different hosts, and sign-ins are per
	// site — an account on agent.minimax.cn says nothing about
	// agent.minimax.io. The two are never aliased onto each other
	// (AGENTS.md §3.A). Port of upstream decolua/9router registry
	// minimax-code.js / minimax-code-global.js.
	"minimax-code": {
		BaseURL:               "https://agent.minimax.cn/mavis/api/v1/llm/v1/messages",
		AuthHeader:            "Authorization",
		AuthScheme:            "bearer",
		ThinkingFormat:        "claude-adaptive",
		Format:                "claude",
		RequireClaudeToolType: true,
		StaticHeaders: map[string]string{
			"User-Agent":       "MiniMaxAgent",
			"X-Mavis-Agent-Id": "main",
			// MiniMax requires the anthropic-version header on its Messages
			// endpoint; the bearer carries the real credential.
			"anthropic-version": "2023-06-01",
		},
	},
	"minimax-code-global": {
		BaseURL:               "https://agent.minimax.io/mavis/api/v1/llm/v1/messages",
		AuthHeader:            "Authorization",
		AuthScheme:            "bearer",
		ThinkingFormat:        "claude-adaptive",
		Format:                "claude",
		RequireClaudeToolType: true,
		StaticHeaders: map[string]string{
			"User-Agent":        "MiniMaxAgent",
			"X-Mavis-Agent-Id":  "main",
			"anthropic-version": "2023-06-01",
		},
	},
	"kimi-coding": {
		BaseURL:    "https://api.kimi.com/coding/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"claude": {
		BaseURL:    "https://api.anthropic.com/v1/messages",
		AuthHeader: "x-api-key",
		AuthScheme: "raw",
		StaticHeaders: map[string]string{
			"anthropic-version":                         "2023-06-01",
			"Anthropic-Beta":                            "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,context-management-2025-06-27,prompt-caching-scope-2026-01-05,advanced-tool-use-2025-11-20,effort-2025-11-24,structured-outputs-2025-12-15,fast-mode-2026-02-01,redact-thinking-2026-02-12,token-efficient-tools-2026-03-28,extended-cache-ttl-2025-04-11,thinking-display-updates-2026-08-18,inline-tools-2026-09-15,context-1m-2025-08-07,web-search-2025-03-05,tool-search-tool-2025-10-19,task-budgets-2026-03-13,cache-keepalive-2026-09-03,thinking-resumption-2026-07-17,thinking-token-count-2026-05-13,afk-mode-2026-01-31,advisor-tool-2026-03-01,cache-diagnosis-2026-04-07,files-api-2025-04-14,environments-2025-11-01,tool-provenance-2026-10-26,per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01,server-side-fallback-2026-06-01,program-use-case-ids-2026-09-17,server-side-fallback-2026-07-01,fallback-credit-2026-06-01,auto-mode-classifier-2026-07-16,claude-code-side-query-2026-09-29,dangerous-tool-use-2026-09-03,thinking-binding-controls-2026-08-01,message-threads-2026-08-12,mid-conversation-system-clear-at-2026-08-21",
			"Anthropic-Dangerous-Direct-Browser-Access": "true",
			"User-Agent":                                "claude-cli/2.1.322 (external, sdk-cli)",
			"X-App":                                     "cli",
			"X-Stainless-Helper-Method":                 "stream",
			"X-Stainless-Retry-Count":                   "0",
		},
	},
	"codex": {
		BaseURL:    "https://chatgpt.com/backend-api/codex/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"originator": "codex_cli_rs",
			"User-Agent": CodexCLIUserAgent,
			// Upstream sends `version` next to the User-Agent; the codex
			// backend gates newer models on the pair.
			"version": CodexCLIVersionHeader,
		},
	},
	"grok-cli": {
		BaseURL:    "https://cli-chat-proxy.grok.com/v1/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"kiro": {
		BaseURL:    "https://q.us-east-1.amazonaws.com/generateAssistantResponse",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// The Kiro envelope carries the effort in its own schema, not in a body
		// field. Declaring the format keeps the pass from forwarding a
		// reasoning dialect the envelope does not carry.
		ThinkingFormat: "kiro",
	},
	"bedrock": {
		// The executor substitutes the region per request and signs each request with
		// SigV4, so AuthHeader/AuthScheme are absent by design: there is no static
		// bearer token to configure.
		BaseURL: "https://bedrock-runtime.{region}.amazonaws.com",
		// Anthropic models on Bedrock take the Anthropic Messages body verbatim, so the
		// existing claude translators are reused rather than a Bedrock-specific pair.
		Format:              "claude",
		UpstreamIsAnthropic: true,
	},
	"bedrock-xai": {
		// Same credential story, but no Format: Grok on Bedrock speaks OpenAI Chat
		// Completions, so the standard openai wire applies and the response needs no
		// translation.
		BaseURL: "https://bedrock-runtime.{region}.amazonaws.com",
	},
	"elevenlabs": {
		BaseURL:    "https://api.elevenlabs.io",
		AuthHeader: "xi-api-key",
		AuthScheme: "raw",
		TTSURL:     "https://api.elevenlabs.io/v1/text-to-speech",
		// Scribe STT is a multipart endpoint with its own auth header and its own
		// render formats, so it cannot ride the OpenAI-compatible transcriptions
		// lane the rest of the media handlers use.
		STTURL:    "https://api.elevenlabs.io/v1/speech-to-text",
		VoicesURL: "https://api.elevenlabs.io/v1/voices",
	},
	"deepgram": {
		BaseURL:    "https://api.deepgram.com",
		AuthHeader: "token",
		AuthScheme: "raw",
		STTURL:     "https://api.deepgram.com/v1/listen",
	},
	"assemblyai": {
		BaseURL:    "https://api.assemblyai.com",
		AuthHeader: "Authorization",
		AuthScheme: "raw",
		STTURL:     "https://api.assemblyai.com/v2/transcript",
	},
	"stability-ai": {
		BaseURL:    "https://api.stability.ai",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://api.stability.ai/v2beta/stable-image/generate",
	},
	"black-forest-labs": {
		BaseURL:    "https://api.bfl.ai",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://api.bfl.ai/v1",
	},
	"fal-ai": {
		BaseURL:    "https://queue.fal.run",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://queue.fal.run",
	},
	"recraft": {
		BaseURL:       "https://external.api.recraft.ai",
		AuthHeader:    "Authorization",
		AuthScheme:    "bearer",
		DefaultAPIKey: "public",
		ImageURL:      "https://external.api.recraft.ai/v1/images/generations",
	},
	"azure": {
		BaseURL:    "",
		AuthHeader: "api-key",
		AuthScheme: "raw",
	},
	"jina-reader": {
		BaseURL:     "https://r.jina.ai",
		AuthHeader:  "Authorization",
		AuthScheme:  "bearer",
		FetchURL:    "https://r.jina.ai",
		FetchMethod: "GET",
	},
	"firecrawl": {
		// Firecrawl serves .dev, not .com; upstream hits
		// https://api.firecrawl.dev/v1/scrape (registry/firecrawl.js:20).
		BaseURL:    "https://api.firecrawl.dev/v1",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		FetchURL:   "https://api.firecrawl.dev/v1/scrape",
	},
	"freebuff": {
		BaseURL:    "https://www.codebuff.com/api/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"User-Agent": "ai-sdk/openai-compatible/1.0/codebuff",
		},
	},

	"aws-polly": {
		BaseURL:    "https://polly.us-east-1.amazonaws.com/v1/speech",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"brave-search": {
		BaseURL:      "https://api.search.brave.com/res/v1/web/search",
		AuthHeader:   "X-Subscription-Token",
		AuthScheme:   "raw",
		SearchURL:    "https://api.search.brave.com/res/v1/web/search",
		SearchMethod: "GET",
	},
	"cartesia": {
		BaseURL:    "https://api.cartesia.ai/tts/bytes",
		AuthHeader: "x-api-key",
		AuthScheme: "raw",
		TTSURL:     "https://api.cartesia.ai/tts/bytes",
		Hidden:     true,
	},
	"exa": {
		BaseURL:      "https://api.exa.ai/search",
		AuthHeader:   "x-api-key",
		AuthScheme:   "raw",
		SearchURL:    "https://api.exa.ai/search",
		SearchMethod: "POST",
		FetchURL:     "https://api.exa.ai/contents",
		FetchMethod:  "POST",
	},
	"huggingface": {
		// The legacy api-inference.huggingface.co host is gone; upstream
		// open-sse/providers/registry/huggingface.js:64-99 routes everything
		// through the Inference Providers router.
		BaseURL:    "https://router.huggingface.co",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://router.huggingface.co",
		STTURL:     "https://router.huggingface.co/hf-inference/models",
	},
	"inworld": {
		BaseURL:    "https://api.inworld.ai/tts/v1/voice",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		TTSURL:     "https://api.inworld.ai/tts/v1/voice",
	},
	"jina-ai": {
		BaseURL:    "https://api.jina.ai/v1/embeddings",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"linkup": {
		BaseURL:      "https://api.linkup.so/v1/search",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://api.linkup.so/v1/search",
		SearchMethod: "POST",
	},
	// Perplexity Web (Pro/Max): cookie site with no executor behind it yet —
	// upstream parks it the same way (serviceKinds: [], "the code and saved
	// connections remain intact"), so the cookie probe and any stored
	// connection keep working while it stays out of the lists a person scans.
	"perplexity-web": {
		BaseURL:    "https://www.perplexity.ai/rest/sse/perplexity_ask",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Hidden:     true,
	},
	"playht": {
		BaseURL:    "https://api.play.ht/api/v2/tts/stream",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		TTSURL:     "https://api.play.ht/api/v2/tts/stream",
		Hidden:     true,
	},
	// TinyFish — one x-api-key credential behind two separate hosts (search
	// and fetch), which is why BaseURL is a non-endpoint root here: appending
	// /v1/search to it would hit a host that does not serve search.
	"tinyfish": {
		BaseURL:      "https://api.tinyfish.ai",
		AuthHeader:   "x-api-key",
		AuthScheme:   "raw",
		FetchURL:     "https://api.fetch.tinyfish.ai",
		FetchMethod:  "POST",
		SearchURL:    "https://api.search.tinyfish.ai",
		SearchMethod: "GET",
	},
	"keenable": {
		BaseURL:      "https://api.keenable.ai",
		AuthHeader:   "X-API-Key",
		AuthScheme:   "raw",
		NoAuth:       true,
		FetchURL:     "https://api.keenable.ai/v1/fetch",
		FetchMethod:  "GET",
		SearchURL:    "https://api.keenable.ai/v1/search",
		SearchMethod: "POST",
	},
	"specstream": {
		BaseURL:      "https://api.specstream.ai/v1/web-search",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://api.specstream.ai/v1/web-search",
		SearchMethod: "GET",
	},
	"runwayml": {
		BaseURL:    "https://api.dev.runwayml.com/v1",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://api.dev.runwayml.com/v1",
	},
	"searchapi": {
		BaseURL:      "https://www.searchapi.io/api/v1/search",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://www.searchapi.io/api/v1/search",
		SearchMethod: "GET",
	},
	"serper": {
		BaseURL:      "https://google.serper.dev",
		AuthHeader:   "x-api-key",
		AuthScheme:   "raw",
		SearchURL:    "https://google.serper.dev/search",
		SearchMethod: "POST",
	},
	"tavily": {
		BaseURL:      "https://api.tavily.com/search",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://api.tavily.com/search",
		SearchMethod: "POST",
		FetchURL:     "https://api.tavily.com/extract",
		FetchMethod:  "POST",
	},
	"xquik": {
		BaseURL:      "https://xquik.com/api/v1/x/tweets/search",
		AuthHeader:   "x-api-key",
		AuthScheme:   "raw",
		SearchURL:    "https://xquik.com/api/v1/x/tweets/search",
		SearchMethod: "GET",
	},
	"ollama-search": {
		BaseURL:      "https://ollama.com/api/web_search",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://ollama.com/api/web_search",
		SearchMethod: "POST",
	},
	"zai-search": {
		BaseURL:      "https://api.z.ai/api/mcp/web_search",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://api.z.ai/api/mcp/web_search",
		SearchMethod: "POST",
	},
	"vertex": {
		BaseURL:    "https://aiplatform.googleapis.com/v1",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"vertex-partner": {
		BaseURL:    "https://aiplatform.googleapis.com/v1",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"voyage-ai": {
		BaseURL:    "https://api.voyageai.com/v1/embeddings",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"youcom": {
		BaseURL:      "https://ydc-index.io/v1/search",
		AuthHeader:   "x-api-key",
		AuthScheme:   "raw",
		SearchURL:    "https://ydc-index.io/v1/search",
		SearchMethod: "GET",
	},
	"qoder": {
		BaseURL:    "https://api3.qoder.sh/algo/api/v2/service/pro/sse/agent_chat_generation",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// Qoder CN is a distinct deployment with its own gateway and credentials.
	// It is never aliased onto qoder (AGENTS.md section 3.A).
	"qoder-cn": {
		BaseURL:    "https://gateway.qoder.com.cn/algo/api/v2/service/pro/sse/agent_chat_generation",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// Qoder Teams is a third, strictly separate deployment: its own gateway,
	// its own credentials, and its own organization identity. It is never
	// aliased onto qoder or qoder-cn (AGENTS.md section 3.A).
	"qoder-team": {
		BaseURL:    "https://gateway.qoder.com.cn/algo/api/v2/service/pro/sse/agent_chat_generation",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"grok-web": {
		BaseURL:    "https://grok.com/rest/app-chat/conversations/new",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// UC web (uncensored.com persona): image + video over the un-metered
	// internal API; the credential is the full uncensored.com Cookie header
	// and every request mints a short-lived Clerk session from __client.
	"uc-web": {
		BaseURL:    "https://internal.chatuncensored.ai",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// veoaifree.com free tier: WordPress AJAX, no credentials (~6 requests
	// per hour per IP); image and video lanes are executor-driven.
	"veoaifree-web": {
		BaseURL:    "https://veoaifree.com",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		NoAuth:     true,
	},

	"sdwebui": {
		BaseURL:  "http://localhost:7860/sdapi/v1/txt2img",
		NoAuth:   true,
		ImageURL: "http://localhost:7860/sdapi/v1/txt2img",
	},
	"searxng": {
		BaseURL:      "http://localhost:4000/search",
		NoAuth:       true,
		SearchURL:    "http://localhost:4000/search",
		SearchMethod: "GET",
	},
	"comfyui": {
		BaseURL:  "http://localhost:8188",
		NoAuth:   true,
		ImageURL: "http://localhost:8188",
	},
	"tortoise": {
		BaseURL: "http://localhost:5000/api/tts",
		NoAuth:  true,
		TTSURL:  "http://localhost:5000/api/tts",
		Hidden:  true,
	},
	"coqui": {
		BaseURL: "http://localhost:5002/api/tts",
		NoAuth:  true,
		TTSURL:  "http://localhost:5002/api/tts",
		Hidden:  true,
	},
	"edge-tts": {
		BaseURL: "",
		NoAuth:  true,
	},
	"google-tts": {
		BaseURL: "",
		NoAuth:  true,
	},
	"local-device": {
		BaseURL: "",
		NoAuth:  true,
	},
	"topaz": {
		BaseURL:    "https://api.topaz.sh",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"cursor": {
		BaseURL:    "https://api2.cursor.sh",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"gemini-cli": {
		// Cloud Code Assist speaks the Gemini envelope: the body is
		// {project, model, request} and the path is :generateContent on the
		// v1internal root. Without the format marker a request fell through to
		// ForwardOpenAI and POSTed an OpenAI body at cloudcode-pa, which that
		// endpoint cannot answer.
		BaseURL:    "https://cloudcode-pa.googleapis.com/v1internal",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "gemini-cli",
	},
	"google-pse": {
		BaseURL:      "https://www.googleapis.com/customsearch/v1",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://www.googleapis.com/customsearch/v1",
		SearchMethod: "GET",
	},
	"alims-intl": {
		BaseURL:              "https://dashscope-intl.aliyuncs.com/compatible-mode/v1/chat/completions",
		AuthHeader:           "Authorization",
		AuthScheme:           "bearer",
		PreserveCacheControl: true,
	},
	"api-airforce": {
		BaseURL:    "https://api.airforce/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"HTTP-Referer": "https://endpoint-proxy.local",
			"X-Title":      "Endpoint Proxy",
		},
	},
	"baidu": {
		BaseURL:    "https://qianfan.baidubce.com/v2/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"daoxe": {
		BaseURL:    "https://api.daoxe.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"bazaarlink": {
		BaseURL:    "https://bazaarlink.ai/api/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"bluesminds": {
		BaseURL:    "https://api.bluesminds.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Hidden:     true,
	},
	"devin-cli": {
		BaseURL:    "devin://acp/stdio",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// agy-acp: no HTTP endpoint — the executor spawns the official agy CLI
	// and speaks ACP over stdio. Kept separate from antigravity (HTTP).
	"agy-acp": {
		BaseURL:    "agy-acp://acp/stdio",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"kilo-gateway": {
		BaseURL:    "https://api.kilo.ai/api/gateway/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"llm7": {
		BaseURL:    "https://api.llm7.io/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"morph": {
		BaseURL:    "https://api.morphllm.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"nan": {
		BaseURL:    "https://api.nan.builders/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"openadapter": {
		BaseURL:    "https://api.openadapter.in/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"poolside": {
		BaseURL:    "https://inference.poolside.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"sambanova": {
		BaseURL:    "https://api.sambanova.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Hidden:     true,
	},
	"tencent": {
		BaseURL:    "https://api.hunyuan.cloud.tencent.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"tokenharbor": {
		BaseURL:    "https://tokenharbor.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"tokenrouter": {
		BaseURL:        "https://api.tokenrouter.com/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "tokenrouter",
	},
	"trae": {
		BaseURL:    "https://core-normal.trae.ai/api/remote/v1",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"X-Trae-Client-Type":     "web",
			"X-Preferenced-Language": "en",
			"Referer":                "https://solo.trae.ai/",
		},
	},
	"windsurf": {
		BaseURL:    "https://server.codeium.com/exa.language_server_pb.LanguageServerService/GetChatMessage",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"Content-Type": "application/grpc-web+proto",
			"Accept":       "application/grpc-web+proto",
			"X-Grpc-Web":   "1",
		},
	},
	"zed": {
		BaseURL:    "https://cloud.zed.dev/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"content-type": "application/json",
		},
	},
	// Free-pi — the free, ad-funded distribution of the `pi` coding agent
	// (dennisonbertram/free-pi-cli). Its upstream is plain [OI] Chat
	// Completions behind a Bearer JWT, so the transport looks ordinary; what
	// is not ordinary is session identity. Every request must carry a stable
	// `x-session-id`, and the account tolerates only a handful of concurrent
	// sessions (hungkevin/free-pi-cli-proxy server.mjs:958 pins the cap at 4;
	// we deliberately occupy one — see internal/proxy/executor/free_pi.go).
	//
	// Neither header can live in StaticHeaders: x-session-id is derived per
	// account and x-client-version is refreshed from GET /client-version, so
	// both are applied by the executor rather than the shared passthrough.
	// The auth pair is the ordinary bearer one, which is what makes the JWT a
	// drop-in credential for the existing connection store.
	"free-pi": {
		BaseURL:    "https://api.freepi.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// free-pi binds a conversation to the account that opened it: a later
		// turn from another account is refused with "This conversation belongs
		// to another free-pi account." Rotating the session id cannot help —
		// the account itself is what is different.
		BindsConversations: true,
	},
	"atmorouter": {
		BaseURL:    "https://atmorouter.dev/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"runcrate": {
		BaseURL:    "https://api.runcrate.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// DeepRelay — pay-per-token serverless inference (api.deeprelay.ai/v1).
	// Chat completions, embeddings, image and video are all OpenAI-shaped on
	// /v1, so ForwardOpenAI serves them. The wallet sits on
	// GET /v1/billing/balance (used by the usage fetcher and the key probe).
	"deeprelay": {
		BaseURL:    "https://api.deeprelay.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
}

// RetryableStatusCodes are HTTP status codes that trigger account fallback.
var RetryableStatusCodes = map[int]bool{
	http.StatusUnauthorized:       true, // 401
	http.StatusPaymentRequired:    true, // 402 (insufficient funds on paid models)
	http.StatusForbidden:          true, // 403 (Gemini/antigravity daily-quota errors can come as 403)
	http.StatusTooManyRequests:    true, // 429
	http.StatusBadGateway:         true, // 502
	http.StatusServiceUnavailable: true, // 503
	http.StatusGatewayTimeout:     true, // 504
}

// RetryModelScopedError reports whether a failure outside
// RetryableStatusCodes still carries a model-scoped verdict that the caller
// must act on: lock this provider/model pair and leave the credential alone.
// NVIDIA NIM answers 400 "degraded" for an unhealthy cluster behind one model
// (upstream decolua@2275bc0d) — a 400 is otherwise request-scoped, so without
// this the degraded model is re-dialled on every request and the account is
// never told the cluster is sick. Keyed off the rule table, not off a
// provider literal, so any provider-scoped modelScoped rule gets the same
// handling.
func RetryModelScopedError(statusCode int, errorText, provider string) bool {
	return ClassifyErrorForProvider(statusCode, errorText, 0, provider).ModelScoped
}

// PreservesCacheControl reports whether a provider keeps the cache_control
// markers on its content blocks (upstream's quirks.preserveCacheControl).
func PreservesCacheControl(provider string) bool {
	if cfg, ok := KnownProviders[provider]; ok {
		return cfg.PreserveCacheControl
	}
	return false
}

// StrictReasoningRemoving reports whether a provider rejects unknown
// assistant-message reasoning fields echoed on history (upstream
// paramSupport dropMessageFields): groq, mistral, and cerebras answer 400
// or 422 on reasoning_content/reasoning/reasoning_details replayed by
// reasoning clients (e.g. Hermes).
func StrictReasoningRemoving(provider string) bool {
	switch provider {
	case "groq", "mistral", "cerebras":
		return true
	}
	return false
}

// BindsConversations reports whether a provider ties a conversation to the
// account that opened it, so routing must not move a live conversation to a
// different connection.
func BindsConversations(provider string) bool {
	if cfg, ok := KnownProviders[provider]; ok {
		return cfg.BindsConversations
	}
	return false
}

// IsLocalByDesign reports whether a provider's official upstream is intended
// to run locally on loopback (e.g. ollama-local on localhost:11434).
func IsLocalByDesign(provider string) bool {
	if cfg, ok := KnownProviders[provider]; ok {
		return cfg.LocalByDesign
	}
	return false
}

// ResolveStallTimeout returns the stall timeout for this provider config.
// If c != nil && c.StallTimeoutMs > 0, returns time.Duration(c.StallTimeoutMs) * time.Millisecond.
// Otherwise returns defaultTimeout.
func (c *ProviderConfig) ResolveStallTimeout(defaultTimeout time.Duration) time.Duration {
	if c != nil && c.StallTimeoutMs > 0 {
		return time.Duration(c.StallTimeoutMs) * time.Millisecond
	}
	return defaultTimeout
}

// WithAnthropicBeta sets the beta header under a single canonical key, dropping
// any case variant already in the map.
//
// Two keys for one header is not a harmless duplicate: the map is copied into
// http.Header by iterating it, so whichever key lands last wins, and an
// "anthropic-beta" left beside "Anthropic-Beta" can silently discard the flags
// merged into the other one — including every flag the client asked for.
func WithAnthropicBeta(headers map[string]string, value string) map[string]string {
	res := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		if strings.EqualFold(k, "Anthropic-Beta") {
			continue
		}
		res[k] = v
	}
	if value != "" {
		res["Anthropic-Beta"] = value
	}
	return res
}
