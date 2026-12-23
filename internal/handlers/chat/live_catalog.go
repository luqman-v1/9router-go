package chat

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/shared"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Live model discovery for /v1/models, ported from the upstream
// LIVE_MODEL_RESOLVERS in src/app/api/v1/models/route.js.
//
// Upstream prefers a provider's live catalog over the static registry when a
// connection exists and no explicit enabledModels are configured, which is why
// `kiro` publishes `auto`/`minimax-m2.1` variants that are not in the registry
// and `grok-cli` publishes only the model its account may use.

const (
	liveCatalogTTL       = 5 * time.Minute
	liveCatalogFastHTTP  = 10 * time.Second
	kiroCatalogHTTP      = 30 * time.Second
	kiroDefaultRegion    = "us-east-1"
	kiroDefaultContext   = 200_000
	grokCLIBaseURL       = "https://cli-chat-proxy.grok.com/v1"
	grokCLIVersion       = providers.GrokCLIVersion
	grokCLIUserAgent     = providers.GrokCLIUserAgent
	grokCLIIdentifier    = providers.GrokCLIClientIdentifier
	grokCLIDefaultModel  = "grok-build"
	grokCLIDefaultCtxLen = 500_000
	grokCLIDefaultMaxOut = 64_000
)

var (
	kiroCatalogBaseURL = "https://q.%s.amazonaws.com"
	grokCLICatalogURL  = grokCLIBaseURL + "/models"
)

// LiveCapabilities is the capability block a live resolver can publish
// alongside a model. Kiro does (upstream buildVariants emits
// {thinking, agentic} per synthetic variant); grok-cli does not.
type LiveCapabilities struct {
	Thinking bool `json:"thinking"`
	Agentic  bool `json:"agentic"`

	// A catalogue may also state the model's real windows and effort levels.
	// Carrying them here lets the listing publish the provider's own numbers,
	// so no client has to hard-code an override for a model the provider
	// already describes.
	Vision             bool     `json:"vision,omitempty"`
	ContextWindow      int      `json:"contextWindow,omitempty"`
	MaxOutput          int      `json:"maxOutput,omitempty"`
	ThinkingLevels     []string `json:"thinkingLevels,omitempty"`
	ThinkingDefault    string   `json:"thinkingDefault,omitempty"`
	ThinkingCanDisable bool     `json:"thinkingCanDisable,omitempty"`
}

// LiveModel is one entry of a provider's live catalog.
type LiveModel struct {
	ID            string
	Name          string
	ContextLength int
	MaxOutput     int
	Capabilities  *LiveCapabilities
	// CompletionChat is Mistral's capabilities.completion_chat flag. Nil means
	// the feed did not state one; false marks an embedding/OCR/speech model
	// that must not appear in the Vibe chat catalog.
	CompletionChat *bool
	// LimitsAuthoritative marks a catalogue whose ContextLength/MaxOutput are
	// the provider's own numbers for this exact model, not a best guess. They
	// then outrank the static substring table, which only knows model families
	// and would otherwise report a neighbouring model's window.
	LimitsAuthoritative bool
	// Formats is the lane contract the feed itself declared for this model
	// (OpenCode's api + recommended_api). Nil means the feed stated no lane,
	// so routing keeps the static tables.
	Formats *providers.ModelFormats
}

type liveCatalogEntry struct {
	expiresAt time.Time
	models    []LiveModel
}

var liveCatalogStore = struct {
	mu      sync.RWMutex
	entries map[string]liveCatalogEntry
}{entries: make(map[string]liveCatalogEntry)}

// pinnedEnabledModels adopts upstream #782: a connection with a pinned model
// list already publishes exactly that list, so a live catalog adds nothing.
func pinnedEnabledModels(cd *shared.ConnectionData) bool {
	if cd == nil || cd.ProviderSpecificData == nil {
		return false
	}
	switch v := cd.ProviderSpecificData["enabledModels"].(type) {
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	}
	return false
}

func (h *ChatHandler) PrewarmLiveCatalogs(ctx context.Context) {
	if h == nil || h.Repo == nil || ctx == nil {
		return
	}
	conns, err := h.Repo.GetProviderConnections("", false)
	if err != nil {
		return
	}
	for _, conn := range conns {
		if conn == nil || conn.IsActive == 0 {
			continue
		}
		var connData shared.ConnectionData
		if conn.Data != "" {
			_ = json.Unmarshal([]byte(conn.Data), &connData)
		}
		h.resolveLiveCatalog(ctx, conn, &connData, conn.Provider)
	}
}

// resolveLiveCatalog returns the live catalog for a provider connection from
// the cache layers ONLY — the in-memory store, then the KV copy written by the
// last refresh (dashboard sync or the daily background job). It NEVER fetches:
// a slow or dead provider must not stall /v1/models, which previously waited
// out the full 30s kiro timeout on every request after the 5-minute cache
// expired. A provider whose catalog has never been refreshed falls back to
// the static registry in the caller.
//
// Deliberate divergence from upstream (LIVE_MODEL_RESOLVERS in
// src/app/api/v1/models/route.js), which fetches in the request path: this
// build moves discovery to POST /api/models/live-catalog/refresh and
// StartBackgroundLiveCatalogRefresh.
//
// pinnedEnabledModels reports whether the operator pinned a model list on the
// connection. Pinned connections (upstream d329f9f4) already publish exactly
// that list, so a live catalog cannot add anything — the read path skips them
// here and the refresh sweep never calls their upstream.
func (h *ChatHandler) resolveLiveCatalog(ctx context.Context, conn *models.ProviderConnection, connData *shared.ConnectionData, providerID string) []LiveModel {
	if conn == nil || connData == nil {
		return nil
	}
	if pinnedEnabledModels(connData) {
		return nil
	}
	if !hasLiveCatalogResolver(providerID) {
		return nil
	}
	accessToken := connData.AccessToken
	if accessToken == "" {
		accessToken = connData.APIKey
	}
	if accessToken == "" && providerID != "opencode" && providerID != "oc" {
		return nil
	}

	cacheKey := liveCatalogKey(providerID, conn, connData)
	if cached, ok := liveCatalogCached(cacheKey); ok {
		return cached
	}
	persisted := h.loadPersistedLiveCatalog(providerID, conn.ID, conn, connData)
	if len(persisted) == 0 {
		return nil
	}
	liveCatalogStoreModels(cacheKey, persisted)
	// Upstream publishes formats/token limits from live discovery at store
	// time; keep that feature under the cache-only divergence.
	publishLiveModelFormats(providerID, persisted)
	publishLiveTokenLimits(providerID, persisted)
	return persisted
}

func liveCatalogKey(providerID string, conn *models.ProviderConnection, connData *shared.ConnectionData) string {
	seed := providerID
	if psd := connData.ProviderSpecificData; psd != nil {
		if s, _ := psd["profileArn"].(string); s != "" {
			seed += "|" + s
		} else if s, _ := psd["clientId"].(string); s != "" {
			seed += "|" + s
		}
	}
	if seed == providerID {
		seed += "|" + conn.ID + "|" + liveCatalogRefreshToken(conn) + "|" + connData.AccessToken + "|" + connData.APIKey
	}
	return seed
}

func liveCatalogRefreshToken(conn *models.ProviderConnection) string {
	if conn == nil || conn.Data == "" {
		return ""
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
		return ""
	}
	value, _ := raw["refreshToken"].(string)
	return value
}

func liveCatalogCached(key string) ([]LiveModel, bool) {
	liveCatalogStore.mu.RLock()
	defer liveCatalogStore.mu.RUnlock()
	entry, ok := liveCatalogStore.entries[key]
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}
	return entry.models, true
}

func liveCatalogStoreModels(key string, discovered []LiveModel) {
	liveCatalogStore.mu.Lock()
	defer liveCatalogStore.mu.Unlock()
	liveCatalogStore.entries[key] = liveCatalogEntry{expiresAt: time.Now().Add(liveCatalogTTL), models: discovered}
}

func liveCatalogStale(key string) ([]LiveModel, bool) {
	liveCatalogStore.mu.RLock()
	defer liveCatalogStore.mu.RUnlock()
	entry, ok := liveCatalogStore.entries[key]
	if !ok || len(entry.models) == 0 || time.Now().Before(entry.expiresAt) {
		return nil, false
	}
	return entry.models, true
}

func publishLiveModelFormats(providerID string, models []LiveModel) {
	declared := make(map[string]providers.ModelFormats)
	for _, model := range models {
		if model.Formats == nil {
			continue
		}
		declared[model.ID] = *model.Formats
	}
	if len(declared) == 0 {
		return
	}
	providers.SetDynamicModelFormats(providerID, declared)
}

func publishLiveTokenLimits(providerID string, discovered []LiveModel) {
	limits := make(map[string][2]int, len(discovered))
	for _, model := range discovered {
		if !model.LimitsAuthoritative {
			continue
		}
		if model.ContextLength <= 0 && model.MaxOutput <= 0 {
			continue
		}
		limits[model.ID] = [2]int{model.ContextLength, model.MaxOutput}
	}
	providers.RegisterLiveProviderTokenLimits(providerID, limits)
}

func declaredModelFormats(entry map[string]any) *providers.ModelFormats {
	lanes := map[string]string{}
	if api, ok := entry["api"].(map[string]any); ok {
		for name := range api {
			if lane, ok := laneFormat(name); ok {
				lanes[lane] = name
			}
		}
	}
	if recommended, ok := entry["recommended_api"].(string); ok {
		if lane, ok1 := laneFormat(recommended); ok1 {
			lanes[lane] = recommended
		}
	}
	if len(lanes) == 0 {
		return nil
	}
	supported := make([]string, 0, len(lanes))
	for lane := range lanes {
		supported = append(supported, lane)
	}
	slices.Sort(supported)
	target := supported[0]
	if recommended, ok := entry["recommended_api"].(string); ok {
		if lane, ok1 := laneFormat(recommended); ok1 {
			target = lane
		}
	}
	return &providers.ModelFormats{TargetFormat: target, SupportedFormats: supported}
}

func laneFormat(name string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "chat-completions", "chat_completions", "openai":
		return providers.FormatOpenAI, true
	case "responses", "openai-responses":
		return providers.FormatOpenAIResponses, true
	case "messages":
		return providers.FormatClaude, true
	}
	return "", false
}

// InvalidateLiveCatalog purges cached live catalog entries for a provider.
// If providerID is empty, it purges all cached entries. Memory-only: the
// persisted KV copy is not touched here — use InvalidateLiveCatalogPersisted
// when the operator's delete must also stop the KV rehydration.
func InvalidateLiveCatalog(providerID string) {
	liveCatalogStore.mu.Lock()
	defer liveCatalogStore.mu.Unlock()
	if providerID == "" {
		liveCatalogStore.entries = make(map[string]liveCatalogEntry)
		return
	}
	prefix := providerID + "|"
	for k := range liveCatalogStore.entries {
		if k == providerID || strings.HasPrefix(k, prefix) {
			delete(liveCatalogStore.entries, k)
		}
	}
}

// InvalidateLiveCatalogPersisted additionally deletes the persisted KV
// records so a later resolveLiveCatalog cannot rehydrate the purged catalog
// from disk. KV records are keyed by connection id, so the purge reads each
// record's Provider field: only that provider's connections are dropped.
// An empty providerID purges every record — matching the memory purge.
func InvalidateLiveCatalogPersisted(repo *db.Repo, providerID string) {
	if repo == nil {
		return
	}
	kv, err := repo.GetKVScope(liveCatalogKVScope)
	if err != nil {
		return
	}
	for connID, raw := range kv {
		if providerID != "" {
			var rec persistedLiveCatalog
			if json.Unmarshal([]byte(raw), &rec) != nil || rec.Provider != providerID {
				continue
			}
		}
		if err := repo.DeleteKV(liveCatalogKVScope, connID); err != nil {
			log.Warn("live-catalog", "kv invalidate failed", "conn", connID, "error", err)
		}
	}
	liveCatalogKVSnapshotReset()
}
