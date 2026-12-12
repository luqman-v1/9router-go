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
