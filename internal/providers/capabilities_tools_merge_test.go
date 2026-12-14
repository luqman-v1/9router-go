package providers

import "testing"

// A model table row that names modality/thinking flags but omits `Tools` says
// nothing about tool support: the merge has to keep `DefaultCapabilities.Tools`
// true. Writing `Tools: overlay.Tools` instead collapsed every omitted flag to
// false, so the published capability and the require_parameters seat filter both
// dropped tool support for ordinary chat models.
func TestCapabilityOverlayOmittedToolsKeepsDefault(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		model    string
	}{
		{name: "global exact row omits tools", provider: "", model: "big-pickle"},
		{name: "global free row omits tools", provider: "", model: "space-bunny-free"},
		{name: "global vision row omits tools", provider: "", model: "sensenova-6.8-flash"},
		{name: "provider-scoped model falls back to the global row", provider: "groq", model: "big-pickle"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := GetCapabilitiesForModel(tc.provider, tc.model).Tools; !got {
				t.Errorf("GetCapabilitiesForModel(%q, %q).Tools = false, want true", tc.provider, tc.model)
			}
		})
	}
}

// A row that declares "no tools" must publish that verdict. Upstream marks
// image-only models tools:false; a plain-bool merge OR-ed the default in and
// reported them tool-capable, so capability consumers could send function
// declarations to an image endpoint. The sibling image model that does
// declare tool support must keep it.
func TestCapabilityOverlayExplicitToolsVerdict(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		model    string
		want     bool
	}{
		{name: "image-only row declares no tools (canonical table)", provider: "", model: "gpt-image-1", want: false},
		{name: "openai falls back to canonical image-only row", provider: "openai", model: "gpt-image-1", want: false},
		{name: "sibling image row declares tools (codex table)", provider: "codex", model: "gpt-image-1.5", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := GetCapabilitiesForModel(tc.provider, tc.model).Tools; got != tc.want {
				t.Errorf("GetCapabilitiesForModel(%q, %q).Tools = %v, want %v", tc.provider, tc.model, got, tc.want)
			}
			if got := GetCapabilitiesDetailForModel(tc.provider, tc.model).Tools; got != tc.want {
				t.Errorf("GetCapabilitiesDetailForModel(%q, %q).Tools = %v, want %v", tc.provider, tc.model, got, tc.want)
			}
		})
	}
}
