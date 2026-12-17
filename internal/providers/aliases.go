package providers

import (
	"sort"
	"strings"
	"sync"
)

// ProviderAliasMap maps short aliases to canonical provider IDs.
var ProviderAliasMap = map[string]string{
	"orca":              "orcarouter",
	"b-ai":              "bai",
	"agnes-ai":          "agnes",
	"atria-asi":         "atria",
	"dahl-inference":    "dahl",
	"thh":               "tokenharbor",
	"th":                "tokenharbor",
	"aai":               "assemblyai",
	"au":                "autoclaw",
	"ag":                "antigravity",
	"agcpy":             "agy-acp",
	"ocacp":             "opencode-acp",
	"ali":               "alicode",
	"ali-tp":            "alitp-intl",
	"alii":              "alicode-intl",
	"alitp":             "alitp-intl",
	"qc":                "qwencloud",
	"qctp":              "qwencloud",
	"qwen-cloud":        "qwencloud",
	"ant":               "anthropic",
	"ark":               "volcengine-ark",
	"az":                "azure",
	"bb":                "blackbox",
	"bfl":               "black-forest-labs",
	"bpm":               "byteplus",
	"brave":             "brave-search",
	"br":                "bedrock",
	"aws-bedrock":       "bedrock",
	"brx":               "bedrock-xai",
	"bedrock-grok":      "bedrock-xai",
	"cb":                "cerebras",
	"cbai":              "codebuddy-intl",
	"cgt":               "chatgpt",
	"chatgpt-plan":      "chatgpt",
	"siwc":              "chatgpt",
	"wb":                "workbuddy",
	"work-buddy":        "workbuddy",
	"tencent-workbuddy": "workbuddy",
	"cc":                "claude",
	"cd":                "codebuddy-cn",
	"cf":                "cloudflare-ai",
	"ch":                "chutes",
	"cl":                "cline",
	"cmc":               "commandcode",
	"cmc-go":            "commandcode-go",
	"cmc-goat":          "commandcode-goat",
	"cp":                "clinepass",
	"cu":                "cursor",
	"cx":                "codex",
	"dg":                "deepgram",
	"ds":                "deepseek",
	"ds-web":            "deepseek-web",
	"sp":                "sumopod",
	"el":                "elevenlabs",
	"fal":               "fal-ai",
	"fb":                "freebuff",
	"fish":              "fish-audio",
	"fl":                "featherless",
	"fp":                "free-pi",
	"freepi":            "free-pi",
	"fw":                "fireworks",
	"gb":                "grok-cli",
	"gc":                "gemini-cli",
	"gweb":              "gemini-web",
	"gcli":              "grok-cli",
	"gaip":              "google-ai-plan",
	"gh":                "github",
	"gl":                "gitlab",
	"glmcn":             "glm-cn",
	"gpse":              "google-pse",
	"gq":                "groq",
	"grok-build":        "grok-cli",
	"gw":                "grok-web",
	"uc":                "uc-web",
	"veo-free":          "veoaifree-web",
	"hf":                "huggingface",
	"hyp":               "hyperbolic",
	"if":                "iflow",
	"jina":              "jina-ai",
	"kc":                "kilocode",
	"ki":                "kenari",
	"km":                "kimi",
	"kr":                "kiro",
	"mimo":              "xiaomi-mimo",
	"mm":                "minimax",
	// MiniMax Code (mcode). Upstream publishes the China entry as "mm", which
	// this table already carries for the API-key `minimax` provider and which
	// therefore keeps resolving there; `mmc` is the unambiguous prefix for the
	// credits lane. `mmg` is upstream's own alias for the global site.
	"mmc":               "minimax-code",
	"mmg":               "minimax-code-global",
	"mmf":               "mimo-free",
	"nb":                "nanobanana",
	"muse-ai":           "muse",
	"meta-model-api":    "muse",
	"muse-code":         "muse",
	"muse-subscription": "muse",
	"systemone":         "v1m",
	"drex":              "nace",
	// Upstream publishes `jev` as a v1m alias, but jev-1.13-free already
	// belongs to opencode and jev-1.13 to opencode-zen. Registering it here
	// would let `jev/<model>` cross into v1m, which AGENTS.md §3 forbids and
	// which would silently hijack a model id two other providers already own.
	// The canonical `v1m/` prefix still reaches every v1m model.
	"ne":             "nebius",
	"nous-portal":    "nous",
	"nous-research":  "nous",
	"ns":             "nous",
	"nv":             "nvidia",
	"oa":             "openai",
	"od":             "opendesign",
	"oc":             "opencode",
	"ocg":            "opencode-go",
	"ocz":            "opencode-zen",
	"or":             "openrouter",
	"pa":             "perplexity-agent",
	"polly":          "aws-polly",
	"pplx":           "perplexity",
	"pplx-agent":     "perplexity-agent",
	"pplx-responses": "perplexity-agent",
	"pw":             "perplexity-web",
	"qd":             "qoder",
	"qdcn":           "qoder-cn",
	"qdteam":         "qoder-team",
	"runway":         "runwayml",
	"stability":      "stability-ai",
	"syn":            "synthetic",
	"synthetic-new":  "synthetic",
	"tg":             "together",
	"vali":           "volcengine-ark",
	"vercel":         "vercel-ai-gateway",
	"vn":             "venice",
	"xmtp":           "xiaomi-tokenplan",
	"af":             "api-airforce",
	"bzl":            "bazaarlink",
	"dx":             "daoxe",
	"oad":            "openadapter",
	"bm":             "bluesminds",
	"cbcn":           "codebuddy-cn",
	"dv":             "devin-cli",
	"hunyuan":        "tencent",
	"kgw":            "kilo-gateway",
	"ps":             "poolside",
	"qianfan":        "baidu",
	"samba":          "sambanova",
	// "tr" belongs to tokenrouter, not trae. Upstream publishes trae's own
	// alias as "tr" but keeps trae out of the registry array (a hidden entry:
	// its SOLO agent has no tool calling), and builds the alias table from that
	// array in order, so tokenrouter's aliases[] entry wins
	// (open-sse/services/model.js:16-19). Verified against upstream:
	// resolveProviderAlias("tr") === "tokenrouter".
	"tr":       "tokenrouter",
	"totu":     "totu-ai",
	"marscode": "trae",
	"voyage":   "voyage-ai",
	"vx":       "vertex",
	"vxp":      "vertex-partner",
	"ws":       "windsurf",
	"xq":       "xquik",
	"zd":       "zed",
	"atmo":     "atmorouter",
	"rc":       "runcrate",
	"hc":       "hcnsec",
	"dr":       "deeprelay",
}

// ResolveAlias returns the canonical provider ID for an alias, or the alias itself if not found.
func ResolveAlias(alias string) string {
	if canonical, ok := ProviderAliasMap[alias]; ok {
		return canonical
	}
	return alias
}

// ModelAliasResolution is the resolved form of a 9router model alias: the base
// model id the request must be sent as plus the thinking config to attach.
// A zero value means the id is not an alias and should be forwarded unchanged.
type ModelAliasResolution struct {
	Model           string // base model id to forward to the provider
	ThinkingType    string // "enabled"|"disabled"|"" for top-level thinking.type
	ReasoningEffort string // reasoning_effort value; "" deletes the field
}

// deepSeekV4ProModelAlias maps the 9router-only deepseek-v4-pro catalog aliases
// to the base wire model plus the thinking config the request must carry. These
// ids are not wire ids: deepseek-v4-pro-max asks for maximum reasoning effort,
// deepseek-v4-pro-none asks for thinking to be disabled. Upstream forwards them
// as the base model with thinking.type and reasoning_effort at top level
// (never extra_body).
var deepSeekV4ProModelAlias = map[string]ModelAliasResolution{
	"deepseek-v4-pro-max":  {Model: "deepseek-v4-pro", ThinkingType: "enabled", ReasoningEffort: "max"},
	"deepseek-v4-pro-none": {Model: "deepseek-v4-pro", ThinkingType: "disabled", ReasoningEffort: ""},
}

// ResolveModelAlias resolves a 9router model alias (e.g. deepseek-v4-pro-max,
// deepseek-v4-pro-none) to the base model id plus the thinking config the
// request must carry. Returns ok=false for ids that are not aliases, so the
// caller forwards the id unchanged.
func ResolveModelAlias(model string) (ModelAliasResolution, bool) {
	r, ok := deepSeekV4ProModelAlias[model]
	return r, ok
}

// IsNoAuthProvider reports whether a provider is marked noAuth in the registry,
// i.e. it is usable without any configured credential. Aliases resolve to their
// canonical id first, so callers may pass either form.
func IsNoAuthProvider(providerID string) bool {
	canon := ResolveAlias(providerID)
	if cfg, ok := KnownProviders[canon]; ok {
		return cfg.NoAuth
	}
	return false
}

// GetProviderAlias returns the alias upstream publishes a provider under, ported
// from the registry's uiAlias/alias. Providers without a registry alias are
// published under their id (clinepass, nvidia, openrouter, openai) — exactly
// like upstream getProviderAlias: AI_PROVIDERS[id]?.alias || id.
//
// ProviderAliasMap stays the alias -> canonical id table used when RESOLVING
// incoming model ids (cp/* still routes to clinepass), so removing the old
// first-wins inverse here only changes the published prefix.
func GetProviderAlias(providerID string) string {
	if alias, ok := RegistryAliases[providerID]; ok && alias != "" {
		return alias
	}
	return providerID
}

// reservedPrefixesOnce memoizes the set: both maps are package-level literals
// that never change after init, and callers are on the request path.
var reservedPrefixesOnce = sync.OnceValue(func() map[string]struct{} {
	reserved := make(map[string]struct{}, len(KnownProviders)+len(ProviderAliasMap))
	for id := range KnownProviders {
		reserved[id] = struct{}{}
	}
	for alias := range ProviderAliasMap {
		reserved[alias] = struct{}{}
	}
	return reserved
})

// ReservedProviderPrefixes is every string a provider node may not claim as its
// prefix, keyed by the lowercase name: canonical provider ids and their
// resolution aliases.
//
// The dashboard needs this set on the client, not only on the server. A prefix
// is the alias every model a node serves is published under, and model
// resolution walks the aliases first, so a node claiming one shadows that
// provider outright — every `gh/*` request answering from the wrong upstream
// with no error anywhere. The create/update handlers therefore refuse such a
// prefix (see providerNodePrefixConflict), and a client that suggests prefixes
// from a name has to know which suggestions are refused: the provider catalog
// is NOT a superset of this set, so guessing from it produces values the server
// answers 409 for.
//
// Returned as a sorted slice because it is serialized to the dashboard; the
// order keeps that payload stable between requests.
func ReservedProviderPrefixes() []string {
	reserved := reservedPrefixesOnce()
	out := make([]string, 0, len(reserved))
	for name := range reserved {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// IsReservedProviderPrefix reports whether a prefix belongs to a registry
// provider or alias. The comparison is case-insensitive, matching the
// conflict guard that uses this set.
func IsReservedProviderPrefix(prefix string) bool {
	if prefix == "" {
		return false
	}
	_, taken := reservedPrefixesOnce()[strings.ToLower(strings.TrimSpace(prefix))]
	return taken
}
