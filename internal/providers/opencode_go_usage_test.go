package providers

import "testing"

func TestOpenCodeGoQuotaEndpointIsRegistered(t *testing.T) {
	const wantURL = "https://opencode.ai/inference/go/v1/usage"
	config, ok := KnownProviders["opencode-go"]
	if !ok {
		t.Fatal("opencode-go is missing from KnownProviders")
	}
	if config.UsageURL != wantURL {
		t.Errorf("opencode-go UsageURL = %q, want %q", config.UsageURL, wantURL)
	}
	meta, ok := ProviderRegistry["opencode-go"]
	if !ok {
		t.Fatal("opencode-go is missing from ProviderRegistry")
	}
	if !meta.Usage {
		t.Error("opencode-go registry metadata does not advertise usage support")
	}
}
