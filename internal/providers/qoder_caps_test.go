package providers

import "testing"

func TestQoderCapabilitiesPinQwen4MaxAndStep5Windows(t *testing.T) {
	for _, provider := range []string{"qoder", "qoder-cn", "qoder-team"} {
		if got := GetCapabilitiesForModel(provider, "qmodel_latest"); got.ContextWindow != 1000000 {
			t.Fatalf("%s qmodel_latest context window = %d, want 1000000", provider, got.ContextWindow)
		}
		if got := GetCapabilitiesForModel(provider, "jmodel"); got.ContextWindow != 1000000 {
			t.Fatalf("%s jmodel context window = %d, want 1000000", provider, got.ContextWindow)
		}
	}
}

func TestQoderProviderModelsIncludeJModel(t *testing.T) {
	for _, provider := range []string{"qoder", "qoder-cn", "qoder-team", "qd", "qdcn", "qdteam"} {
		found := false
		for _, id := range ProviderModels[provider] {
			if id == "jmodel" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s catalog missing jmodel", provider)
		}
	}
}
