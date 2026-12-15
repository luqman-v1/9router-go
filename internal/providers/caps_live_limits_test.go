package providers

import (
	"sync"
	"testing"
)

func TestRegisterLiveProviderTokenLimits(t *testing.T) {
	ClearLiveProviderTokenLimits()
	t.Cleanup(ClearLiveProviderTokenLimits)

	RegisterLiveProviderTokenLimits("nous", map[string][2]int{
		"qwen/qwen9-future": {1000000, 32768},
		"vendor/camel":      {262144, 32000},
	})

	// The provider's own spelling, and the bare id under it.
	if lim, ok := lookupLiveProviderTokenLimits("nous", "qwen/qwen9-future", "qwen9-future"); !ok || lim[0] != 1000000 || lim[1] != 32768 {
		t.Fatalf("live lookup = %v/%v, want 1000000/32768", lim[0], lim[1])
	}

	// Replacing is what makes the pin self-heal: a model the feed stops
	// listing loses its entry rather than pinning a stale window forever.
	RegisterLiveProviderTokenLimits("nous", map[string][2]int{"vendor/camel": {512000, 64000}})
	if _, ok := lookupLiveProviderTokenLimits("nous", "qwen/qwen9-future", "qwen9-future"); ok {
		t.Fatal("a model the feed no longer lists still answered from the live table")
	}
	if lim, ok := lookupLiveProviderTokenLimits("nous", "vendor/camel", "camel"); !ok || lim[0] != 512000 || lim[1] != 64000 {
		t.Fatalf("live lookup after replace = %v/%v, want 512000/64000", lim[0], lim[1])
	}

	// An empty feed clears the provider's live entry entirely.
	RegisterLiveProviderTokenLimits("nous", nil)
	if _, ok := lookupLiveProviderTokenLimits("nous", "vendor/camel", "camel"); ok {
		t.Fatal("an empty feed left a live entry behind")
	}

	// A provider with no live entry is absent, not an error.
	if _, ok := lookupLiveProviderTokenLimits("deepseek", "deepseek-chat", "deepseek-chat"); ok {
		t.Fatal("a provider that never published answered from the live table")
	}
}

// TestLiveProviderLimitsDoNotDestroyStaticDeclarations pins why the live table
// is separate from providerTokenLimits: that one carries this repo's own
// declarations, and a live feed for the same provider must not erase them.
func TestLiveProviderLimitsDoNotDestroyStaticDeclarations(t *testing.T) {
	ClearLiveProviderTokenLimits()
	t.Cleanup(ClearLiveProviderTokenLimits)

	if cw, mo := lookupProviderTokenLimits("codebuddy-intl", "deepseek-v4-pro"); cw != 1000000 || mo != 393216 {
		t.Fatalf("static declaration = %d/%d, want the shipped 1000000/393216", cw, mo)
	}

	RegisterLiveProviderTokenLimits("codebuddy-intl", map[string][2]int{"some-new-model": {700000, 32768}})

	if cw, mo := lookupProviderTokenLimits("codebuddy-intl", "deepseek-v4-pro"); cw != 1000000 || mo != 393216 {
		t.Fatalf("static declaration after a live publish = %d/%d, want the shipped 1000000/393216", cw, mo)
	}
	if cw, mo := lookupProviderTokenLimits("codebuddy-intl", "some-new-model"); cw != 700000 {
		t.Fatalf("live entry = %d/%d, want the published 700000", cw, mo)
	}
}

// TestLiveProviderLimitsLoseToTheOperatorsPin pins the precedence the OmniRoute
// reconciler guards: it "never touches manual overrides". A window the operator
// pinned by hand outranks the provider's own declaration.
func TestLiveProviderLimitsLoseToTheOperatorsPin(t *testing.T) {
	const provider = "nous"
	const model = "qwen/qwen9-future"

	ClearLiveProviderTokenLimits()
	t.Cleanup(ClearLiveProviderTokenLimits)
	RegisterLiveProviderTokenLimits(provider, map[string][2]int{model: {1000000, 32768}})

	modelCapsOverrideSnap.Store(nil)
	modelCapsOverrideMu.Lock()
	modelCapsOverrideLoad = nil
	modelCapsOverrideMu.Unlock()
	t.Cleanup(func() {
		modelCapsOverrideSnap.Store(nil)
		modelCapsOverrideMu.Lock()
		modelCapsOverrideLoad = nil
		modelCapsOverrideMu.Unlock()
		InvalidateCapabilitiesCache()
	})

	var mu sync.Mutex
	rows := map[string]string{provider + "|" + model: `{"contextWindow":200000}`}
	InstallModelCapsOverrideLoader(func() (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]string, len(rows))
		for k, v := range rows {
			out[k] = v
		}
		return out, nil
	})

	if cw, _ := lookupProviderTokenLimits(provider, model); cw != 1000000 {
		t.Fatalf("provider declaration = %d, want the live 1000000", cw)
	}
	if got := GetCapabilitiesDetailForModel(provider, model).ContextWindow; got != 200000 {
		t.Fatalf("resolved contextWindow = %d, want the operator's pinned 200000", got)
	}
}
