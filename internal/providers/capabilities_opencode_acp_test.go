package providers

import "testing"

// The opencode-acp lane serves the OpenCode CLI's free roster over ACP. The
// windows come from models.dev's per-gateway `opencode` entry and the zen
// feed's limit.context/limit.output (both probed live 2026-12-10, and they
// agree). Several of them are smaller than the family pattern table's guess —
// big-pickle is 200k, not the 1M a `*pickle*`-style pattern would answer — so
// the exact figures are pinned here.
//
// The assertion is on the RESOLVED value, not on the table row: an earlier
// window-less entry would otherwise win and publish a number the endpoint
// never accepts (AGENTS.md §3.E).
func TestOpenCodeACPCapabilitiesResolveToPublishedWindows(t *testing.T) {
	cases := []struct {
		model   string
		context int
		output  int
	}{
		{"big-pickle", 200000, 32000},
		{"deepseek-v4.1-flash-free", 200000, 32000},
		{"flint-v1.1-free", 262144, 262144},
		{"hy4-flash-free", 1048576, 65536},
		{"iceman-free", 262144, 131072},
		{"mimo-v2.6-flash-free", 200000, 32000},
		{"muse-ember-1.1-free", 1048576, 270000},
		{"nemotron-3.5-lightning-free", 262144, 262144},
		{"nemotron-3.5-super-vl-free", 1048576, 131072},
		{"seaglass-alpha-free", 1048576, 131072},
		{"subq-savant-1.4-free", 4194304, 4194304},
		{"tidepool-alpha-free", 1048576, 131072},
		{"tinsel-alpha-free", 1048576, 524288},
	}
	for _, tc := range cases {
		d := GetCapabilitiesDetailForModel("opencode-acp", tc.model)
		if d.ContextWindow != tc.context {
			t.Errorf("%s context window = %d, want %d", tc.model, d.ContextWindow, tc.context)
		}
		if d.MaxOutput != tc.output {
			t.Errorf("%s max output = %d, want %d", tc.model, d.MaxOutput, tc.output)
		}
	}
}

// Every model the ACP lane publishes must resolve to a real window: a model
// that falls to the 128k floor is a silent regression (AGENTS.md §3.E).
func TestOpenCodeACPCatalogHasNoFloorWindows(t *testing.T) {
	for _, model := range GetProviderModels("opencode-acp") {
		d := GetCapabilitiesDetailForModel("opencode-acp", model)
		if d.ContextWindow <= 128000 {
			t.Errorf("%s fell to the %d context floor", model, d.ContextWindow)
		}
	}
}
