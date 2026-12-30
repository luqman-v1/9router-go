package pricing

import "testing"

func TestGetPricingForModel_SyncedBeatsStatic(t *testing.T) {
	CatalogPricingLookup = func(provider, model string) (ModelPricing, bool) {
		if provider == "p" && model == "m" {
			return ModelPricing{InputPer1M: 9, OutputPer1M: 9}, true
		}
		return ModelPricing{}, false
	}
	defer func() { CatalogPricingLookup = nil }()
	p, ok := GetPricingForModel("p", "m")
	if !ok || p.InputPer1M != 9 {
		t.Fatalf("synced not used: %+v %v", p, ok)
	}
}

func TestGetPricingForModel_ProviderOverrideBeatsSynced(t *testing.T) {
	// gh has providerPricing entry gpt-5.3-codex
	CatalogPricingLookup = func(provider, model string) (ModelPricing, bool) {
		return ModelPricing{InputPer1M: 1, OutputPer1M: 1}, true
	}
	defer func() { CatalogPricingLookup = nil }()
	p, ok := GetPricingForModel("gh", "gpt-5.3-codex")
	if !ok || p.InputPer1M != 1.75 {
		t.Fatalf("provider override not used: %+v %v", p, ok)
	}
}

func TestGetPricingForModel_SyncedExplicitZero(t *testing.T) {
	CatalogPricingLookup = func(provider, model string) (ModelPricing, bool) {
		return ModelPricing{}, true // explicit zero
	}
	defer func() { CatalogPricingLookup = nil }()
	p, ok := GetPricingForModel("p", "freemodel")
	if !ok || p != zeroPricing {
		t.Fatalf("explicit zero not preserved: %+v %v", p, ok)
	}
}

func TestGetPricingForModel_SyncedMissingFallsBackStatic(t *testing.T) {
	CatalogPricingLookup = func(provider, model string) (ModelPricing, bool) {
		return ModelPricing{}, false
	}
	defer func() { CatalogPricingLookup = nil }()
	p, ok := GetPricingForModel("openai", "gpt-4o")
	if !ok || p.InputPer1M != 2.5 {
		t.Fatalf("static fallback failed: %+v %v", p, ok)
	}
}
