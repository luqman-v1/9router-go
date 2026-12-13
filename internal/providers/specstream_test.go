package providers

import "testing"

// TestSpecStreamIsDiscoverableAsAWebSearchProvider pins the registry half of the
// SpecStream issue: without a ProviderMeta and a KnownProviders entry the
// provider cannot be selected behind the gateway or in a webSearch combo at all,
// which is the whole ask.
func TestSpecStreamIsDiscoverableAsAWebSearchProvider(t *testing.T) {
	meta, ok := ProviderRegistry["specstream"]
	if !ok {
		t.Fatal("specstream is not in the provider registry")
	}
	if len(meta.ServiceKinds) != 1 || meta.ServiceKinds[0] != "webSearch" {
		t.Errorf("specstream service kinds = %v, want [webSearch]", meta.ServiceKinds)
	}
	cfg, ok := KnownProviders["specstream"]
	if !ok {
		t.Fatal("specstream has no KnownProviders entry")
	}
	if cfg.SearchURL != "https://api.specstream.ai/v1/web-search" {
		t.Errorf("SearchURL = %q", cfg.SearchURL)
	}
	if cfg.SearchMethod != "GET" {
		t.Errorf("SearchMethod = %q, want GET", cfg.SearchMethod)
	}
	if cfg.AuthScheme != "bearer" {
		t.Errorf("AuthScheme = %q, want bearer", cfg.AuthScheme)
	}
	if cfg.AuthHeader != "Authorization" {
		t.Errorf("AuthHeader = %q, want Authorization", cfg.AuthHeader)
	}
}
