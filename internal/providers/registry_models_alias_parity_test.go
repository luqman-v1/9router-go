package providers

import (
	"slices"
	"testing"
)

// TestProviderModelsAliasKeysMirrorCanonical asserts the contract stated in the
// ProviderModels header: both the alias key and the canonical id key carry the
// same array. The wildcard and inventory paths read
// GetProviderModels(GetProviderAlias(providerID)) — the published alias key,
// which ProviderModels[aliasOrID] hits directly before any ProviderAliasMap
// resolution — so a drifted alias line publishes a stale catalog and wildcard
// routing refuses models the canonical catalog serves (#2949: vx missing
// gemini-4-hydrogen, cu missing the grok family).
func TestProviderModelsAliasKeysMirrorCanonical(t *testing.T) {
	for alias, canonical := range ProviderAliasMap {
		aliasModels, aliasOK := ProviderModels[alias]
		canonModels, canonOK := ProviderModels[canonical]
		if !aliasOK || !canonOK {
			continue
		}
		a := slices.Clone(aliasModels)
		c := slices.Clone(canonModels)
		slices.Sort(a)
		slices.Sort(c)
		if slices.Equal(a, c) {
			continue
		}
		var missing, extra []string
		for _, m := range canonModels {
			if !slices.Contains(aliasModels, m) {
				missing = append(missing, m)
			}
		}
		for _, m := range aliasModels {
			if !slices.Contains(canonModels, m) {
				extra = append(extra, m)
			}
		}
		t.Errorf("ProviderModels[%q] drifted from canonical %q: missing %v, extra %v",
			alias, canonical, missing, extra)
	}
	if !slices.Contains(GetProviderModels("vx"), "gemini-4-hydrogen") {
		t.Errorf(`GetProviderModels("vx") does not contain "gemini-4-hydrogen"`)
	}
	if !slices.Contains(GetProviderModels("cu"), "grok-4.7") {
		t.Errorf(`GetProviderModels("cu") does not contain "grok-4.7"`)
	}
}
