package providers

import (
	"strings"
)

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
	// Helbi answers 401 without a key, so the live catalogue is reachable only
	// from a stored connection — the same keyed contract as sumopod.
	"helbi": "https://api.helbi.id/v1/models",
	// TOTU AI is a NewAPI gateway on the same keyed /v1/models contract.
	"totu-ai": "https://totu-ai.com/v1/models",
	// Nodecode serves public model metadata at /v1/models (https://nodecode.ai/cyber).
	"nodecode": "https://api.nodecode.ai/v1/models",
	// Atlara serves its model list at /v1/models; the list requires the key.
	"atlara": "https://api.atlara.ai/v1/models",
	// Kado serves its single managed model (kado) at /v1/models; the list is
	// reachable with or without a key, so the dashboard import always works.
	"kado": "https://api.kado.so/v1/models",
	// Hopscotch serves provider/model ids at /v1/models; the list requires the key.
	"hopscotch": "https://api.hopscotchlabs.ai/v1/models",
	// Sidehop publishes model ids, context windows and prices at /v1/models.
	"sidehop": "https://api.sidehop.com/v1/models",
	// MartLLM serves its model list (with context_length) at /v1/models with no key.
	"martllm": "https://api.martllm.com/v1/models",
	// TrustedRouter serves its model list (with context_length) at /v1/models with no key.
	"trustedrouter": "https://api.trustedrouter.com/v1/models",
	// Scrokroad serves its model list at /v1/models; the list requires the key.
	"scrokroad": "https://api.scrokroad.com/v1/models",
	// OrcaRouter serves the whole upstream catalog under provider-prefixed
	// ids, and its /v1/models requires the key (same contract as sumopod).
	"orcarouter": "https://api.orcarouter.ai/v1/models",
	"nous":       "https://inference-api.nousresearch.com/v1/models",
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
	// TOTU AI is a NewAPI gateway on the same keyed /v1/models contract.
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
