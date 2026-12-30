package executor

import (
	"testing"

	"9router/proxy/internal/providers"
)

// museConfig must add x-api-version when the incoming header map lacks it:
// copyHeaders returns a non-nil map even for a nil input, so the old nil-check
// fallback never fired and Muse Code requests went out without the protocol
// version. An operator-set value still wins over the lane default.
func TestMuseConfig_AddsAPIVersionWhenAbsent(t *testing.T) {
	tests := []struct {
		name    string
		static  map[string]string
		wantAPI string
	}{
		{name: "nil static headers get the lane version", static: nil, wantAPI: "1.0.0"},
		{name: "empty static headers get the lane version", static: map[string]string{}, wantAPI: "1.0.0"},
		{name: "operator override survives", static: map[string]string{"x-api-version": "9.9.9"}, wantAPI: "9.9.9"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := museConfig(&Request{
				Config: &providers.ProviderConfig{BaseURL: "https://api.meta.ai/v1", StaticHeaders: tt.static},
			}, museChatPath)
			if got := cfg.StaticHeaders["x-api-version"]; got != tt.wantAPI {
				t.Fatalf("x-api-version = %q, want %q", got, tt.wantAPI)
			}
		})
	}
}

// The model id is read straight out of a client request body, so a body that
// spells the key with different casing used to work and must keep working:
// museModel returning "" fails ForwardMuse outright.
func TestMuseModel_LenientAboutClientBodies(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "canonical key", body: `{"model":"muse/muse-spark-1.3"}`, want: "muse-spark-1.3"},
		{name: "capitalized key", body: `{"Model":"muse/muse-spark-1.3"}`, want: "muse-spark-1.3"},
		{name: "upper-case key", body: `{"MODEL":"muse/muse-spark-1.3"}`, want: "muse-spark-1.3"},
		{name: "repeated member name", body: `{"model":"muse/a","model":"muse/muse-spark-1.3"}`, want: "muse-spark-1.3"},
		{name: "no model key", body: `{"stream":true}`, want: ""},
		{name: "not an object", body: `"muse/muse-spark-1.3"`, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := museModel([]byte(tt.body)); got != tt.want {
				t.Fatalf("museModel(%s) = %q, want %q", tt.body, got, tt.want)
			}
		})
	}
}
