package providers

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/atomicfile"
	"9router/proxy/internal/pricing"

	"9router/proxy/internal/log"
)

const (
	ModelsDevCatalogURL = "https://models.dev/api.json"
	CatalogSyncInterval = 24 * time.Hour
)

// SyncedModelModalities holds extracted capabilities from models.dev for a single model ID.
type SyncedModelModalities struct {
	Vision     bool `json:"vision"`
	PDF        bool `json:"pdf"`
	AudioInput bool `json:"audioInput"`
	VideoInput bool `json:"videoInput"`
}

// SyncedModelLimits holds token limits for a provider/model pair.
type SyncedModelLimits struct {
	ContextWindow int `json:"contextWindow,omitempty"`
	MaxOutput     int `json:"maxOutput,omitempty"`
}

// SyncedModelPricing holds synced list prices from models.dev for a
// provider/model pair. Pointers distinguish an absent rate from an explicit
// zero so "free" prices are preserved instead of being dropped.
// SyncedLongContextPricing holds the per-tier rates above a context threshold.
type SyncedLongContextPricing struct {
	Threshold          int      `json:"threshold"`
	InputPer1M         *float64 `json:"input,omitempty"`
	OutputPer1M        *float64 `json:"output,omitempty"`
	CachedPer1M        *float64 `json:"cached,omitempty"`
	ReasoningPer1M     *float64 `json:"reasoning,omitempty"`
	CacheCreationPer1M *float64 `json:"cache_creation,omitempty"`
}

// SyncedModelPricing holds synced list prices from models.dev for a
// provider/model pair. Pointers distinguish an absent rate from an explicit
// zero so "free" prices are preserved instead of being dropped.
type SyncedModelPricing struct {
	InputPer1M         *float64                  `json:"input,omitempty"`
	OutputPer1M        *float64                  `json:"output,omitempty"`
	CachedPer1M        *float64                  `json:"cached,omitempty"`
	ReasoningPer1M     *float64                  `json:"reasoning,omitempty"`
	CacheCreationPer1M *float64                  `json:"cache_creation,omitempty"`
	LongContext        *SyncedLongContextPricing `json:"long_context,omitempty"`
}

// SyncedCatalog represents the processed catalog file written to disk / kept in
// memory. The file is shared with upstream, whose writer emits `syncedAt` as
// epoch milliseconds and adds `v`/`etag` fields — so SyncedAt is written as an
// ISO string and decoded leniently, and the modality map is keyed
// "<provider>:<model>" the way upstream keys it.
type SyncedCatalog struct {
	Version   int                                     `json:"v,omitempty"`
	ETag      string                                  `json:"etag,omitempty"`
	SyncedAt  string                                  `json:"syncedAt,omitempty"`
	Models    map[string]SyncedModelModalities        `json:"models"`
	Providers map[string]map[string]SyncedModelLimits `json:"providers"`
	Prices    map[string]SyncedModelPricing           `json:"prices,omitempty"`
}

// UnmarshalJSON accepts syncedAt as either an ISO string (this build's writer)
// or epoch milliseconds (upstream's writer), and tolerates it being absent —
// this build omits the field on the way out. Decoding it as []byte, as an
// earlier version did, makes encoding/json/v2 demand base64 and reject both
// real shapes, so LoadCatalogFromFile could never read a catalog back.
func (c *SyncedCatalog) UnmarshalJSON(data []byte) error {
	type alias SyncedCatalog
	aux := struct {
		SyncedAt any `json:"syncedAt"`
		*alias
	}{alias: (*alias)(c)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	switch v := aux.SyncedAt.(type) {
	case nil:
		c.SyncedAt = ""
	case string:
		c.SyncedAt = v
	case float64:
		c.SyncedAt = time.UnixMilli(int64(v)).UTC().Format(time.RFC3339)
	default:
		return fmt.Errorf("catalog syncedAt: unexpected type %T", v)
	}
	return nil
}

type CatalogSyncState struct {
	Running    bool   `json:"running"`
	LastSync   string `json:"lastSync,omitempty"`
	LastError  string `json:"lastError,omitempty"`
	ETag       string `json:"etag,omitempty"`
	ModelCount int    `json:"modelCount"`
}

var (
	catalogMu     sync.RWMutex
	globalCatalog *SyncedCatalog
	syncState     CatalogSyncState
	syncStateMu   sync.Mutex
)

// ProviderAliases maps 9router provider IDs to models.dev provider IDs for limit resolution.
var ProviderAliases = map[string]string{
	"glm":    "zai",
	"glm-cn": "zhipuai",
	// The ZCode start-plan lane is served from the Z.ai coding-plan catalog.
	// Without this mapping `zcode/glm-5.4` misses models.dev's 1M entry and
	// falls through to the `*glm-5*` 200k pattern. This is only a catalog
	// lookup key — routing and credentials stay strictly zcode-owned.
	"zcode":         "zai-coding-plan",
	"claude":        "anthropic",
	"gemini":        "google",
	"kimi":          "moonshotai",
	"kimi-cn":       "moonshotai-cn",
	"qwen":          "alibaba",
	"qwen-cn":       "alibaba-cn",
	"zhipu":         "zhipuai",
	"hunyuan":       "tencent",
	"doubao":        "volcengine",
	"cloudflare-ai": "cloudflare-workers-ai",
	// models.dev files Together under "togetherai" and the Codex OAuth lane
	// serves OpenAI's own catalog (gpt-daybreak-* carry their API windows there).
	"together":     "togetherai",
	"codex":        "openai",
	"kilo-gateway": "kilo",
	"github":       "github-copilot",
	// OpenCode's free tier ships as a user-created "openai-compatible-chat-*"
	// node, so the catalog lookup is keyed by that generated id. models.dev
	// files the same weights under `opencode`, and without this mapping every
	// zen/* model missed the catalog and fell through to the substring table
	// (128000/4096) even though the catalog carries the real window.
	"openai-compatible-chat-opencode-free-bridge": "opencode",
	// The opencode-acp lane serves the same weights through the OpenCode CLI,
	// and models.dev files them under `opencode`. The mapping is only a
	// catalog lookup key — routing and credentials stay strictly
	// opencode-acp-owned.
	"opencode-acp": "opencode",
}

// GetCatalogState returns the current synchronization state.
func GetCatalogState() CatalogSyncState {
	syncStateMu.Lock()
	defer syncStateMu.Unlock()
	return syncState
}

// catalogBaseID normalizes a model id the way both this sync and upstream's
// sync.js baseId() do: lowercase, then keep only the part after the last "/"
// and before the first ":" ("claude-opus-4-thinking:8192" -> "claude-opus-4-thinking").
func catalogBaseID(modelID string) string {
	base := strings.ToLower(modelID)
	if idx := strings.Index(base, "/"); idx != -1 {
		base = base[idx+1:]
	}
	if idx := strings.Index(base, ":"); idx != -1 {
		base = base[:idx]
	}
	return base
}

// catalogProviderKeys returns every provider spelling that may own a catalog
// entry for providerID. Upstream files limits per registry entry, while
// /v1/models publishes short aliases (e.g. `oc` for `opencode`), so a lookup
// must consider the id itself, its canonical id, the models.dev id those two
// map to, and every local alias that resolves to the same canonical provider.
func catalogProviderKeys(providerID string) []string {
	keys := make([]string, 0, 4)
	seen := make(map[string]bool, 4)
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		keys = append(keys, id)
	}
	id := strings.ToLower(providerID)
	add(id)
	canonical := ResolveAlias(id)
	add(canonical)
	if mapped, ok := ProviderAliases[id]; ok {
		add(mapped)
	}
	if mapped, ok := ProviderAliases[canonical]; ok {
		add(mapped)
	}
	for local, upstream := range ProviderAliases {
		if upstream == id || upstream == canonical {
			add(local)
		}
	}
	for alias, target := range ProviderAliasMap {
		if target == id || target == canonical {
			add(alias)
		}
	}
	return keys
}

// GetCatalogModalities looks up the synced input modalities for a
// provider/model pair. models.dev records modalities per gateway, and
// gateways disagree about the same weights (some do not proxy images at all),
// so the key is provider + model — matching the writer and upstream. A bare
// model key is still accepted so a catalog written by an older build keeps
// resolving.
func GetCatalogModalities(provider, model string) *SyncedModelModalities {
	if model == "" {
		return nil
	}
	base := catalogBaseID(model)

	catalogMu.RLock()
	defer catalogMu.RUnlock()
	if globalCatalog == nil || globalCatalog.Models == nil {
		return nil
	}
	keys := catalogProviderKeys(strings.ToLower(provider))
	for _, key := range keys {
		if m, ok := globalCatalog.Models[key+":"+base]; ok {
			return &m
		}
	}
	if m, ok := globalCatalog.Models[base]; ok {
		return &m
	}
	return nil
}

// GetCatalogLimits looks up the models.dev-synced token limits for a
// provider/model pair. Provider ids are mapped through ProviderAliases first
// (our `claude` is models.dev `anthropic`, and so on), and the bare model id is
// accepted as a fallback key. This is the same per-provider+model source
// upstream getCapabilitiesForModel consults, so token limits stay in sync with
// the catalog instead of relying on substring heuristics.
func GetCatalogLimits(provider, model string) (contextWindow, maxOutput int) {
	if model == "" {
		return 0, 0
	}
	// Normalize exactly like catalogBaseID (the writer): strip the vendor
	// namespace first, then the ":suffix". Doing ":" first turned
	// "hf:openai/gpt-oss-120b" into "hf" and missed the catalog key.
	base := catalogBaseID(model)
	// The writer keys entries by catalogBaseID (vendor namespace stripped),
	// but a catalog written by upstream's sync.js keeps slash-bearing ids
	// verbatim (`meta-llama/Llama-3.3-70B-Instruct-Turbo`). Try the bare id
	// first, then the lowercased full id with its ":suffix" removed, then the
	// id minus its first segment, so both writers' keys resolve.
	full := strings.ToLower(model)
	if idx := strings.Index(full, ":"); idx != -1 {
		full = full[:idx]
	}
	candidates := []string{base}
	if full != base {
		candidates = append(candidates, full)
	}
	if idx := strings.Index(full, "/"); idx != -1 && full[idx+1:] != base {
		candidates = append(candidates, full[idx+1:])
	}

	catalogMu.RLock()
	defer catalogMu.RUnlock()
	if globalCatalog == nil || globalCatalog.Providers == nil {
		return 0, 0
	}
	// MiniMax can advertise models before the registry lists them. Their
	// limits must come from MiniMax itself: another provider publishing the
	// same id must not lend its numbers (upstream modelCatalog/sync.js,
	// bf0ad380a). Registered ids keep the alias-expanded lookup below.
	if strings.EqualFold(provider, "minimax") && !minimaxRegistryHas(base) {
		byModel, ok := globalCatalog.Providers["minimax"]
		if !ok {
			return 0, 0
		}
		for _, candidate := range candidates {
			if limits, found := byModel[candidate]; found {
				return limits.ContextWindow, limits.MaxOutput
			}
		}
		return 0, 0
	}
	keys := catalogProviderKeys(provider)
	for _, key := range keys {
		byModel, ok := globalCatalog.Providers[key]
		if !ok {
			continue
		}
		for _, candidate := range candidates {
			if limits, found := byModel[candidate]; found {
				return limits.ContextWindow, limits.MaxOutput
			}
		}
	}
	return 0, 0
}

// minimaxRegistryHas reports whether the static minimax catalogue declares
// this (base-normalized) model id. Case-insensitive because the catalog keys
// are lowercased while the registry keeps upstream's casing.
func minimaxRegistryHas(base string) bool {
	for _, id := range GetProviderModels("minimax") {
		if strings.EqualFold(id, base) {
			return true
		}
	}
	return false
}

// LoadCatalogFromFile loads cached catalog from disk if it exists.
// GetCatalogPricing returns the models.dev-synced list price for a provider/model
// pair, mirroring upstream getCatalogPricing. It resolves provider aliases and
// candidate model spellings the same way GetCatalogLimits does. The boolean is
// false when no synced entry exists; an explicit zero price is still true.
func GetCatalogPricing(provider, model string) (pricing.ModelPricing, bool) {
	if model == "" {
		return pricing.ModelPricing{}, false
	}
	base := catalogBaseID(model)
	full := strings.ToLower(model)
	if idx := strings.Index(full, ":"); idx != -1 {
		full = full[:idx]
	}
	candidates := []string{base}
	if full != base {
		candidates = append(candidates, full)
	}
	if idx := strings.Index(full, "/"); idx != -1 && full[idx+1:] != base {
		candidates = append(candidates, full[idx+1:])
	}
	catalogMu.RLock()
	defer catalogMu.RUnlock()
	if globalCatalog == nil || globalCatalog.Prices == nil {
		return pricing.ModelPricing{}, false
	}
	keys := catalogProviderKeys(provider)
	for _, key := range keys {
		for _, candidate := range candidates {
			if sp, ok := globalCatalog.Prices[key+":"+candidate]; ok {
				return syncedPricingToModel(sp), true
			}
		}
	}
	// bare model key fallback
	for _, candidate := range candidates {
		if sp, ok := globalCatalog.Prices[candidate]; ok {
			return syncedPricingToModel(sp), true
		}
	}
	return pricing.ModelPricing{}, false
}

func syncedPricingToModel(sp SyncedModelPricing) pricing.ModelPricing {
	out := pricing.ModelPricing{}
	if sp.InputPer1M != nil {
		out.InputPer1M = *sp.InputPer1M
	}
	if sp.OutputPer1M != nil {
		out.OutputPer1M = *sp.OutputPer1M
	}
	if sp.CachedPer1M != nil {
		out.CachedPer1M = *sp.CachedPer1M
	}
	if sp.ReasoningPer1M != nil {
		out.ReasoningPer1M = *sp.ReasoningPer1M
	}
	if sp.CacheCreationPer1M != nil {
		out.CacheCreationPer1M = *sp.CacheCreationPer1M
	}
	// A partial tier (missing rates) still prices through the long-context
	// fallbacks in CalculateCost, so only its presence and input/output rates
	// gate publication; a zero threshold is not a tier.
	if sp.LongContext != nil && sp.LongContext.Threshold > 0 && sp.LongContext.InputPer1M != nil && sp.LongContext.OutputPer1M != nil {
		out.LongContext = &pricing.LongContextPricing{
			Threshold:          sp.LongContext.Threshold,
			InputPer1M:         *sp.LongContext.InputPer1M,
			OutputPer1M:        *sp.LongContext.OutputPer1M,
			CachedPer1M:        derefFloat64(sp.LongContext.CachedPer1M),
			ReasoningPer1M:     derefFloat64(sp.LongContext.ReasoningPer1M),
			CacheCreationPer1M: derefFloat64(sp.LongContext.CacheCreationPer1M),
		}
	}
	return out
}

// derefFloat64 returns the pointed-to value, or 0 when the rate is absent. A
// synced tier omits a rate it has no entry for, which is the same "not set"
// signal the base rates use.
func derefFloat64(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func LoadCatalogFromFile(filePath string) error {
	if filePath == "" {
		return nil
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	var cat SyncedCatalog
	if err := json.Unmarshal(data, &cat); err != nil {
		return err
	}

	catalogMu.Lock()
	globalCatalog = &cat
	catalogMu.Unlock()

	syncStateMu.Lock()
	syncState.LastSync = cat.SyncedAt
	syncState.ModelCount = len(cat.Models)
	syncStateMu.Unlock()

	return nil
}

// syncedTierRate is one entry of a model's cost.tiers array: a rate table plus
// the slice it applies to ({"type":"context","size":272000}).
type syncedTierRate struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	Reasoning  *float64 `json:"reasoning"`
	Tier       struct {
		Type string `json:"type"`
		Size int    `json:"size"`
	} `json:"tier"`
}

// syncedModelCostRaw is the cost object of a models.dev model. tiers is only
// present for models that ship a long-context rate; the raw shape is kept
// separate from SyncedModelPricing so the two never drift.
type syncedModelCostRaw struct {
	Input      *float64         `json:"input"`
	Output     *float64         `json:"output"`
	CacheRead  *float64         `json:"cache_read"`
	CacheWrite *float64         `json:"cache_write"`
	Reasoning  *float64         `json:"reasoning"`
	Tiers      []syncedTierRate `json:"tiers"`
}

// syncedLongContextPricing returns the first context-tier rate above its
// threshold from a model's cost.tiers, or nil when the model has none. A tier
// needs a positive size and both input and output rates, matching the rule that
// a cost without both rates cannot be priced.
func syncedLongContextPricing(cost *syncedModelCostRaw) *SyncedLongContextPricing {
	if cost == nil {
		return nil
	}
	for _, t := range cost.Tiers {
		if t.Tier.Type != "context" || t.Tier.Size <= 0 || t.Input == nil || t.Output == nil {
			continue
		}
		return &SyncedLongContextPricing{
			Threshold:          t.Tier.Size,
			InputPer1M:         t.Input,
			OutputPer1M:        t.Output,
			CachedPer1M:        t.CacheRead,
			ReasoningPer1M:     t.Reasoning,
			CacheCreationPer1M: t.CacheWrite,
		}
	}
	return nil
}

// SyncModelCatalog performs a download and parsing pass of models.dev API catalog.
func SyncModelCatalog(ctx context.Context, client *http.Client, filePath string) error {
	syncStateMu.Lock()
	if syncState.Running {
		syncStateMu.Unlock()
		return fmt.Errorf("sync already in progress")
	}
	syncState.Running = true
	syncStateMu.Unlock()

	defer func() {
		syncStateMu.Lock()
		syncState.Running = false
		syncStateMu.Unlock()
	}()

	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ModelsDevCatalogURL, nil)
	if err != nil {
		return fmt.Errorf("create catalog request: %w", err)
	}

	syncStateMu.Lock()
	etag := syncState.ETag
	syncStateMu.Unlock()
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := client.Do(req)
	if err != nil {
		syncStateMu.Lock()
		syncState.LastError = err.Error()
		syncStateMu.Unlock()
		return fmt.Errorf("catalog request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		log.Info("catalog_sync", "catalog not modified (304)")
		return nil
	}

	if resp.StatusCode != http.StatusOK {
		errText := fmt.Sprintf("catalog sync non-200 status: %d", resp.StatusCode)
		syncStateMu.Lock()
		syncState.LastError = errText
		syncStateMu.Unlock()
		return errors.New(errText)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20)) // 50MB limit
	if err != nil {
		return fmt.Errorf("read catalog body: %w", err)
	}

	// models.dev format: map of providerID -> providerData { models: map[modelID]modelData }.
	// Each model declares `modalities: { input: ["text","image",…], output: […] }`;
	// an earlier revision used a boolean `modality` map, which no longer exists,
	// so reading that key silently produced an all-false catalog.
	var rawData map[string]struct {
		Models map[string]struct {
			Modalities struct {
				Input []string `json:"input"`
			} `json:"modalities"`
			Limit *struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
			Cost *syncedModelCostRaw `json:"cost"`
		} `json:"models"`
	}

	if err := json.Unmarshal(body, &rawData); err != nil {
		syncStateMu.Lock()
		syncState.LastError = err.Error()
		syncStateMu.Unlock()
		return fmt.Errorf("decode catalog json: %w", err)
	}

	modelsMap := make(map[string]SyncedModelModalities)
	providersMap := make(map[string]map[string]SyncedModelLimits)
	pricesMap := make(map[string]SyncedModelPricing)

	for provID, provData := range rawData {
		// Several upstream ids normalize to the same base (claude-opus-4-thinking:1024,
		// :8192, :32768 …) and must not stack their modalities.
		seen := make(map[string]bool, len(provData.Models))
		for modelID, mData := range provData.Models {
			base := catalogBaseID(modelID)
			if seen[base] {
				continue
			}
			seen[base] = true

			// Modalities, keyed provider+model: gateways disagree about the same
			// weights, and a bare model key would let a short id collide across
			// vendors ("auto", "free", "efficient" are router modes in one catalog
			// and model names in another). Same rule as upstream sync.js.
			var declared SyncedModelModalities
			for _, input := range mData.Modalities.Input {
				switch input {
				case "image":
					declared.Vision = true
				case "pdf":
					declared.PDF = true
				case "audio":
					declared.AudioInput = true
				case "video":
					declared.VideoInput = true
				}
			}
			if declared != (SyncedModelModalities{}) {
				for _, key := range catalogProviderKeys(provID) {
					modelsMap[key+":"+base] = declared
				}
			}

			// Limits belong to the gateway — each truncates differently — so they
			// stay keyed by provider + model.
			if mData.Limit != nil && (mData.Limit.Context > 0 || mData.Limit.Output > 0) {
				if providersMap[provID] == nil {
					providersMap[provID] = make(map[string]SyncedModelLimits)
				}
				providersMap[provID][base] = SyncedModelLimits{
					ContextWindow: mData.Limit.Context,
					MaxOutput:     mData.Limit.Output,
				}
			}
			// Prices: only when both input and output are present (upstream
			// toPricing rejects otherwise). Absent rates stay nil so an
			// explicit zero is preserved rather than being dropped.
			if mData.Cost != nil && mData.Cost.Input != nil && mData.Cost.Output != nil {
				pricing := SyncedModelPricing{
					InputPer1M:         mData.Cost.Input,
					OutputPer1M:        mData.Cost.Output,
					CachedPer1M:        mData.Cost.CacheRead,
					ReasoningPer1M:     mData.Cost.Reasoning,
					CacheCreationPer1M: mData.Cost.CacheWrite,
					LongContext:        syncedLongContextPricing(mData.Cost),
				}
				locals := catalogProviderKeys(provID)
				for _, local := range locals {
					pricesMap[local+":"+base] = pricing
				}
				hasProv := false
				for _, l := range locals {
					if l == provID {
						hasProv = true
					}
				}
				if !hasProv {
					pricesMap[provID+":"+base] = pricing
				}
			}
		}
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	synced := &SyncedCatalog{
		SyncedAt:  nowStr,
		Models:    modelsMap,
		Providers: providersMap,
		Prices:    pricesMap,
	}

	catalogMu.Lock()
	globalCatalog = synced
	catalogMu.Unlock()
	InvalidateCapabilitiesCache()

	newEtag := resp.Header.Get("ETag")
	syncStateMu.Lock()
	syncState.LastSync = nowStr
	syncState.LastError = ""
	syncState.ETag = newEtag
	syncState.ModelCount = len(modelsMap)
	syncStateMu.Unlock()

	// Write to disk if filePath configured. The temp → sync → rename replace is
	// what keeps a sync interrupted halfway from leaving a truncated catalog
	// behind, which the next boot would fail to decode.
	if filePath != "" {
		if outBytes, err := json.Marshal(synced, jsontext.WithIndent("  ")); err == nil {
			if writeErr := atomicfile.WriteFile(filePath, outBytes, 0o644); writeErr != nil {
				// The in-memory catalog is already live; a disk failure must not
				// fail an otherwise successful sync.
				log.Warn("catalog_sync", "write catalog file failed", "path", filePath, "error", writeErr)
			}
		}
	}

	log.Info("catalog_sync", "catalog synchronized successfully", "models", len(modelsMap), "providers", len(providersMap))
	return nil
}

// StartBackgroundCatalogSync runs initial sync and 24h timer loop.
func StartBackgroundCatalogSync(ctx context.Context, client *http.Client, filePath string) {
	_ = LoadCatalogFromFile(filePath)

	go func() {
		// Wait 30s after boot for first sync
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}

		if err := SyncModelCatalog(ctx, client, filePath); err != nil {
			log.Warn("catalog_sync", "initial sync failed", "error", err)
		}

		ticker := time.NewTicker(CatalogSyncInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := SyncModelCatalog(ctx, client, filePath); err != nil {
					log.Warn("catalog_sync", "periodic sync failed", "error", err)
				}
			}
		}
	}()
}

func init() {
	pricing.CatalogPricingLookup = GetCatalogPricing
}
