package chat

import (
	"regexp"
	"strings"
	"sync"

	json "encoding/json/v2"

	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// ConnectionHasCredential reports whether a provider connection carries auth
// material that can actually serve requests (apiKey, accessToken, authToken, or
// refreshToken; refreshToken alone is accepted because the token pipeline
// refreshes it on demand). Exported for dashboard consistency checks.
//
// NOTE: /v1/models listing itself does NOT use this — upstream
// src/app/api/v1/models/route.js filters connections on isActive only.
func ConnectionHasCredential(conn *models.ProviderConnection) bool {
	if conn == nil || conn.Data == "" {
		return false
	}
	var data struct {
		APIKey       string `json:"apiKey"`
		AccessToken  string `json:"accessToken"`
		AuthToken    string `json:"authToken"`
		RefreshToken string `json:"refreshToken"`
	}
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		return false
	}
	return data.APIKey != "" || data.AccessToken != "" || data.AuthToken != "" || data.RefreshToken != ""
}

// Upstream kind hints for model ids with no per-model type metadata
// (src/app/api/v1/models/route.js inferKindFromUnknownModelId). The default
// /v1/models build uses kindFilter ["llm"], so anything these match is a
// media/embedding model and stays out of the LLM list.
var (
	embeddingIDHint = regexp.MustCompile(`(?i)embed`)
	ttsIDHint       = regexp.MustCompile(`(?i)tts|speech|audio|voice`)
	imageIDHint     = regexp.MustCompile(`(?i)image|imagen|dall-?e|flux|sdxl|sd-|stable-diffusion`)
)

var llmModelIDCache = struct {
	sync.RWMutex
	m   map[string]bool
	max int
}{m: make(map[string]bool), max: 20000}

func isLLMModelID(modelID string) bool {
	llmModelIDCache.RLock()
	if v, ok := llmModelIDCache.m[modelID]; ok {
		llmModelIDCache.RUnlock()
		return v
	}
	llmModelIDCache.RUnlock()
	var v bool
	switch {
	case embeddingIDHint.MatchString(modelID):
		v = false
	case ttsIDHint.MatchString(modelID):
		v = false
	case imageIDHint.MatchString(modelID):
		v = false
	default:
		v = true
	}
	llmModelIDCache.Lock()
	if len(llmModelIDCache.m) >= llmModelIDCache.max {
		llmModelIDCache.m = make(map[string]bool, llmModelIDCache.max)
	}
	llmModelIDCache.m[modelID] = v
	llmModelIDCache.Unlock()
	return v
}

// isLLMModelEntry resolves one merged id to its service kind the way upstream
// does: a custom row's own type wins (already filtered by isLLMCustomModel),
// then the registry entry's declared kind, and only ids with neither fall back
// to the id heuristic. The /v1/models list is the LLM list (kindFilter
// ["llm"]), so anything else stays out.
func isLLMModelEntry(outputAlias, staticAlias, providerID, modelID string, fromCustom bool) bool {
	if fromCustom {
		return true
	}
	for _, key := range []string{outputAlias, staticAlias, providerID} {
		if kind := providers.GetProviderModelKind(key, modelID); kind != "" {
			return isLLMServiceKind(kind)
		}
	}
	return isLLMModelID(modelID)
}

// nonLLMServiceKinds mirrors upstream MODEL_TYPE_TO_KIND: only these six kinds
// leave the llm list. A kind outside this set (e.g. the `systemone` marker
// some registry entries carry) is treated as an LLM, exactly like
// modelKind() → `MODEL_TYPE_TO_KIND[k] || LLM_KIND`.
var nonLLMServiceKinds = map[string]bool{
	"image":       true,
	"tts":         true,
	"embedding":   true,
	"stt":         true,
	"imagetotext": true,
	"video":       true,
}

func isLLMServiceKind(kind string) bool {
	return !nonLLMServiceKinds[strings.ToLower(strings.TrimSpace(kind))]
}

// isLLMCustomModel mirrors upstream modelKind() for a kv.customModels row: the
// row's own `type` decides, and — per MODEL_TYPE_TO_KIND — only image, tts,
// embedding, stt, imageToText and video leave the LLM list. Anything else
// (including unknown types like "systemone") is an LLM.
func isLLMCustomModel(modelType string) bool {
	return isLLMServiceKind(modelType)
}

// connectionModelData is the subset of the connection data blob upstream reads
// (providerSpecificData.prefix / providerSpecificData.enabledModels, plus the
// top-level variants older dashboards wrote).
type connectionModelData struct {
	Prefix               string   `json:"prefix"`
	EnabledModelsTop     []string `json:"enabledModels"`
	ProviderSpecificData struct {
		Prefix        string   `json:"prefix"`
		EnabledModels []string `json:"enabledModels"`
	} `json:"providerSpecificData"`
}

func parseConnectionModelData(conn *models.ProviderConnection) connectionModelData {
	var data connectionModelData
	if conn != nil && conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}
	return data
}

// EnabledModels returns the model ids the operator pinned on the connection,
// preferring providerSpecificData.enabledModels over the top-level field the
// same way buildModelsList does.
func (c connectionModelData) EnabledModels() []string {
	if ids := c.ProviderSpecificData.EnabledModels; len(ids) > 0 {
		return ids
	}
	return c.EnabledModelsTop
}

// stripModelPrefix removes a leading "<prefix>/" qualifier the way upstream
// strips outputAlias/, staticAlias/ and providerId/ from rawModelIds.
func stripModelPrefix(modelID string, prefixes ...string) string {
	for _, p := range prefixes {
		if p == "" {
			continue
		}
		if strings.HasPrefix(modelID, p+"/") {
			return modelID[len(p)+1:]
		}
	}
	return modelID
}

// isCompatibleProviderID reports whether a provider id belongs to a custom
// endpoint the user registered. All three node shapes qualify, including
// custom-embedding: a custom embedding node published under its own id is
// served by the same OpenAI-compatible transport, and without it a node whose
// connection pins enabledModels would fall back to the registry catalog and
// answer /v1/models with providers the node does not serve.
func isCompatibleProviderID(providerID string) bool {
	return strings.HasPrefix(providerID, "openai-compatible-") ||
		strings.HasPrefix(providerID, "anthropic-compatible-") ||
		strings.HasPrefix(providerID, "custom-embedding-")
}

// ModelsListMode selects which provider set buildModelsList walks. The zero
// value is modeListAll, so every existing caller keeps the upstream-faithful
// behaviour: static catalog dump when no connection rows exist, otherwise one
// model set per active connection.
type ModelsListMode int

const (
	// modeListAll is the upstream default: catalog dump on a fresh install,
	// connection-scoped otherwise.
	modeListAll ModelsListMode = iota
	// modeListConnected restricts output to providers that have an active
	// connection, plus registry noAuth providers (usable without credentials).
	// With no connection rows at all this yields the noAuth subset instead of
	// the full 1300-entry catalog, which is what a client asking for "what can
	// I actually call" wants.
	modeListConnected
	// modeListCatalog forces the full static catalog dump plus custom models
	// even when connections exist, for explicit discovery requests.
	modeListCatalog
)

// ModelsListResult carries the model list plus the metadata the handler echoes
// back, so a caller can tell a candidate catalog from a usable one.
type ModelsListResult struct {
	Models []ModelInfoObject
	Mode   string
	// Connections is the number of active provider connections considered.
	Connections int
}

// modelsListModeString maps a mode to the wire value published as "mode".
func modelsListModeString(mode ModelsListMode) string {
	switch mode {
	case modeListConnected:
		return "connected"
	case modeListCatalog:
		return "catalog"
	default:
		return "all"
	}
}
