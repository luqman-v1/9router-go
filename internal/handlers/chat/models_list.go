package chat

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/models"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/thinking"
)

// ModelInfoObject represents a model entry in the /v1/models response. The
// key set mirrors upstream exactly: id, object, owned_by, capabilities and
// (for LLM entries) context_length / max_completion_tokens.
type ModelInfoObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
	// Capabilities is a per-model CapabilitiesDetail, or a ComboCapabilities
	// for combo entries — upstream publishes those two shapes with different
	// key sets, so the field cannot be one concrete type.
	Capabilities any `json:"capabilities,omitempty"`
	// ContextLength / MaxCompletionTokens are pointers because a combo can
	// only promise what every seat agrees on, and a combo with no LLM seat
	// promises nothing at all — it omits the keys rather than publish a zero
	// the client would read as a real limit. Upstream emits them on combo
	// entries too (comboSeatLimits in src/app/api/v1/models/route.js), taking
	// the smallest window in the combo's seat tree.
	ContextLength       *int `json:"context_length,omitempty"`
	MaxCompletionTokens *int `json:"max_completion_tokens,omitempty"`
	// ThinkingLevels is the selectable reasoning-level set the dashboard
	// picker shows ("none,low,…"), emitted so clients can build an effort
	// selector from the gateway instead of a per-model table. Omitted when the
	// model has no reasoning. Upstream 7abc190d added the same field to
	// buildModelsList (getThinkingLevels → model.thinking_levels).
	ThinkingLevels []string                   `json:"thinking_levels,omitempty"`
	Pricing        *pricing.OpenRouterPricing `json:"pricing,omitempty"`
}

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

// connectionHasCredential is the package-local alias.
func connectionHasCredential(conn *models.ProviderConnection) bool {
	return ConnectionHasCredential(conn)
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

// disabledModelIndex collects the `disabledModels` KV scope the dashboard
// writes to, keyed by both the stored alias and its canonical provider.
func (h *ChatHandler) disabledModelIndex() map[string]map[string]bool {
	disabled := make(map[string]map[string]bool)
	if h.Repo == nil {
		return disabled
	}
	disabledKV, err := h.Repo.GetKVScope("disabledModels")
	if err != nil {
		return disabled
	}
	for prov, raw := range disabledKV {
		var ids []string
		if perr := json.Unmarshal([]byte(raw), &ids); perr != nil {
			continue
		}
		set := make(map[string]bool, len(ids)*2)
		canon := providers.ResolveAlias(prov)
		alias := providers.GetProviderAlias(prov)
		for _, id := range ids {
			if id = strings.TrimSpace(id); id != "" {
				set[id] = true
				// Also index stripped variant if stored with provider prefix:
				// e.g. "nvidia/parakeet-ctc-1.1b-asr" -> "parakeet-ctc-1.1b-asr"
				if stripped := strings.TrimPrefix(id, prov+"/"); stripped != id && stripped != "" {
					set[stripped] = true
				}
				if canon != "" && canon != prov {
					if stripped := strings.TrimPrefix(id, canon+"/"); stripped != id && stripped != "" {
						set[stripped] = true
					}
				}
				if alias != "" && alias != prov {
					if stripped := strings.TrimPrefix(id, alias+"/"); stripped != id && stripped != "" {
						set[stripped] = true
					}
				}
			}
		}
		if len(set) == 0 {
			continue
		}
		disabled[prov] = set
		if canon != "" {
			if _, ok := disabled[canon]; !ok {
				disabled[canon] = set
			}
		}
		if alias != "" {
			if _, ok := disabled[alias]; !ok {
				disabled[alias] = set
			}
		}
	}
	return disabled
}

// modelDisabled reports whether a provider/model pair is parked in the
// disabledModels index. The index is keyed by both the stored alias and the
// canonical provider, and a stored id may itself carry a provider prefix, so
// all three spellings are checked. The Models page writes against the same
// rule, which is what keeps a toggle there and a toggle on the provider page
// addressing one list.
func modelDisabled(disabled map[string]map[string]bool, provider, modelID string) bool {
	set := disabled[provider]
	if set == nil {
		return false
	}
	if set[modelID] || set[provider+"/"+modelID] {
		return true
	}
	if slash := strings.IndexByte(modelID, '/'); slash != -1 {
		return set[modelID[slash+1:]]
	}
	return false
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

// connectedProviderIDs is the set of provider ids with at least one active
// connection, plus every noAuth registry provider (usable with no credential).
func (h *ChatHandler) connectedProviderIDs(conns []*models.ProviderConnection) map[string]bool {
	ids := make(map[string]bool, len(conns))
	for _, conn := range conns {
		if conn == nil || conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		ids[conn.Provider] = true
		if canon := providers.ResolveAlias(conn.Provider); canon != "" {
			ids[canon] = true
		}
	}
	for id, cfg := range providers.KnownProviders {
		// No Hidden check here. This map only answers "is this provider
		// reachable", and a hidden provider is reachable — it routes traffic
		// from an existing connection. Being offered is a different question,
		// decided at each publishing loop, because this map is not consulted on
		// the paths where hiding matters most: ?all=1 and a fresh install both
		// dump the catalog with no `usable` filter at all.
		if cfg.NoAuth {
			ids[id] = true
		}
	}
	return ids
}

// hiddenProvider reports whether a provider id — or the canonical id it
// resolves to — is marked Hidden. Hidden providers still serve traffic; they
// are simply not offered, so every path that publishes a catalog skips them.
//
// The alias is resolved before the lookup because the publishing loops visit
// each spelling that resolves to itself: `mimo-free` and its `mmf` alias are
// two separate ProviderModels keys, so an alias-only check would let one
// spelling through while blocking the other.
func hiddenProvider(providerID string) bool {
	if providerID == "" {
		return false
	}
	return providers.KnownProviders[providers.ResolveAlias(providerID)].Hidden
}

// isUsableProvider reports whether a provider id (or its canonical form) is
// reachable: either connected, or noAuth in the registry.
func isUsableProvider(providerID string, usable map[string]bool) bool {
	if providerID == "" {
		return false
	}
	if usable[providerID] {
		return true
	}
	canon := providers.ResolveAlias(providerID)
	return canon != "" && usable[canon]
}

// buildModelsListResult mirrors upstream buildModelsList(["llm"]) and reports
// the mode it used. Combos come first, then one model set per active
// connection, with the static catalog dump only when the connections table
// itself is empty (and unconditionally in modeListCatalog).
func (h *ChatHandler) buildModelsListResult(ctx context.Context, mode ModelsListMode) ModelsListResult {
	var allConns []*models.ProviderConnection
	if h.Repo != nil {
		allConns, _ = h.Repo.GetProviderConnections("", false)
	}

	// Connections is the number of distinct providers with an active
	// connection, counted from the connection rows directly: `usable` also
	// folds in noAuth providers and canonical aliases, which would
	// double-count a single connection.
	activeCount := 0
	seenProviders := make(map[string]bool, len(allConns))
	for _, conn := range allConns {
		if conn == nil || conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		canon := providers.ResolveAlias(conn.Provider)
		if seenProviders[canon] {
			continue
		}
		seenProviders[canon] = true
		activeCount++
	}
	activeConns := activeConnections(allConns)
	usable := h.connectedProviderIDs(allConns)

	data := h.buildModelsListForMode(ctx, mode, allConns, activeConns, usable)
	return ModelsListResult{Models: data, Mode: modelsListModeString(mode), Connections: activeCount}
}

// activeConnections filters the connection rows down to the ones the operator
// left enabled. It exists so the catalog gate in buildModelsListForMode and the
// reported Connections count agree on what "configured" means: a row the
// dashboard disabled is still a row, and counting it made disabling every
// connection answer /v1/models with an empty list (#46).
func activeConnections(conns []*models.ProviderConnection) []*models.ProviderConnection {
	active := make([]*models.ProviderConnection, 0, len(conns))
	for _, conn := range conns {
		if conn == nil || conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		active = append(active, conn)
	}
	return active
}

// buildModelsList is the upstream-faithful entry point used by model lookup.
func (h *ChatHandler) buildModelsList(ctx context.Context) []ModelInfoObject {
	conns := h.allConnections()
	return h.buildModelsListForMode(ctx, modeListAll, conns, activeConnections(conns), nil)
}

// allConnections returns every provider connection row, or nil without a Repo.
func (h *ChatHandler) allConnections() []*models.ProviderConnection {
	if h.Repo == nil {
		return nil
	}
	conns, _ := h.Repo.GetProviderConnections("", false)
	return conns
}

// buildModelsListForMode is the shared builder. usable may be nil for
// modeListAll, in which case no provider filtering is applied.
func (h *ChatHandler) buildModelsListForMode(
	ctx context.Context,
	mode ModelsListMode,
	allConns []*models.ProviderConnection,
	activeConns []*models.ProviderConnection,
	usable map[string]bool,
) []ModelInfoObject {
	var data []ModelInfoObject
	seen := make(map[string]bool)
	disabled := h.disabledModelIndex()
	isDisabled := func(provider, modelID string) bool {
		return modelDisabled(disabled, provider, modelID)
	}
	filterConnected := mode == modeListConnected && usable != nil

	// 1. Combos first (upstream pushes them before provider models).
	data = h.appendCombos(data, seen, isDisabled)

	// 2. Nothing to scope to: static catalog dump + custom models, so a fresh
	// install still has a usable picker (upstream connections.length === 0).
	// In connected mode the dump is narrowed to providers that are actually
	// usable, so the endpoint stops advertising the whole catalog.
	//
	// Rows exist but none of them is active — every connection disabled in the
	// dashboard — is the same situation, and gating on row count answered it
	// with an empty list (#46). It is treated as "no usable credentialed
	// provider": the answer narrows to the noAuth subset rather than the whole
	// catalog, because unlike a genuinely fresh install there IS a configured
	// install here and dumping 1300+ models would re-advertise providers the
	// operator explicitly switched off. A provider whose rows are ALL inactive
	// still publishes nothing, since filterConnected keeps it out of the dump.
	catalogWhenEmpty := len(activeConns) == 0
	if catalogWhenEmpty && len(allConns) > 0 && !filterConnected && mode != modeListCatalog {
		filterConnected = true
	}

	if catalogWhenEmpty || mode == modeListCatalog {
		for alias, models := range providers.ProviderModels {
			if canon := providers.ResolveAlias(alias); canon != alias && providers.GetProviderAlias(canon) != alias {
				continue
			}
			if filterConnected && !isUsableProvider(alias, usable) {
				continue
			}
			// The static dump is the path that publishes the most — it answers
			// both a fresh install and every ?all=1 request — so it needs the
			// hidden check as much as the connected path does.
			if hiddenProvider(alias) {
				continue
			}
			for _, mID := range models {
				if isDisabled(alias, mID) || !isLLMModelEntry(alias, alias, alias, mID, false) {
					continue
				}
				data = appendStaticModel(data, seen, alias, mID)
			}
		}
		data = h.appendLooseCustomModels(data, seen, disabled, filterConnected, usable)
		return finalizeModels(data)
	}

	// 3. One connection per provider, isActive !== false (upstream filters on
	// isActive only — no credential requirement for listing).
	firstPerProvider := make(map[string]*models.ProviderConnection)
	order := make([]string, 0, len(allConns))
	for _, conn := range allConns {
		if conn.Provider == "" || conn.IsActive == 0 {
			continue
		}
		// An active connection to a hidden provider publishes that provider's
		// whole catalog on the unfiltered paths (default mode, ?all=1), where
		// `usable` is not consulted at all. Hidden is about being offered, not
		// about being routable, so the connection still serves traffic — it just
		// does not seed the listing.
		if hiddenProvider(conn.Provider) {
			continue
		}
		if filterConnected && !isUsableProvider(conn.Provider, usable) {
			continue
		}
		if _, ok := firstPerProvider[conn.Provider]; !ok {
			firstPerProvider[conn.Provider] = conn
			order = append(order, conn.Provider)
		}
	}

	customs := h.customModelsByProvider()
	aliases := h.modelAliasTargets()
	nodePrefixes := h.providerNodePrefixMap()

	// Upstream injects a fake "noauth" connection for every noAuth provider
	// that has no active connection row, in every mode (route.js:379-386:
	// "Include no-auth free providers (e.g. opencode) so their models are
	// exposed in /v1/models"). The per-provider loop then publishes that
	// provider's static catalog (+ custom models) exactly like a connected
	// one, so `oc/muse-spark-…` is listed whether or not the operator created
	// a connection. Without this, modeListAll and modeListConnected answered
	// with zero noAuth entries the moment any other connection existed.
	//
	// Sorted ids: the registry map iterates in random order and the response
	// must be byte-stable across calls (TestHandleModels_StableKeyOrder).
	noAuthIDs := make([]string, 0, 8)
	for id, cfg := range providers.KnownProviders {
		if cfg.NoAuth && !cfg.Hidden {
			noAuthIDs = append(noAuthIDs, id)
		}
	}
	slices.Sort(noAuthIDs)
	for _, id := range noAuthIDs {
		if _, ok := firstPerProvider[id]; ok {
			continue
		}
		// The static dump published the alias spelling (e.g. "oc"); publish
		// the same one here so ids stay consistent across modes.
		alias := providers.GetProviderAlias(id)
		if alias == "" || alias == id {
			alias = id
		}
		if _, ok := firstPerProvider[alias]; ok {
			continue
		}
		firstPerProvider[alias] = nil
		order = append(order, alias)
	}

	for _, provID := range order {
		conn := firstPerProvider[provID]
		data = h.appendConnectionModels(ctx, data, seen, conn, provID, customs, aliases, nodePrefixes, isDisabled)
	}
	// 4. Connected mode additionally publishes the noAuth registry providers
	// that have no connection row, mirroring the dashboard picker, which keeps
	// every noAuth provider selectable regardless of connections. A provider
	// already covered by an active connection is skipped: that connection's
	// enabledModels / live catalog has decided its model set, and re-adding the
	// static catalog here would re-publish models the connection pinned out.
	if filterConnected {
		data = appendNoAuthCatalogModels(data, seen, order, isDisabled)
	}

	return finalizeModels(data)
}

// appendConnectionModels reproduces the per-connection branch of upstream
// buildModelsList: enabledModels override, else the static catalog, merged with
// custom models and alias targets registered for that same provider.
func (h *ChatHandler) appendConnectionModels(
	ctx context.Context,
	data []ModelInfoObject,
	seen map[string]bool,
	conn *models.ProviderConnection,
	providerID string,
	customs map[string][]*db.CustomModel,
	aliases map[string]string,
	nodePrefixes map[string]string,
	isDisabled func(provider, modelID string) bool,
) []ModelInfoObject {
	connData := parseConnectionModelData(conn)

	// A Mistral connection can opt into the reference gateway's Vibe wire
	// contract with providerSpecificData.usageLane = "vibe". Keep the parse
	// local to this connection: the ordinary Mistral API lane is untouched.
	var sharedData shared.ConnectionData
	if conn != nil && conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &sharedData)
	}
	vibeMistral := providerID == "mistral" && providers.IsMistralVibeConnection(sharedData.ProviderSpecificData)

	staticAlias := providers.GetProviderAlias(providerID)
	if staticAlias == "" {
		staticAlias = providerID
	}
	outputAlias := staticAlias
	switch {
	case connData.ProviderSpecificData.Prefix != "":
		outputAlias = connData.ProviderSpecificData.Prefix
	case connData.Prefix != "":
		outputAlias = connData.Prefix
	case isCompatibleProviderID(providerID):
		// Older dashboard builds created the connection without copying the
		// node's prefix into providerSpecificData. The node row still owns the
		// public alias, so publish that instead of the internal node id. The
		// disabled-model gate below checks staticAlias as well, which keeps
		// lists written under the old node-id spelling effective.
		if prefix := nodePrefixes[providerID]; prefix != "" {
			outputAlias = prefix
		}
	}

	ids := connData.EnabledModels()
	hasExplicitEnabledModels := len(ids) > 0
	var pinnedSet map[string]bool
	if hasExplicitEnabledModels {
		pinnedSet = make(map[string]bool, len(ids)*4)
		for _, raw := range ids {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			pinnedSet[trimmed] = true
			bare := stripModelPrefix(trimmed, outputAlias, staticAlias, providerID)
			pinnedSet[bare] = true
			pinnedSet[outputAlias+"/"+bare] = true
			pinnedSet[staticAlias+"/"+bare] = true
			pinnedSet[providerID+"/"+bare] = true
		}
	}

	// Upstream: a live catalog replaces the static one only when the operator
	// has not pinned enabledModels on the connection. A nil conn is the
	// noAuth fake connection (upstream's {id: "noauth"} placeholder): it has
	// no data to parse and no credentials, so it goes straight to static.
	liveByID := make(map[string]LiveModel)
	if len(ids) == 0 && conn != nil {
		for _, live := range h.resolveLiveCatalog(ctx, conn, &sharedData, providerID) {
			liveByID[live.ID] = live
			ids = append(ids, live.ID)
		}
	}
	if len(ids) == 0 && !isCompatibleProviderID(providerID) {
		ids = providers.GetProviderModels(staticAlias)
		if len(ids) == 0 {
			ids = providers.GetProviderModels(outputAlias)
		}
	}

	if vibeMistral && !hasExplicitEnabledModels {
		// The reference gateway publishes chat models only, plus a clone of
		// each target under its gateway-only alias. Upstream aliases that
		// carry the same name are dropped before the clones are added.
		chatIDs := make([]string, 0, len(ids))
		for _, id := range ids {
			if providers.IsMistralVibeAlias(id) {
				continue
			}
			if live, ok := liveByID[id]; ok && live.CompletionChat != nil && !*live.CompletionChat {
				delete(liveByID, id)
				continue
			}
			chatIDs = append(chatIDs, id)
		}
		ids = chatIDs
		if len(ids) == 0 {
			// No live feed (or no chat models in it): use the tested model
			// set from the reference gateway's README.
			ids = append(ids, providers.MistralVibeCanonicalModels...)
		}
		for _, alias := range providers.MistralVibeAliases {
			targetPresent := false
			for _, id := range ids {
				if id == alias.Target {
					targetPresent = true
					break
				}
			}
			if !targetPresent {
				continue
			}
			ids = append(ids, alias.Alias)
			if live, ok := liveByID[alias.Target]; ok {
				clone := live
				clone.ID = alias.Alias
				clone.Name = alias.Alias
				liveByID[alias.Alias] = clone
			}
		}
	}

	merged := make([]string, 0, len(ids))
	seenID := make(map[string]bool, len(ids))
	typedCustom := make(map[string]bool, len(ids))
	typedCustomLimits := make(map[string][2]int)
	// Upstream strips the outputAlias/staticAlias/providerId qualifier from
	// operator-entered ids (enabledModels, alias targets) and from custom rows
	// it does not — that is why `openrouter/openrouter/free` stays
	// double-prefixed upstream. Upstream runs catalog ids through that same
	// strip: its rawModelIds are built from the static registry and the live
	// /models feed alike, then every entry loses the qualifier
	// (src/app/api/v1/models/route.js, `rawModelIds` → qualifier strip). This
	// path deliberately diverges and publishes catalog ids verbatim, because
	// they are the upstream provider's own spelling: NVIDIA serves
	// `nvidia/nemotron-3-ultra-550b-a55b` beside `stepfun-ai/step-5-preview`,
	// so the upstream-style strip published
	// `nvidia/nemotron-3-ultra-550b-a55b` — an id no provider answers.
	// Resolution splits a client id at the first slash, so that spelling
	// forwarded the bare `nemotron-3-…` and drew a 404. appendStaticModel and
	// appendLooseCustomModels already publish verbatim; this path now agrees
	// with them, and the live feed's own token limits finally match the
	// published id they were fetched for.
	add := func(raw string, fromCustom, fromCatalog bool) {
		modelID := strings.TrimSpace(raw)
		if !fromCustom && !fromCatalog {
			modelID = stripModelPrefix(modelID, outputAlias, staticAlias, providerID)
		}
		if modelID == "" || seenID[modelID] {
			return
		}
		seenID[modelID] = true
		typedCustom[modelID] = fromCustom
		merged = append(merged, modelID)
	}
	// A pinned enabledModels list is operator-entered; without one the ids
	// above came from the live feed or the static registry, so they are
	// catalog ids.
	catalogSourced := !hasExplicitEnabledModels
	for _, raw := range ids {
		add(raw, false, catalogSourced)
	}
	// Custom models registered for this provider. Upstream matches
	// alias === staticAlias || outputAlias || providerId.
	for _, key := range []string{staticAlias, outputAlias, providerID} {
		for _, cm := range customs[key] {
			if !isLLMCustomModel(cm.Type) {
				continue
			}
			// When connection explicitly pins enabledModels, custom models outside
			// the pin must not bypass the whitelist.
			if hasExplicitEnabledModels {
				cmID := strings.TrimSpace(cm.ID)
				bare := stripModelPrefix(cmID, outputAlias, staticAlias, providerID)
				if !pinnedSet[cmID] && !pinnedSet[bare] && !pinnedSet[key+"/"+bare] {
					continue
				}
			}
			// Upstream resolves custom-model capabilities from the saved caps,
			// so publish them before the capability lookup below.
			h.registerCustomModelCaps(outputAlias, key, cm)
			cmCtxLen, cmMaxOut := declaredTokenLimits(cm)
			typedCustomLimits[cm.ID] = [2]int{cmCtxLen, cmMaxOut}
			add(cm.ID, true, false)
		}
	}
	// Legacy alias targets pointing at this provider.
	for _, target := range aliases {
		if strings.HasPrefix(target, outputAlias+"/") ||
			strings.HasPrefix(target, staticAlias+"/") ||
			strings.HasPrefix(target, providerID+"/") {
			if hasExplicitEnabledModels {
				targetTrimmed := strings.TrimSpace(target)
				bare := stripModelPrefix(targetTrimmed, outputAlias, staticAlias, providerID)
				if !pinnedSet[targetTrimmed] && !pinnedSet[bare] {
					continue
				}
			}
			add(target, false, false)
		}
	}

	for _, modelID := range merged {
		if isDisabled(outputAlias, modelID) || isDisabled(staticAlias, modelID) || isDisabled(providerID, modelID) {
			continue
		}
		// Upstream resolves kind from the custom row's own type, then the
		// registry entry's declared kind, and only then falls back to the id
		// heuristic (modelKind → staticModelKindById → inferKindFromUnknownModelId).
		if !isLLMModelEntry(outputAlias, staticAlias, providerID, modelID, typedCustom[modelID]) {
			continue
		}
		fullID := outputAlias + "/" + modelID
		if seen[fullID] {
			continue
		}
		seen[fullID] = true

		declaredCtxLen, declaredMaxOut := typedCustomLimits[modelID][0], typedCustomLimits[modelID][1]

		live, hasLive := liveByID[modelID]

		ctxLen, maxOut := declaredCtxLen, declaredMaxOut
		// A live catalogue that states its own limits outranks every static
		// table: it describes the exact model this account may run, down to
		// the window the provider will actually accept. Kiro's resolver only
		// publishes a capability block, so it keeps upstream's behaviour of
		// reporting the table default (see the branch below).
		if hasLive && live.LimitsAuthoritative {
			if ctxLen == 0 {
				ctxLen = live.ContextLength
			}
			if maxOut == 0 {
				maxOut = live.MaxOutput
			}
		}
		// Anything the operator did not declare comes from the same chain that
		// fills `capabilities` (per-model caps → catalog → substring table), so
		// context_length / max_completion_tokens can never disagree with it.
		caps := providers.GetCapabilitiesDetailForModel(providerID, modelID)
		if caps.ContextWindow > 0 && ctxLen == 0 {
			ctxLen = caps.ContextWindow
		}
		if maxOut == 0 {
			maxOut = caps.MaxOutput
		}
		ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, modelID, fullID)
		// A live resolver may publish its own capability block (kiro does:
		// {thinking, agentic}). Upstream then uses that block verbatim and
		// fills the window from the static fallback, so a kiro model reports
		// context_length from the table default rather than the live payload.
		if hasLive && live.Capabilities != nil {
			data = append(data, ModelInfoObject{
				ID:                  fullID,
				Object:              "model",
				OwnedBy:             outputAlias,
				Capabilities:        live.Capabilities,
				ContextLength:       optionalTokenLimit(ctxLen),
				MaxCompletionTokens: optionalTokenLimit(maxOut),
				Pricing:             pricing.BuildOpenRouterPricing(outputAlias, modelID),
			})
			continue
		}
		// Live catalogs (grok-cli) publish limits the static table may not
		// know; use them when it has nothing to say.
		if hasLive {
			if ctxLen == 0 {
				ctxLen = live.ContextLength
			}
			if maxOut == 0 {
				maxOut = live.MaxOutput
			}
		}
		data = append(data, ModelInfoObject{
			ID:                  fullID,
			Object:              "model",
			OwnedBy:             outputAlias,
			Capabilities:        &caps,
			ContextLength:       optionalTokenLimit(ctxLen),
			MaxCompletionTokens: optionalTokenLimit(maxOut),
			ThinkingLevels:      providers.GetThinkingLevels(providerID, modelID),
			Pricing:             pricing.BuildOpenRouterPricing(outputAlias, modelID),
		})
	}
	return data
}

// appendNoAuthCatalogModels publishes the static catalog of every noAuth
// registry provider that has no active connection row. Connected mode lists
// connections only, so without this pass a single configured connection would
// make every noAuth provider (opencode and friends) vanish from the response
// while the dashboard picker still shows them. Providers in `connected` are
// skipped because their connection already decided the model set.
func appendNoAuthCatalogModels(
	data []ModelInfoObject,
	seen map[string]bool,
	connected []string,
	isDisabled func(provider, modelID string) bool,
) []ModelInfoObject {
	covered := make(map[string]bool, len(connected)*2)
	for _, provID := range connected {
		covered[provID] = true
		if canon := providers.ResolveAlias(provID); canon != "" {
			covered[canon] = true
		}
		if alias := providers.GetProviderAlias(provID); alias != "" {
			covered[alias] = true
		}
	}

	for alias, modelIDs := range providers.ProviderModels {
		if covered[alias] {
			continue
		}
		// Publish a provider once, under the alias upstream uses.
		if canon := providers.ResolveAlias(alias); canon != alias && providers.GetProviderAlias(canon) != alias {
			continue
		}
		if !providers.IsNoAuthProvider(alias) {
			continue
		}
		// Hidden providers serve traffic without being offered. Checked on the
		// canonical id so every spelling of the same provider (mimo-free and its
		// mmf alias) leaves the catalog together — this loop publishes each
		// alias that resolves to itself, so an alias-only check would let one
		// spelling through while blocking the other.
		canonical := providers.ResolveAlias(alias)
		if canonical == "" {
			canonical = alias
		}
		if providers.KnownProviders[canonical].Hidden {
			continue
		}
		for _, modelID := range modelIDs {
			if isDisabled(alias, modelID) || !isLLMModelEntry(alias, alias, alias, modelID, false) {
				continue
			}
			data = appendStaticModel(data, seen, alias, modelID)
		}
	}
	return data
}

// appendStaticModel emits one static-registry entry (fresh-install path).
func appendStaticModel(data []ModelInfoObject, seen map[string]bool, alias, modelID string) []ModelInfoObject {
	fullID := alias + "/" + modelID
	if seen[fullID] {
		return data
	}
	seen[fullID] = true

	var ctxLen, maxOut int
	caps := providers.GetCapabilitiesDetailForModel(alias, modelID)
	if caps.ContextWindow > 0 && ctxLen == 0 {
		ctxLen = caps.ContextWindow
	}
	if maxOut == 0 {
		maxOut = caps.MaxOutput
	}
	ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, modelID)
	return append(data, ModelInfoObject{
		ID:                  fullID,
		Object:              "model",
		OwnedBy:             alias,
		Capabilities:        &caps,
		ContextLength:       optionalTokenLimit(ctxLen),
		MaxCompletionTokens: optionalTokenLimit(maxOut),
		ThinkingLevels:      providers.GetThinkingLevels(alias, modelID),
		Pricing:             pricing.BuildOpenRouterPricing(alias, modelID),
	})
}

// appendLooseCustomModels lists custom models on a fresh install (upstream
// lists every llm-typed custom row when there are no connections at all).
func (h *ChatHandler) appendLooseCustomModels(
	data []ModelInfoObject,
	seen map[string]bool,
	disabled map[string]map[string]bool,
	filterConnected bool,
	usable map[string]bool,
) []ModelInfoObject {
	prefixMap := h.providerNodePrefixMap()
	customs := h.customModelsByProvider()
	alive := h.aliveAliases()
	for providerID, list := range customs {
		if !alive[providerID] {
			continue
		}
		// A custom row whose alias names no live provider is an orphan: the
		// node it pointed at was deleted, or a backup restored rows for a
		// gateway that no longer exists. Upstream never advertises them —
		// buildConnectedProviderIds only emits models for aliases backed by
		// an active connection — and a request for one fails with "no active
		// connections for provider" anyway, so listing it only pollutes the
		// picker. Measured on a real database: 1504 uuid-prefixed rows, all
		// orphaned, went from advertised to hidden.
		if filterConnected && !isUsableProvider(providerID, usable) {
			continue
		}
		// Custom rows are keyed by provider, so this loop is the second way a
		// hidden provider can reach the listing: the static dump above skips it,
		// but an operator-pinned custom model on mimo-free would still publish
		// `mimo-free/<id>` under ?all=1 and on a fresh install.
		if hiddenProvider(providerID) {
			continue
		}
		prefix := providerID
		if mapped, ok := prefixMap[providerID]; ok && mapped != "" {
			prefix = mapped
		}
		for _, cm := range list {
			if !isLLMCustomModel(cm.Type) {
				continue
			}
			if disabled[providerID][cm.ID] || disabled[prefix][cm.ID] {
				continue
			}
			h.registerCustomModelCaps(prefix, providerID, cm)
			// Upstream filters custom rows on their own `type` only — the id
			// heuristic is never applied to a custom model.
			fullID := prefix + "/" + cm.ID
			if seen[fullID] {
				continue
			}
			seen[fullID] = true
			ctxLen, maxOut := declaredTokenLimits(cm)
			caps := providers.GetCapabilitiesDetailForModel(prefix, cm.ID)
			if caps.ContextWindow > 0 && ctxLen == 0 {
				ctxLen = caps.ContextWindow
			}
			if maxOut == 0 {
				maxOut = caps.MaxOutput
			}
			ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, fullID, cm.ID)
			data = append(data, ModelInfoObject{
				ID:                  fullID,
				Object:              "model",
				OwnedBy:             prefix,
				Capabilities:        &caps,
				ContextLength:       optionalTokenLimit(ctxLen),
				MaxCompletionTokens: optionalTokenLimit(maxOut),
				ThinkingLevels:      providers.GetThinkingLevels(prefix, cm.ID),
				Pricing:             pricing.BuildOpenRouterPricing(prefix, cm.ID),
			})
		}
	}
	return data
}

// registerCustomModelCaps publishes the capability flags and token limits
// saved on a custom model so capability lookups elsewhere see them, like
// upstream customModelCaps.
func (h *ChatHandler) registerCustomModelCaps(prefix, providerID string, cm *db.CustomModel) {
	ctxLen, maxOut := declaredTokenLimits(cm)
	if len(cm.Caps) == 0 && ctxLen == 0 && maxOut == 0 {
		return
	}
	var caps providers.Capabilities
	if cm.Caps["vision"] {
		caps.Vision = true
	}
	if cm.Caps["reasoning"] {
		caps.Reasoning = true
	}
	if cm.Caps["search"] {
		caps.Search = true
	}
	if cm.Caps["tools"] {
		caps.Tools = true
	}
	if cm.Caps["image"] || cm.Caps["imageOutput"] {
		caps.ImageOutput = true
	}
	if cm.Caps["audio"] {
		caps.AudioInput = true
	}
	caps.ContextWindow = ctxLen
	caps.MaxOutput = maxOut
	providers.SetCustomModelCaps(prefix, cm.ID, caps)
	if prefix != providerID {
		providers.SetCustomModelCaps(providerID, cm.ID, caps)
	}
}

// declaredTokenLimits reads the limits the operator set on a custom model
// row. Zero means "not declared" and hands the decision back to the substring
// table, so a row saved before these fields existed keeps behaving exactly as
// it did.
func declaredTokenLimits(cm *db.CustomModel) (contextWindow int, maxOutput int) {
	if cm == nil {
		return 0, 0
	}
	return cm.ContextWindow, cm.MaxOutput
}

// declaredTokenLimitsFor returns the limits a custom model row declared for
// one provider/model pair. The row is addressed by the alias the client sees
// or by the provider node's storage id, since a custom row is keyed by the
// latter while /v1/models publishes it under the former. Returns (0, 0) when
// nothing was declared, which hands the decision back to the substring table.
func (h *ChatHandler) declaredTokenLimitsFor(provider, modelID string) (contextWindow int, maxOutput int) {
	if h.Repo == nil || modelID == "" || provider == "" {
		return 0, 0
	}
	bare := modelID
	if _, after, ok := strings.CutLast(modelID, "/"); ok {
		bare = after
	}
	customs := h.customModelsByProvider()
	keys := []string{provider}
	if node, _, err := h.Repo.GetProviderNodeByPrefix(provider); err == nil && node != nil {
		keys = append(keys, node.ID)
	}
	for _, key := range keys {
		for _, cm := range customs[key] {
			if cm.ID == bare {
				return declaredTokenLimits(cm)
			}
		}
	}
	return 0, 0
}

// fillTokenLimitGaps completes a (context, output) pair from the substring
// token table. It only runs after the capability chain, so it fills a gap the
// chain left (e.g. an operator declared only the window) and never overrides a
// value the capabilities already report.
func fillTokenLimitGaps(ctxLen, maxOut int, ids ...string) (int, int) {
	for _, id := range ids {
		if ctxLen != 0 && maxOut != 0 {
			break
		}
		tableCtx, tableMax := providers.GetModelTokenLimits(id)
		if ctxLen == 0 {
			ctxLen = tableCtx
		}
		if maxOut == 0 {
			maxOut = tableMax
		}
	}
	return ctxLen, maxOut
}

// optionalTokenLimit boxes a token limit for ModelInfoObject: a non-positive
// value is "nothing known", which the entry omits rather than publishes.
func optionalTokenLimit(limit int) *int {
	if limit <= 0 {
		return nil
	}
	return &limit
}

// comboIndex is the per-request combo catalogue shared by appendCombos and the
// seat walk. Reading one combo used to be a DB round trip, so a single combo
// listing issued several of them (one per seat, plus a settings read inside
// each) and a cyclic definition turned that into an unbounded query loop.
type comboIndex map[string][]string

// loadComboIndex reads every combo's seat list once. Rows whose models column
// is not a JSON array contribute no entry: they carry no seats to publish.
func loadComboIndex(combos []*models.Combo) comboIndex {
	index := make(comboIndex, len(combos))
	for _, combo := range combos {
		if combo == nil || combo.Name == "" {
			continue
		}
		var seats []string
		if json.Unmarshal([]byte(combo.Models), &seats) != nil {
			continue
		}
		normalizeWebComboSeats(combo.Kind, seats)
		index[combo.Name] = seats
	}
	return index
}

// webSeatSuffixes are the seat suffixes the dashboard uses for the webSearch /
// webFetch entries it publishes on a provider (web/src/lib/mediaTypes.ts and
// upstream src/app/api/v1/models/route.js, which appends `<alias>/search` and
// `<alias>/fetch`). Such a seat is a web tool, not a chat model: it carries no
// window of its own, and letting one vote on the minimum would publish the
// capability floor as if the whole combo had it.
var webSeatSuffixes = [...]string{"/search", "/fetch"}

// isNonLLMComboSeat reports whether a seat names a web search / fetch endpoint
// rather than a chat model. Mirrors the non-LLM filter /v1/models already
// applies per provider entry (isLLMModelEntry), which upstream's comboSeatLimits
// has no equivalent of and which therefore folds the floor into a web seat.
func isNonLLMComboSeat(seat string) bool {
	slash := strings.IndexByte(seat, '/')
	if slash <= 0 {
		return false
	}
	for _, suffix := range webSeatSuffixes {
		if strings.EqualFold(seat[slash:], suffix) {
			return true
		}
	}
	return false
}

// comboSeatCapabilities resolves one concrete "provider/model" seat to its
// capability block, mirroring upstream comboSeatCapabilities: the seat's
// prefix is a UI alias, and the tables are keyed by provider id, so the alias
// is mapped first.
func (h *ChatHandler) comboSeatCapabilities(seat string, connMap ...map[string]*ModelInfo) providers.CapabilitiesDetail {
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	providerID, modelID := "", seat
	if info := h.resolveModelEntryGuarded(context.TODO(), seat, nil, cm); info != nil {
		providerID, modelID = info.Provider, info.Model
	} else if slash := strings.IndexByte(seat, '/'); slash > 0 {
		prefix := seat[:slash]
		modelID = seat[slash+1:]
		providerID = providers.ResolveAlias(prefix)
	}
	// Strip a trailing thinking suffix like "(max)" before the capability
	// lookup: the tables are keyed by the bare model id, and a suffixed seat
	// would resolve to the floor capability instead of the model's own block.
	modelID = thinking.StripSuffix(modelID)
	return providers.GetCapabilitiesDetailForModel(providerID, modelID)
}

// comboSeatLimits walks a combo's whole seat tree and returns the context
// window and max output the combo advertises. "min" (the default, the unset
// mode) narrows to the smallest seat window so the combo only promises what
// every seat agrees on; "max" advertises the widest seat window so a fallback
// chain that fails past a small-window seat can still advertise its full
// window; "custom" advertises the operator-declared ContextWindow when set,
// otherwise falling back to min.
//
// A seat that is itself a combo name contributes its own leaves' result, and
// cycles are cut: a name already on the walk contributes nothing, which bounds
// a self-referencing combo (upstream's `visiting` set).
func (h *ChatHandler) comboSeatLimits(index comboIndex, comboName string, settings *db.SettingsData, connMap ...map[string]*ModelInfo) (contextWindow, maxOutput int) {
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	visiting := make(map[string]bool, 4)
	visiting[comboName] = true
	minWindow, maxWindow, maxOut := h.comboSeatWindowRange(index, index[comboName], visiting, settings, cm)
	cs := comboStrategyFor(settings, comboName)
	return resolveComboContextWindow(cs.ContextWindowMode, cs.ContextWindow, minWindow, maxWindow), maxOut
}

// resolveComboContextWindow picks the window a combo advertises from its
// stored mode and the range its seats span. It mirrors upstream's
// resolveComboContextWindow (src/lib/db/repos/combosRepo.js): "custom" wins
// with a positive stored value, "max" advertises the widest seat, and
// everything else (including an unset mode) advertises the narrowest.
func resolveComboContextWindow(mode string, custom, minWindow, maxWindow int) int {
	if mode == db.ComboWindowModeCustom && custom > 0 {
		return custom
	}
	if mode == db.ComboWindowModeMax && maxWindow > 0 {
		return maxWindow
	}
	return minWindow
}

// comboStrategyFor returns the stored strategy row for a combo, or the zero
// value when settings were not loaded or the combo has no row. The zero row's
// unset ContextWindowMode is "min", so callers get the default mode.
func comboStrategyFor(settings *db.SettingsData, comboName string) db.ComboStrategy {
	if settings == nil || comboName == "" {
		return db.ComboStrategy{}
	}
	return settings.ComboStrategies[comboName]
}

// comboSeatWindowRange walks one level of a combo's seat list and returns the
// narrowest and widest context window its seats span, plus the narrowest max
// output. The widest window is what "max" mode advertises; the narrowest is
// what the default mode promises.
//
// A seat that is itself a combo name contributes *its own effective window*,
// not just its leaves': upstream resolves the nested combo's mode before the
// parent folds it (route.js comboSeatLimits calls resolveComboContextWindow on
// each nested result). Folding raw leaves instead made a nested combo's "max"
// or "custom" choice invisible to its parent, so a parent in min mode
// advertised the nested combo's narrowest leaf even when the nested combo
// promised more.
//
// Cycles are cut: a name already on the walk contributes nothing, which bounds
// a self-referencing combo (upstream's `visiting` set).
func (h *ChatHandler) comboSeatWindowRange(index comboIndex, seats []string, visiting map[string]bool, settings *db.SettingsData, cm map[string]*ModelInfo) (minWindow, maxWindow, maxOutput int) {
	for _, seat := range seats {
		if !strings.Contains(seat, "/") {
			nested, ok := index[seat]
			if !ok || visiting[seat] {
				continue
			}
			visiting[seat] = true
			nestedMin, nestedMax, nestedOut := h.comboSeatWindowRange(index, nested, visiting, settings, cm)
			delete(visiting, seat)
			ncs := comboStrategyFor(settings, seat)
			effective := resolveComboContextWindow(ncs.ContextWindowMode, ncs.ContextWindow, nestedMin, nestedMax)
			minWindow, maxWindow, maxOutput = foldWindowRange(minWindow, maxWindow, maxOutput, effective, nestedOut)
			continue
		}
		if isNonLLMComboSeat(seat) {
			continue
		}
		caps := h.comboSeatCapabilities(seat, cm)
		minWindow, maxWindow, maxOutput = foldWindowRange(minWindow, maxWindow, maxOutput, caps.ContextWindow, caps.MaxOutput)
	}
	return minWindow, maxWindow, maxOutput
}

// foldWindowRange widens the observed window range with one candidate and
// narrows max output to the smallest positive value. Zero means "unknown", so
// it never becomes a bound and never suppresses a value another seat knows.
func foldWindowRange(minWindow, maxWindow, maxOutput, candidateWindow, candidateMax int) (int, int, int) {
	if candidateWindow > 0 {
		if minWindow == 0 || candidateWindow < minWindow {
			minWindow = candidateWindow
		}
		if candidateWindow > maxWindow {
			maxWindow = candidateWindow
		}
	}
	if candidateMax > 0 && (maxOutput == 0 || candidateMax < maxOutput) {
		maxOutput = candidateMax
	}
	return minWindow, maxWindow, maxOutput
}

// CombosModelBucket is the disabledModels bucket combo names are filed under.
// /v1/models publishes a combo as a bare model id rather than under a provider
// prefix, so it needs its own bucket instead of borrowing a provider's.
const CombosModelBucket = "combos"

// publishedLLMCombo reports whether /v1/models (the LLM list) publishes this
// combo. No kind, or an explicit "llm" kind, means an LLM combo;
// webSearch/webFetch combos only appear under /v1/models/web.
func publishedLLMCombo(combo *models.Combo) bool {
	if combo == nil || combo.Name == "" {
		return false
	}
	if combo.Kind == nil {
		return true
	}
	kind := strings.TrimSpace(*combo.Kind)
	return kind == "" || kind == "llm"
}

// appendCombos lists combo names with the union of their leaf capabilities,
// matching upstream aggregateComboCapabilities, plus the combo-wide token
// limits upstream comboSeatLimits derives.
func (h *ChatHandler) appendCombos(data []ModelInfoObject, seen map[string]bool, isDisabled func(provider, modelID string) bool) []ModelInfoObject {
	if h.Repo == nil {
		return data
	}
	// One settings read for the whole page: the per-combo window mode lives in
	// comboStrategies, and reading it per combo is an N+1 on the ledger.
	settings, _ := h.Repo.GetSettings()
	var connMap map[string]*ModelInfo
	if conns, err := h.Repo.GetProviderConnections("", false); err == nil {
		connMap = make(map[string]*ModelInfo, len(conns)*4)
		for _, conn := range conns {
			if conn == nil || conn.Provider == "" {
				continue
			}
			info := &ModelInfo{Provider: conn.Provider, ConnectionID: conn.ID}
			connMap[conn.ID] = info
			if conn.Name != nil && *conn.Name != "" {
				connMap[*conn.Name] = info
				normName := strings.ToLower(strings.ReplaceAll(*conn.Name, " ", "-"))
				connMap[normName] = info
				connMap[strings.ToLower(*conn.Name)] = info
			}
		}
	}
	combos, err := h.Repo.GetCombos()
	if err != nil {
		return data
	}
	index := loadComboIndex(combos)
	for _, combo := range combos {
		if !publishedLLMCombo(combo) || seen[combo.Name] {
			continue
		}
		// Combos are part of the published list, so they are switchable on the
		// Models page like any other row. The bucket is separate because the
		// id is bare and belongs to no provider prefix.
		if isDisabled != nil && isDisabled(CombosModelBucket, combo.Name) {
			continue
		}
		seen[combo.Name] = true

		entry := ModelInfoObject{
			ID:      combo.Name,
			Object:  "model",
			OwnedBy: "combo",
		}
		if caps, ok := h.aggregateComboCapabilities(combo, connMap); ok {
			entry.Capabilities = caps
		}
		// Upstream publishes the combo-wide limits at the top level too (any
		// seat can serve the request, so the window is the smallest one in the
		// tree). A combo with no LLM seat at all publishes neither key rather
		// than a guess.
		contextWindow, maxOutput := h.comboSeatLimits(index, combo.Name, settings, connMap)
		entry.ContextLength = optionalTokenLimit(contextWindow)
		entry.MaxCompletionTokens = optionalTokenLimit(maxOutput)

		// Pricing: inherit from first leaf model
		if combo.Models != "" {
			var leaves []string
			if err := json.Unmarshal([]byte(combo.Models), &leaves); err == nil && len(leaves) > 0 {
				normalizeWebComboSeats(combo.Kind, leaves)
				if flattened, err := h.flattenComboModels(context.TODO(), leaves); err == nil && len(flattened) > 0 {
					first := flattened[0]
					if info := h.resolveModelEntryGuarded(context.TODO(), first, nil, connMap); info != nil && info.Provider != "" && info.Model != "" {
						entry.Pricing = pricing.BuildOpenRouterPricing(info.Provider, info.Model)
					} else if slash := strings.Index(first, "/"); slash > 0 {
						entry.Pricing = pricing.BuildOpenRouterPricing(first[:slash], first[slash+1:])
					}
				}
			}
		}

		data = append(data, entry)
	}
	return data
}

// aggregateComboCapabilities folds the leaf capabilities with upstream's
// aggregateComboCapabilities rules (`some` for most booleans, `every` for
// tools, first-leaf thinking fields, narrowest contextWindow, widest
func (h *ChatHandler) aggregateComboCapabilities(combo *models.Combo, connMap ...map[string]*ModelInfo) (*providers.ComboCapabilities, bool) {
	if combo == nil || combo.Models == "" {
		return nil, false
	}
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	var leaves []string
	if err := json.Unmarshal([]byte(combo.Models), &leaves); err != nil || len(leaves) == 0 {
		return nil, false
	}
	normalizeWebComboSeats(combo.Kind, leaves)
	flattened, flatErr := h.flattenComboModels(context.TODO(), leaves)
	if flatErr != nil {
		flattened = leaves
	}

	caps := make([]providers.CapabilitiesDetail, 0, len(flattened))
	for _, leaf := range flattened {
		// Upstream aggregateComboCapabilities takes the provider's per-model
		// capability block verbatim. A live catalog resolver may publish a
		// whole block instead (kiro does: {thinking, agentic}), and then the
		// static table is no longer what describes this model, so its limits
		// must not be folded in as if they were known.
		if live, ok := h.liveCapabilityLeaf(leaf, cm); ok {
			caps = append(caps, providers.CapabilitiesDetail{
				ThinkingCanDisable: true,
				Reasoning:          live.Capabilities.Thinking,
				ContextWindow:      live.ContextLength,
				MaxOutput:          live.MaxOutput,
			})
			continue
		}
		providerID, modelID := "", leaf
		if info := h.resolveModelEntryGuarded(context.TODO(), leaf, nil, cm); info != nil {
			providerID, modelID = info.Provider, info.Model
		}
		caps = append(caps, providers.GetCapabilitiesDetailForModel(providerID, modelID))
	}
	merged, ok := providers.AggregateComboCapabilities(caps)
	if !ok {
		return nil, false
	}
	return &merged, true
}

// liveCapabilityLeaf returns the live capability block describing a combo
// seat, when a live catalog resolver publishes one for it. The connection for
// the seat's provider is resolved first because the live catalogs are
// per-connection (kiro: whoami + model list, grok-cli: /models).
func (h *ChatHandler) liveCapabilityLeaf(seat string, connMap ...map[string]*ModelInfo) (LiveModel, bool) {
	if h.Repo == nil {
		return LiveModel{}, false
	}
	var cm map[string]*ModelInfo
	if len(connMap) > 0 {
		cm = connMap[0]
	}
	info := h.resolveModelEntryGuarded(context.TODO(), seat, nil, cm)
	if info == nil {
		return LiveModel{}, false
	}
	conns, err := h.Repo.GetProviderConnections(info.Provider, true)
	if err != nil || len(conns) == 0 {
		return LiveModel{}, false
	}
	conn := conns[0]
	var connData shared.ConnectionData
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &connData)
	}
	for _, live := range h.resolveLiveCatalog(context.Background(), conn, &connData, info.Provider) {
		if live.Capabilities != nil && live.ID == info.Model {
			return live, true
		}
	}
	return LiveModel{}, false
}

func finalizeModels(data []ModelInfoObject) []ModelInfoObject {
	if data == nil {
		return []ModelInfoObject{}
	}
	return data
}

// providerNodePrefixMap maps providerNode.id → its registered display prefix.
func (h *ChatHandler) providerNodePrefixMap() map[string]string {
	if h.Repo == nil {
		return nil
	}
	prefixMap, err := h.Repo.GetProviderNodePrefixMap()
	if err != nil {
		return nil
	}
	return prefixMap
}

// customModelsByProvider indexes kv.customModels rows by their stored
// providerAlias so a connection can pick up the models registered for it.
func (h *ChatHandler) customModelsByProvider() map[string][]*db.CustomModel {
	out := make(map[string][]*db.CustomModel)
	if h.Repo == nil {
		return out
	}
	customs, err := h.Repo.GetCustomModels()
	if err != nil {
		return out
	}
	for _, cm := range customs {
		if cm == nil || cm.ProviderAlias == "" || cm.ID == "" {
			continue
		}
		out[cm.ProviderAlias] = append(out[cm.ProviderAlias], cm)
	}
	return out
}

// aliveAliases is the set of provider aliases that name something that can
// actually serve a request: a built-in registry provider, a known static
// alias, a configured compatible node (by id or by its prefix), or any
// provider that has at least one connection row.
//
// A custom model whose providerAlias is not in this set is an orphan — the
// node it belonged to was deleted, or a backup restored rows for a gateway
// that no longer exists. Upstream never advertises those
// (buildConnectedProviderIds only emits models for aliases backed by an
// active connection), and a request for one fails with "no active
// connections for provider" anyway, so listing it only pollutes the picker.
//
// ProviderAliasMap is load-bearing: `gh`, `oc`, `cl` and `cbai` are aliases
// (github, opencode, cline, codebuddy-intl), not connections, and must keep
// being listed. Dropping them would hide working routes.
func (h *ChatHandler) aliveAliases() map[string]bool {
	alive := make(map[string]bool)
	for id := range providers.KnownProviders {
		alive[id] = true
	}
	for alias := range providers.ProviderAliasMap {
		alive[alias] = true
	}
	if h.Repo == nil {
		return alive
	}
	if nodes, err := h.Repo.GetProviderNodes(); err == nil {
		prefixes := h.providerNodePrefixMap()
		for _, n := range nodes {
			if n == nil || n.ID == "" {
				continue
			}
			alive[n.ID] = true
			if p := prefixes[n.ID]; p != "" {
				alive[p] = true
			}
		}
	}
	if conns, err := h.Repo.GetProviderConnections("", false); err == nil {
		for _, c := range conns {
			if c == nil || c.Provider == "" {
				continue
			}
			alive[c.Provider] = true
		}
	}
	return alive
}

// modelAliasTargets returns the alias name → target model mapping. Upstream
// merges those targets into the owning provider's list instead of publishing
// the alias key as its own model.
func (h *ChatHandler) modelAliasTargets() map[string]string {
	out := make(map[string]string)
	if h.Repo == nil {
		return out
	}
	aliases, err := h.Repo.GetModelAliases()
	if err != nil {
		return out
	}
	for name, target := range aliases {
		if name == "" || target == "" {
			continue
		}
		out[name] = target
	}
	return out
}

// BuildModelsListResult exposes the model-list builder to the dashboard, which
// needs the same catalog the engine route serves but without the per-key
// access filter: a dashboard session is not an engine API key, so the engine
// route answers 401 to the SPA. mode is the caller's choice; the dashboard
// uses ListModeCatalog to see every model the gateway can route.
func (h *ChatHandler) BuildModelsListResult(ctx context.Context, mode ModelsListMode) ModelsListResult {
	return h.buildModelsListResult(ctx, mode)
}

// ListModeCatalog is the mode that forces the full static catalog dump plus
// custom models, regardless of how many connections are configured.
const ListModeCatalog = modeListCatalog
