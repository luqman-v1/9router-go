package chat

import (
	"context"
	"slices"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// Capacity Adapter — global fallback pools of models per input-modality
// capability (vision / pdf / audioInput / videoInput).
//
// The pool models are prepended as extra candidates behind whatever models were
// already going to be tried (a combo's members, or a single target model).
// ReorderByCapabilities then floats a capable pool model to the front only when
// none of the original models can handle the request — so this never overrides
// a combo that already has a member covering the capability.
//
// Port of open-sse/services/capacityAdapter.js (upstream decolua/9router).

// adapterCapabilityKeys is the ordered capability set a pool can be declared for.
// The order is upstream's CAPABILITY_KEYS and is load-bearing: it is the
// priority order in which pool models are flattened.
var adapterCapabilityKeys = []string{"vision", "pdf", "audioInput", "videoInput"}

// defaultAdapterFallbackModel is the model an enabled-but-empty pool resolves to,
// so a toggle with no explicit models is never a no-op (upstream
// DEFAULT_FALLBACK_MODEL).
const defaultAdapterFallbackModel = "oc/mimo-v2.6-flash-free"

func upgradeLegacyAdapterModel(m string) string {
	if m == "oc/mimo-v2.5-free" {
		return defaultAdapterFallbackModel
	}
	return m
}

type adapterEntry struct {
	Enabled    bool
	RoundRobin bool
	Models     []string
}

func normalizeCapEntry(raw any) adapterEntry {
	switch v := raw.(type) {
	case []any:
		models := make([]string, 0, len(v))
		for _, e := range v {
			s := ""
			switch item := e.(type) {
			case string:
				s = item
			case map[string]any:
				s, _ = item["model"].(string)
			}
			if s = upgradeLegacyAdapterModel(s); s != "" {
				models = append(models, s)
			}
		}
		return adapterEntry{Enabled: true, RoundRobin: false, Models: models}
	case map[string]any:
		enabled := true
		if b, ok := v["enabled"].(bool); ok {
			enabled = b
		}
		rr := false
		if b, ok := v["roundRobin"].(bool); ok {
			rr = b
		}
		var models []string
		if list, ok := v["models"].([]any); ok {
			for _, m := range list {
				s, _ := m.(string)
				if s = upgradeLegacyAdapterModel(s); s != "" {
					models = append(models, s)
				}
			}
		}
		return adapterEntry{Enabled: enabled, RoundRobin: rr, Models: models}
	default:
		return adapterEntry{}
	}
}

func (h *ChatHandler) capacityAdapterPools(ctx context.Context) map[string]any {
	if h.Repo == nil {
		return nil
	}
	settings, err := h.Repo.SettingsRawForRequest(ctx)
	if err != nil || settings == nil {
		return nil
	}
	pools, _ := settings["capacityAdapter"].(map[string]any)
	return mergeAdapterDefaults(pools)
}

func mergeAdapterDefaults(pools map[string]any) map[string]any {
	if len(pools) != 0 {
		return pools
	}
	out := make(map[string]any, len(adapterCapabilityKeys))
	for _, cap := range adapterCapabilityKeys {
		entry := db.DefaultSettings().CapacityAdapter[cap]
		out[cap] = map[string]any{
			"enabled":    entry.Enabled,
			"roundRobin": entry.RoundRobin,
			"models":     entry.Models,
		}
	}
	return out
}

func (h *ChatHandler) adapterConfig(cap string, pools map[string]any) adapterEntry {
	entry := normalizeCapEntry(pools[cap])
	if entry.Enabled && len(entry.Models) == 0 {
		entry.Models = []string{defaultAdapterFallbackModel}
	}
	return entry
}

func (h *ChatHandler) adapterModels(pools map[string]any) []string {
	var models []string
	for _, cap := range adapterCapabilityKeys {
		entry := h.adapterConfig(cap, pools)
		if !entry.Enabled {
			continue
		}
		for _, m := range entry.Models {
			if !slices.Contains(models, m) {
				models = append(models, m)
			}
		}
	}
	return models
}

func adapterStrategyFor(entry adapterEntry) string {
	if entry.Enabled && entry.RoundRobin {
		return "round-robin"
	}
	return "fallback"
}

func (h *ChatHandler) activeAdapterStrategy(required map[string]bool, pools map[string]any) string {
	for _, cap := range adapterCapabilityKeys {
		if !required[cap] {
			continue
		}
		entry := h.adapterConfig(cap, pools)
		if !entry.Enabled || len(entry.Models) == 0 {
			continue
		}
		return adapterStrategyFor(entry)
	}
	return "fallback"
}

func modelSatisfiesHard(modelEntry string, hardRequired []string) bool {
	return modelSatisfiesHardMapped(modelEntry, hardRequired, nil)
}

func modelSatisfiesHardMapped(modelEntry string, hardRequired []string, prefixToNode map[string]string) bool {
	if !strings.Contains(modelEntry, "/") {
		// A combo name carries no capability of its own. Upstream's
		// modelSatisfies splits on "/" the same way, so a combo entry never
		// satisfies a hard cap and the pool is consulted instead.
		return false
	}
	// Members are stored with operator-facing spellings (kr/… for kiro, a
	// custom node's display prefix), but the capability tables and the
	// per-node declarations are keyed by provider id. Resolve first or the
	// entry only matches by luck of the generic pattern table — and a
	// custom seat an operator declared vision-capable reads incapable.
	caps := modelEntryCapsMapped(modelEntry, prefixToNode)
	for _, c := range hardRequired {
		if !capabilityFlag(caps, c) {
			return false
		}
	}
	return true
}

func capabilityFlag(caps providers.Capabilities, cap string) bool {
	switch cap {
	case "vision":
		return caps.Vision
	case "pdf":
		return caps.PDF
	case "audioInput":
		return caps.AudioInput
	case "videoInput":
		return caps.VideoInput
	case "imageOutput":
		return caps.ImageOutput
	case "audioOutput":
		return caps.AudioOutput
	case "search":
		return caps.Search
	case "tools":
		return caps.Tools
	case "reasoning":
		return caps.Reasoning
	default:
		return false
	}
}

func (h *ChatHandler) AugmentModelsWithCapacityAdapter(ctx context.Context, models []string, required map[string]bool, keyID string) ([]string, string) {
	return h.augmentModelsWithCapacityAdapter(ctx, models, required, keyID)
}

func (h *ChatHandler) augmentModelsWithCapacityAdapter(ctx context.Context, models []string, required map[string]bool, keyID string) ([]string, string) {
	hard := requiredHardCaps(required)
	if len(hard) == 0 || len(models) == 0 {
		return models, "fallback"
	}

	// Resolve custom-node seats to their node ids once: a seat the operator
	// declared capable (caps override / custom-model caps under the node id)
	// must satisfy the hard caps here, or the pool is injected in front of a
	// combo that already covers the request. A failed prefix read degrades
	// to alias-only resolution, never to a failed request.
	prefixToNode, perr := h.nodePrefixToIDMap()
	if perr != nil {
		log.Warn("chat", "provider node prefixes unavailable for capacity adapter", "error", perr)
		prefixToNode = nil
	}

	for _, m := range models {
		if modelSatisfiesHardMapped(m, hard, prefixToNode) {
			return models, "fallback"
		}
	}

	pools := h.capacityAdapterPools(ctx)
	pool := h.adapterModels(pools)
	patterns := h.allowedModelPatterns(keyID)
	injected := make([]string, 0, len(pool))
	for _, m := range pool {
		if slices.Contains(models, m) || !modelSatisfiesHardMapped(m, hard, prefixToNode) {
			continue
		}
		if !modelAllowed(patterns, h.accessCandidates(m)...) {
			log.Info("chat", "capacity adapter skipped, model not permitted for this api key", "model", m)
			continue
		}
		injected = append(injected, m)
	}
	if len(injected) == 0 {
		return models, "fallback"
	}

	log.Info("chat", "capacity adapter augmented", "caps", keysString(required), "pool", strings.Join(injected, ","))
	return append(injected, models...), h.activeAdapterStrategy(required, pools)
}

func requiredHardCaps(required map[string]bool) []string {
	var hard []string
	for _, cap := range adapterCapabilityKeys {
		if required[cap] {
			hard = append(hard, cap)
		}
	}
	return hard
}
