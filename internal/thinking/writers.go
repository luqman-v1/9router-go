package thinking

import (
	"9router/proxy/internal/providers"
	"strings"
)

func applyFormat(fmt string, body map[string]any, cfg *Intent, caps providers.Capabilities, supported []string, display string, provider, model string) {
	none := cfg.Mode == ModeNone
	cd := caps.CanDisableThinking()
	eff := cfg
	if none && !cd {
		eff = &Intent{Mode: ModeLevel, Level: "minimal"}
	}
	writer, ok := formatWriters[fmt]
	if !ok {
		return
	}
	writer(&writerCtx{
		body:       body,
		eff:        eff,
		none:       none,
		canDisable: cd,
		supported:  supported,
		display:    display,
		caps:       caps,
		provider:   provider,
		model:      model,
	})
}

func knownLevel(level string) string {
	if KnownEffort(level) {
		return strings.ToLower(strings.TrimSpace(level))
	}
	return "medium"
}

func levelFor(level string, supported []string) string {
	if level == "max" || level == "ultra" {
		return NormalizeOpenAILevel(level, supported)
	}
	if level == "auto" {
		// Preserved verbatim: the step writer must ship "auto" unchanged.
		return "auto"
	}
	if !KnownEffort(level) {
		level = "medium"
	}
	if len(supported) == 0 || containsLevel(supported, level) {
		return level
	}
	if level == "minimal" && containsLevel(supported, "low") {
		return "low"
	}
	want := effortRank(level)
	best, bestRank, lowest, lowestRank := "", -1, "", 1<<30
	for _, s := range supported {
		if s == "none" {
			continue
		}
		r := effortRank(s)
		if r < 0 {
			continue
		}
		if r <= want && r > bestRank {
			best, bestRank = s, r
		}
		if r < lowestRank {
			lowest, lowestRank = s, r
		}
	}
	if best != "" {
		return best
	}
	if lowest != "" {
		return lowest
	}
	return level
}

func withDisplay(thinking map[string]any, display string) map[string]any {
	if display != "" {
		thinking["display"] = normalizeDisplay(display)
	}
	return thinking
}

func normalizeDisplay(display string) string {
	norm := strings.ToLower(strings.TrimSpace(display))
	switch norm {
	case "summarized", "omitted":
		return norm
	case "none", "off", "hidden", "false":
		return "omitted"
	default:
		return "summarized"
	}
}

func containsLevel(levels []string, want string) bool {
	for _, l := range levels {
		if l == want {
			return true
		}
	}
	return false
}

func openAILevelFor(level string, supported []string) string {
	if level == "auto" {
		return "high"
	}
	return levelFor(level, supported)
}
