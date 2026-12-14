package providers

import (
	"strings"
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
	// QuotaHeaders names the upstream response headers that carry one quota
	// window (issue #2137). Set, every forwarded response's headers are
	// parsed for a quota reading the dashboard quota tracker can serve
	// without an extra usage call. Empty disables capture. An operator
	// override per connection lives in providerSpecificData.quotaHeaders
	// and wins over this preset.
	QuotaHeaders HeaderQuotaNames
	// ClaudeMessagesURL is the Claude Messages endpoint of a provider that
	// serves both wires on one credential (upstream registry `transports[]`,
	// e.g. alitp-intl). Empty means the provider has a single OpenAI lane and
	// BaseURL is the only endpoint; set, a /v1/messages request is dialled
	// here instead of BaseURL, with no other routing change.
	ClaudeMessagesURL string
	// ClaudeAuthHeader and ClaudeAuthScheme name the credential header the
	// Claude Messages lane reads when it differs from the OpenAI lane's
	// (upstream transports[].auth of the "claude" format, e.g. qwencloud takes
	// a raw x-api-key where its OpenAI lane takes an Authorization bearer).
	// Empty falls back to AuthHeader/AuthScheme.
	ClaudeAuthHeader string
	ClaudeAuthScheme string
	// ResponsesURL is the OpenAI Responses endpoint of a provider that serves
	// both lanes on one credential (upstream registry `transports[]` entry of
	// format "openai-responses"). Empty means the provider has a single OpenAI
	// lane and BaseURL is the only endpoint; set, a /v1/responses request is
	// dialled here instead of BaseURL, with no other routing change.
	ResponsesURL string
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

// HeaderQuotaNames names the upstream response headers that carry one quota
// window (issue #2137). Every field is optional individually: a response
// may carry only part of the set, and a missing header must never be read
// as zero. The type lives here, next to ProviderConfig, so the registry
// presets and internal/headerquota share one definition without a cycle.
type HeaderQuotaNames struct {
	Limit     string `json:"limit,omitempty"`
	Used      string `json:"used,omitempty"`
	Remaining string `json:"remaining,omitempty"`
	Reset     string `json:"reset,omitempty"`
}

// Enabled reports whether any header name is configured. This is the sole
// opt-in for header-quota capture: no names, no capture.
func (n HeaderQuotaNames) Enabled() bool {
	return strings.TrimSpace(n.Limit) != "" || strings.TrimSpace(n.Used) != "" ||
		strings.TrimSpace(n.Remaining) != "" || strings.TrimSpace(n.Reset) != ""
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
