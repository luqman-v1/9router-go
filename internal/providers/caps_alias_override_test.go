package providers

import (
	"slices"
	"testing"
)

// /v1/models publishes providers under their registry alias (minimax-code as
// "mmc"), and the models list feeds that published string straight into the
// capability lookups. The provider-override step used to index
// providerCapabilities raw, so alias keys missed their canonical table and
// fell to the wrong family pattern — GetCapabilitiesForModel("mmc",
// "MiniMax-M2.7") answered the *minimax* pattern (format "minimax", 204800)
// instead of minimax-code's own row (claude-adaptive, 200000). The init block
// papered over this for a handful of hand-registered aliases only.
func TestCapsProviderOverrideResolvesAliases(t *testing.T) {
	t.Run("mmc resolves the minimax-code table", func(t *testing.T) {
		InvalidateCapabilitiesCache()
		got := GetCapabilitiesForModel("mmc", "MiniMax-M2.7")
		want := GetCapabilitiesForModel("minimax-code", "MiniMax-M2.7")
		if got.ThinkingFormat != "claude-adaptive" || got.ContextWindow != 200000 {
			t.Fatalf("GetCapabilitiesForModel(mmc, MiniMax-M2.7) = format %q cw %d, want claude-adaptive/200000", got.ThinkingFormat, got.ContextWindow)
		}
		if got != want {
			t.Fatalf("mmc caps %+v != minimax-code caps %+v", got, want)
		}
	})

	t.Run("thinking levels resolve through the canonical pattern rows", func(t *testing.T) {
		for _, m := range []string{"MiniMax-M3", "MiniMax-M3.1-Flash-Preview"} {
			InvalidateCapabilitiesCache()
			alias := GetThinkingLevels("mmc", m)
			canonical := GetThinkingLevels("minimax-code", m)
			if !slices.Equal(alias, canonical) {
				t.Fatalf("GetThinkingLevels(mmc, %s) = %v, minimax-code = %v", m, alias, canonical)
			}
		}
	})

	t.Run("every hand-registered alias lane resolves its canonical table", func(t *testing.T) {
		for alias, canonical := range map[string]string{
			"cx": "codex", "oc": "opencode", "ocz": "opencode-zen",
			"dx": "daoxe", "hc": "hcnsec", "oad": "openadapter",
			"ark": "volcengine-ark", "bpm": "byteplus", "sp": "sumopod",
			"hyp": "hyperbolic", "bzl": "bazaarlink", "cu": "cursor",
			"pa": "perplexity-agent", "syn": "synthetic",
		} {
			for model := range providerCapabilities[canonical] {
				InvalidateCapabilitiesCache()
				aliasCaps := GetCapabilitiesForModel(alias, model)
				InvalidateCapabilitiesCache()
				canonCaps := GetCapabilitiesForModel(canonical, model)
				if aliasCaps != canonCaps {
					t.Errorf("%s/%s: alias caps %+v != canonical %+v", alias, model, aliasCaps, canonCaps)
				}
			}
		}
	})

	t.Run("explicit tool support resolves aliases", func(t *testing.T) {
		InvalidateCapabilitiesCache()
		if !ExplicitToolSupport("mmc", "MiniMax-M2.7") {
			t.Fatalf("ExplicitToolSupport(mmc, MiniMax-M2.7) = false, want true (declared in the minimax-code table)")
		}
	})
}
