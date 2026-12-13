package providers

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"9router/proxy/internal/pricing"
)

// MiniMax M4 on the direct API-key lane (upstream decolua/9router 7bf4dac6):
// the registry offers it, the capability table publishes its own limits, the
// thinking picker carries the five adaptive efforts, and the provider pricing
// table prices it — on both the global and the CN lane.
func TestMiniMaxM4DirectAPIKeyLane(t *testing.T) {
	for _, provider := range []string{"minimax", "minimax-cn"} {
		if !slices.Contains(GetProviderModels(provider), "MiniMax-M4") {
			t.Errorf("%s registry missing MiniMax-M4", provider)
		}
		caps := GetCapabilitiesForModel(provider, "MiniMax-M4")
		if caps.ContextWindow != 1000000 || caps.MaxOutput != 262144 {
			t.Errorf("%s/MiniMax-M4 limits = (%d, %d), want (1000000, 262144)", provider, caps.ContextWindow, caps.MaxOutput)
		}
		if !caps.Vision || !caps.Reasoning || !caps.Tools {
			t.Errorf("%s/MiniMax-M4 caps = %+v, want vision+reasoning+tools", provider, caps)
		}
		if caps.ThinkingFormat != "claude-adaptive" {
			t.Errorf("%s/MiniMax-M4 thinking format = %q, want claude-adaptive", provider, caps.ThinkingFormat)
		}
		if caps.CanDisableThinking() {
			t.Errorf("%s/MiniMax-M4 must not be switchable off", provider)
		}
		wantLevels := []string{"low", "medium", "high", "xhigh", "max"}
		if got := GetThinkingLevels(provider, "MiniMax-M4"); !slices.Equal(got, wantLevels) {
			t.Errorf("%s/MiniMax-M4 levels = %v, want %v", provider, got, wantLevels)
		}
		p, ok := pricing.GetPricingForModel(provider, "MiniMax-M4")
		if !ok || p.InputPer1M != 0.80 || p.OutputPer1M != 3.10 || p.CachedPer1M != 0.05 || p.ReasoningPer1M != 3.10 {
			t.Errorf("%s/MiniMax-M4 pricing = %+v ok=%v, want 0.80/3.10/0.05/3.10", provider, p, ok)
		}
	}
	// The registry entry carries passthroughModels (upstream bf0ad380a), so a
	// model MiniMax lists live is accepted even before the static table knows it.
	meta, ok := GetProviderMeta("minimax")
	if !ok || !meta.PassthroughModels {
		t.Errorf("minimax meta = %+v ok=%v, want PassthroughModels", meta, ok)
	}
}

// A MiniMax id the registry does not know must take its limits from MiniMax's
// own catalog entry only — never from another provider publishing the same id
// (upstream modelCatalog/sync.js guard, bf0ad380a).
func TestMiniMaxDynamicCatalogLimitsGuard(t *testing.T) {
	catalogMu.RLock()
	previous := globalCatalog
	catalogMu.RUnlock()
	t.Cleanup(func() {
		catalogMu.Lock()
		globalCatalog = previous
		catalogMu.Unlock()
		InvalidateCapabilitiesCache()
		providerTokenLimitsMu.Lock()
		delete(providerTokenLimits, "minimax")
		providerTokenLimitsMu.Unlock()
	})

	path := filepath.Join(t.TempDir(), "model-catalog.json")
	body := `{"providers":{
		"minimax":{"minimax-new":{"contextWindow":1000000,"maxOutput":524288},"minimax-m3":{"contextWindow":512000,"maxOutput":128000}},
		"other":{"minimax-new":{"contextWindow":200000,"maxOutput":32000}}
	}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write catalog fixture: %v", err)
	}
	if err := LoadCatalogFromFile(path); err != nil {
		t.Fatalf("load catalog fixture: %v", err)
	}

	cw, maxOut := GetCatalogLimits("minimax", "MiniMax-New")
	if cw != 1000000 || maxOut != 524288 {
		t.Errorf("GetCatalogLimits(minimax, MiniMax-New) = (%d, %d), want MiniMax's own (1000000, 524288)", cw, maxOut)
	}
	d := GetCapabilitiesDetailForModel("minimax", "MiniMax-New")
	if d.ContextWindow != 1000000 || d.MaxOutput != 524288 {
		t.Errorf("minimax/MiniMax-New detail = (%d, %d), want (1000000, 524288)", d.ContextWindow, d.MaxOutput)
	}
	// A registered id keeps the normal resolution chain.
	cw, maxOut = GetCatalogLimits("minimax", "MiniMax-M3")
	if cw != 512000 || maxOut != 128000 {
		t.Errorf("GetCatalogLimits(minimax, MiniMax-M3) = (%d, %d), want (512000, 128000)", cw, maxOut)
	}
}

// RegisterProviderTokenLimits publishes live-catalogue limits into the
// provider-qualified table ahead of the substring floor.
func TestRegisterProviderTokenLimitsMiniMax(t *testing.T) {
	t.Cleanup(func() {
		providerTokenLimitsMu.Lock()
		delete(providerTokenLimits, "minimax")
		providerTokenLimitsMu.Unlock()
		InvalidateCapabilitiesCache()
	})
	RegisterProviderTokenLimits("minimax", map[string][2]int{
		"MiniMax-LiveOnly": {1000000, 524288},
	})
	d := GetCapabilitiesDetailForModel("minimax", "MiniMax-LiveOnly")
	if d.ContextWindow != 1000000 || d.MaxOutput != 524288 {
		t.Errorf("minimax/MiniMax-LiveOnly detail = (%d, %d), want (1000000, 524288)", d.ContextWindow, d.MaxOutput)
	}
	cw, maxOut := lookupProviderTokenLimits("minimax", "MiniMax-LiveOnly")
	if cw != 1000000 || maxOut != 524288 {
		t.Errorf("lookupProviderTokenLimits = (%d, %d), want (1000000, 524288)", cw, maxOut)
	}
}
