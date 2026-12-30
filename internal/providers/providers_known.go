package providers

// FreebuffChatUserAgent is the User-Agent the shipped Freebuff CLI sends on
// chat completions. The registry entry and the executor must agree: the
// registry headers are applied last, so a drifting copy here would silently
// override the executor's value.
const FreebuffChatUserAgent = "ai-sdk/openai-compatible/0.0.0-test/codebuff"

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
	"desearch": {
		BaseURL:      "https://api.desearch.ai/web",
		AuthHeader:   "authorization",
		AuthScheme:   "raw",
		SearchURL:    "https://api.desearch.ai/web",
		SearchMethod: "GET",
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
	// Helbi — Indonesian OpenAI-compatible aggregator (api.helbi.id). One
	// bearer key reaches every model; the catalogue at /v1/models requires the
	// key, so it is wired as a live fetch rather than a static snapshot.
	"helbi": {
		BaseURL:    "https://api.helbi.id/v1/chat/completions",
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
		// Speech lives on its own endpoint: OpenRouter rejects speech models
		// sent to Chat Completions and points callers at /audio/speech
		// (upstream decolua/9router@689b2138).
		TTSURL: "https://openrouter.ai/api/v1/audio/speech",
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
		StaticHeaders: map[string]string{"x-opencode-client": "cli", "User-Agent": "opencode/latest/2.6.4/cli"},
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
	// Google AI Ultra plan — the per-user-quota lane on the Gemini
	// Interactions API (upstream decolua/9router a8dada61 registry
	// transport). Registration parity only: the Interactions executor that
	// dials /interactions:createPerUserQuota and the DPoP-bound OAuth token
	// exchange are that upstream port's own work and are NOT in this port, so
	// a chat request on this base is answered by the upstream (404/403)
	// rather than silently misrouted.
	"google-ai-plan": {
		BaseURL:    "https://generativelanguage.googleapis.com/v1beta",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "gemini-native",
		StaticHeaders: map[string]string{
			"User-Agent": "opencode/2.5.1",
		},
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
		StaticHeaders: map[string]string{
			"X-Pplx-Integration": "9router-go",
		},
	},
	"xai": {
		BaseURL:    "https://api.x.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		ImageURL:   "https://api.x.ai/v1/images/generations",
		VideoURL:   "https://api.x.ai/v1/videos",
		TTSURL:     "https://api.x.ai/v1/tts",
		STTURL:     "https://api.x.ai/v1/stt",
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
	// The keyed quota endpoint differs from the chat base path. Upstream decolua/9router@7ef6df5 supplies this registry URL.
	"opencode-go": {
		BaseURL:      "https://opencode.ai/inference/go/openai/v1/chat/completions",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		UsageURL:     "https://opencode.ai/inference/go/v1/usage",
		SystemoneURL: "https://opencode.ai/inference/go/systemone/v1/systemone",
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
	// WorkBuddy (Tencent) — "Sign in with WorkBuddy" device-flow plan traffic on
	// its own gateway, a separate product from CodeBuddy CN/Intl with its own
	// host, account and catalogue (upstream decolua/9router 91c02d64,
	// open-sse/config/workbuddy.js). The channel-attribution headers ride every
	// route, including the auth routes, so the executor cannot synthesise them
	// per request the way CodeBuddy does.
	"workbuddy": {
		BaseURL:        "https://www.workbuddy.ai/v2/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
		StaticHeaders: map[string]string{
			"User-Agent":       workbuddyUserAgent,
			"X-Product":        "SaaS",
			"X-IDE-Type":       "WorkBuddy",
			"X-IDE-Name":       "WorkBuddy",
			"X-IDE-Version":    workbuddyUAVersion,
			"X-Requested-With": "XMLHttpRequest",
			"X-Domain":         "www.workbuddy.ai",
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
		// Two more lanes on the same key, from upstream registry/qwencloud.js
		// transports[] entries of format "claude" and "openai-responses". A
		// /v1/messages request is dialled on the Anthropic-shaped endpoint and
		// keeps the caller's Claude body; a /v1/responses request is dialled on
		// the Responses endpoint and keeps its own. The Messages endpoint reads
		// a raw x-api-key, not the Authorization bearer the other two use.
		ClaudeMessagesURL: "https://token-plan.maas.qwencloudapi.com/apps/anthropic/v1/messages",
		ClaudeAuthHeader:  "x-api-key",
		ClaudeAuthScheme:  "raw",
		ResponsesURL:      "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1/responses",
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
	// MegaSeek (https://megaseek.dev/docs) is an OpenAI-compatible service
	// that reports the plan's daily token quota in response headers on the
	// normal chat call, daily-quota 429s included (issue #2137). The names
	// are the documented preset; an operator can override them per
	// connection with providerSpecificData.quotaHeaders.
	"megaseek": {
		BaseURL:    "https://api.megaseek.dev/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		QuotaHeaders: HeaderQuotaNames{
			Limit:     "x-quota-limit",
			Used:      "x-quota-used",
			Remaining: "x-quota-remaining",
			Reset:     "x-quota-reset",
		},
	},
	"perplexity-agent": {
		BaseURL:    "https://api.perplexity.ai/v1/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "openai-responses",
		StaticHeaders: map[string]string{
			"X-Pplx-Integration": "9router-go",
		},
	},
	"commandcode-go": {
		// The CLI's own generate lane, reached with the API key the OAuth
		// sign-in at commandcode.ai/studio issues (user_...). Headers follow
		// command-code@1.100.1 (current npm-published CLI build; verified against
		// /v1/generate); the executor adds the per-conversation
		// x-session-id and x-project-slug/x-taste-learning.
		BaseURL:    "https://api.commandcode.ai/v1/generate",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			"User-Agent":             "cli",
			"x-command-code-version": "1.100.1",
			"x-cli-environment":      "production",
		},
	},
	"commandcode": {
		BaseURL:    "https://api.commandcode.ai/alpha/generate",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			// Static identity headers of command-code@1.100.1 (current
			// npm-published CLI build; versions were 1.96.1 at de47e14a,
			// 1.88.5 at b114fa9f, 1.88.0 at b1effa03).
			"User-Agent":             "cli",
			"x-command-code-version": "1.100.1",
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
			"Anthropic-Beta":                            "claude-code-20250219,interleaved-thinking-2025-05-14,context-management-2025-06-27,per-turn-control-2026-07-01,mid-conversation-tool-changes-2026-07-01,inline-tools-2026-09-15,advisor-tool-2026-03-01,thinking-token-count-2026-05-13,advanced-tool-use-2025-11-20,effort-2025-11-24",
			"Anthropic-Dangerous-Direct-Browser-Access": "true",
			"User-Agent":                                "claude-cli/2.1.337 (external, cli)",
			"X-App":                                     "cli",
			"X-Stainless-Retry-Count":                   "0",
			"X-Stainless-Runtime-Version":               "v26.12.1",
			"X-Stainless-Package-Version":               "0.128.0",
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
	// ChatGPT (plan) — "Sign in with ChatGPT" (SIWC) plan-usage OAuth on the
	// public Responses API, drawn from the plan quota and strictly separate
	// from the codex backend above (upstream decolua/9router 91c02d64,
	// open-sse/config/chatgpt.js + providers/registry/chatgpt.js). The plan
	// scope is gated in the executor: a token issued without
	// chatgpt.tokens.use.direct answers 403 rather than burning a request.
	"chatgpt": {
		BaseURL:    "https://api.openai.com/v1/responses",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		Format:     "openai-responses",
		StaticHeaders: map[string]string{
			"User-Agent": "9Router",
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
		BaseURL:      "https://r.jina.ai",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		FetchURL:     "https://r.jina.ai",
		FetchMethod:  "GET",
		SearchURL:    "https://s.jina.ai",
		SearchMethod: "GET",
	},
	"firecrawl": {
		// Firecrawl serves .dev, not .com; upstream migrated the scrape call to
		// v2 (decolua/9router e3b0ec5f, registry/firecrawl.js:20). v1 is gone —
		// https://api.firecrawl.dev/v2/scrape.
		BaseURL:    "https://api.firecrawl.dev/v2",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		FetchURL:   "https://api.firecrawl.dev/v2/scrape",
	},
	"freebuff": {
		BaseURL:    "https://www.codebuff.com/api/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		StaticHeaders: map[string]string{
			// The User-Agent the shipped Freebuff CLI sends on chat
			// completions. The executor sets the same value; this registry
			// entry must not drift from it, because the registry headers are
			// applied last and would otherwise override the executor's.
			"User-Agent": FreebuffChatUserAgent,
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
	"specstream": {
		BaseURL:      "https://api.specstream.ai/v1/web-search",
		AuthHeader:   "Authorization",
		AuthScheme:   "bearer",
		SearchURL:    "https://api.specstream.ai/v1/web-search",
		SearchMethod: "GET",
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
	// opencode-acp: no HTTP endpoint — the executor spawns the official
	// OpenCode CLI and speaks ACP over stdio. Kept separate from opencode,
	// opencode-go and opencode-zen (HTTP).
	"opencode-acp": {
		BaseURL:    "opencode-acp://acp/stdio",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
		// The CLI carries its own session; the gateway needs no key.
		NoAuth: true,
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
	// TOTU AI — OpenAI-compatible NewAPI gateway (totu-ai.com). One bearer
	// key reaches every model id it sells; the catalogue at /v1/models
	// requires the key, so it is wired as a live fetch.
	"totu-ai": {
		BaseURL:    "https://totu-ai.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// Nodecode - OpenAI-compatible zero-data-retention API (https://nodecode.ai/cyber).
	"nodecode": {
		BaseURL:    "https://api.nodecode.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// Atlara - local-first, OpenAI-compatible API (https://atlara.ai).
	"atlara": {
		BaseURL:    "https://api.atlara.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// Kado - free OpenAI-compatible inference funded by contextual sponsored
	// offers (https://kado.so). Commercial keys require a stable per-user
	// safety_identifier in the body; the chat handler stamps it per request
	// (see EnsureKadoSafetyIdentifier) because a client body never carries
	// one and Kado answers 400 without it.
	"kado": {
		BaseURL:        "https://api.kado.so/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
	},
	// Hopscotch - OpenAI-compatible LLM router (https://hopscotchlabs.ai).
	"hopscotch": {
		BaseURL:    "https://api.hopscotchlabs.ai/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	"sidehop": {
		BaseURL:    "https://api.sidehop.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
	},
	// MartLLM - OpenAI-compatible API, one key for many model makers (https://martllm.com).
	// Like openrouter and venice it takes OpenAI-style reasoning_effort for
	// every model, so thinking never switches to a vendor's native field.
	"martllm": {
		BaseURL:        "https://api.martllm.com/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
	},
	// TrustedRouter - OpenAI-compatible gateway in front of many model makers
	// (https://trustedrouter.com/docs). Like openrouter it takes OpenAI-style
	// reasoning_effort across vendors, so thinking never switches to a vendor's
	// native field.
	"trustedrouter": {
		BaseURL:        "https://api.trustedrouter.com/v1/chat/completions",
		AuthHeader:     "Authorization",
		AuthScheme:     "bearer",
		ThinkingFormat: "openai",
	},
	// Scrokroad - OpenAI-compatible API for open-weight models (https://scrokroad.com/docs).
	"scrokroad": {
		BaseURL:    "https://api.scrokroad.com/v1/chat/completions",
		AuthHeader: "Authorization",
		AuthScheme: "bearer",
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
	// OrcaRouter — OpenAI-compatible aggregator (api.orcarouter.ai). One
	// bearer key reaches every upstream model, addressed by a provider-
	// prefixed id (openai/gpt-5, anthropic/claude-opus-4.8, …); the
	// catalogue at /v1/models requires the key, so it is a live fetch.
	"orcarouter": {
		BaseURL:    "https://api.orcarouter.ai/v1/chat/completions",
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
