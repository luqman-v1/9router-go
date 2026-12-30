package pricing

import "testing"

// The operator price layer wins over the synced catalog and the built-in
// tables (OmniRoute catalogUserPricing.ts, source `user`): the same price
// must reach cost accounting and GET /v1/models, because both resolve through
// GetPricingForModel.
func TestUserPricingOverlayBeatsCatalog(t *testing.T) {
	t.Cleanup(func() { SetUserPricingOverrides(nil) })

	// The built-in table prices gpt-4o at 2.5/10 per 1M.
	base, ok := GetPricingForModel("openai", "gpt-4o")
	if !ok {
		t.Fatal("baseline: gpt-4o unpriced")
	}
	if base.InputPer1M != 2.5 || base.OutputPer1M != 10 {
		t.Fatalf("baseline: got %v, want 2.5/10", base)
	}

	SetUserPricingOverrides(UserPricingOverrides{
		"openai": {"gpt-4o": {InputPer1M: 9.99, OutputPer1M: 0.01, CachedPer1M: 1.5, CacheCreationPer1M: 2}},
	})
	p, ok := GetPricingForModel("openai", "gpt-4o")
	if !ok {
		t.Fatal("overlay: gpt-4o unpriced")
	}
	if p.InputPer1M != 9.99 || p.OutputPer1M != 0.01 || p.CachedPer1M != 1.5 || p.CacheCreationPer1M != 2 {
		t.Fatalf("overlay: got %v, want the operator rates", p)
	}

	// An unlisted model keeps its catalog price: the overlay is per row.
	other, ok := GetPricingForModel("openai", "gpt-4o-mini")
	if !ok || other.InputPer1M != 0.15 {
		t.Fatalf("unlisted model: got %v ok=%v, want the catalog 0.15", other, ok)
	}
}

// The lookup fallbacks mirror the spec: the "-cn" provider spelling, the
// dots-to-hyphens model spelling and the path tail, all case-insensitive.
func TestLookupUserPricingFallbacks(t *testing.T) {
	t.Cleanup(func() { SetUserPricingOverrides(nil) })
	SetUserPricingOverrides(UserPricingOverrides{
		"glm-cn": {"GLM-4.6": {InputPer1M: 0.5}},
		"mixed":  {"model-x": {InputPer1M: 3}},
	})

	cases := []struct {
		provider, model string
		want            float64
		wantOK          bool
	}{
		{"glm-cn", "glm-4.6", 0.5, true},
		{"glm-cn", "GLM-4.6", 0.5, true},
		{"glm-cn", "glm-46", 0, false},
		// The request names the vendored path; the operator stored the tail.
		{"mixed", "vendor/model-x", 3, true},
		{"mixed", "Vendor/Model-X", 3, true},
		{"mixed", "model-x", 3, true},
		{"mixed", "other", 0, false},
		{"absent", "glm-4.6", 0, false},
	}
	for _, c := range cases {
		p, ok := LookupUserPricing(c.provider, c.model)
		if ok != c.wantOK || (ok && p.InputPer1M != c.want) {
			t.Errorf("LookupUserPricing(%q, %q) = %v, %v; want %v, %v", c.provider, c.model, p.InputPer1M, ok, c.want, c.wantOK)
		}
	}
}

// An all-zero row is not a price: it must not shadow the catalog rate with a
// free model.
func TestSetUserPricingOverridesDropsZeroRows(t *testing.T) {
	t.Cleanup(func() { SetUserPricingOverrides(nil) })
	SetUserPricingOverrides(UserPricingOverrides{
		"openai": {"gpt-4o": {}, "gpt-4o-mini": {InputPer1M: 1}},
	})
	if _, ok := LookupUserPricing("openai", "gpt-4o"); ok {
		t.Error("zero row resolved as an override")
	}
	if _, ok := LookupUserPricing("openai", "gpt-4o-mini"); !ok {
		t.Error("priced row dropped")
	}
}
