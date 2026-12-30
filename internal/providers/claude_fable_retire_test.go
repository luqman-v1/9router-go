package providers

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestRetiredFable51LeavesTheCatalogs pins upstream decolua/9router@12e7930e:
// Claude Fable 5.1 is retired from the claude, GitHub Copilot and OpenCode Zen
// catalogs, so a fresh install no longer offers it there. The capability,
// pricing and translator rows stay by design (an existing config keeps
// billing $10/$50 instead of falling to the generic claude-* pattern), and the
// sumopod lane keeps serving it because that gateway's own live catalog still
// lists the model — none of those are advertisements, so this test only walks
// the advertisement surfaces.
func TestRetiredFable51LeavesTheCatalogs(t *testing.T) {
	for _, lane := range []string{"github", "gh", "ocz", "opencode-zen", "commandcode-goat"} {
		for _, model := range ProviderModels[lane] {
			if model == "claude-fable-5-1" || model == "claude-fable-5.1" {
				t.Errorf("%s catalog still publishes %s (upstream decolua/9router@12e7930e retired it)", lane, model)
			}
		}
	}
	sumopodKeeps := false
	for _, model := range ProviderModels["sumopod"] {
		if model == "claude-fable-5-1" {
			sumopodKeeps = true // sumopod's own live catalog carries it; keeping the row is correct
		}
	}
	if !sumopodKeeps {
		t.Error("sumopod dropped claude-fable-5-1 — its live /v1/models catalog still serves the model, keep the row")
	}

	// The dashboard catalog is the surface the issue names: the rows lived in
	// models.ts even though the Go catalogs were already clean.
	rawTS, err := os.ReadFile("../../web/src/lib/models.ts")
	if err != nil {
		t.Fatal(err)
	}
	src := string(rawTS)
	// "github" and "opencode-zen" are the upstream spellings; this repo's
	// dashboard keys the same lanes by their aliases, which is what the
	// blocks exist under (verified by the parity test's alias map).
	for _, block := range []string{"gh", "ocz", "commandcode-goat"} {
		listed := dashboardCatalogIDs(src, block)
		if len(listed) == 0 {
			t.Fatalf("no dashboard block %q: models.ts moved, so this test proved nothing", block)
		}
		for _, id := range []string{"claude-fable-5-1", "claude-fable-5.1"} {
			if listed[id] {
				t.Errorf("dashboard block %q still lists %s (upstream decolua/9router@12e7930e retired it)", block, id)
			}
		}
	}
	// sumopod's dashboard block is zero-indented in models.ts, which the
	// two-space parity helper does not slice, so check its rows directly.
	sumopodBlock := regexp.MustCompile(`(?m)^"sumopod": \[`).FindStringIndex(src)
	if sumopodBlock == nil {
		t.Fatal("no sumopod dashboard block: models.ts moved")
	}
	if !regexp.MustCompile(`"id":\s*"claude-fable-5-1"`).MatchString(src[sumopodBlock[0] : sumopodBlock[1]+4000]) {
		t.Error("sumopod's dashboard row for claude-fable-5-1 vanished — the gateway's live catalog still serves it")
	}

	// The thinking-levels fixture mirrors the same catalogs.
	raw, err := os.ReadFile("testdata/thinking_levels.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Models map[string]map[string][]string `json:"models"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, lane := range []string{"github", "gh", "opencode-zen", "ocz"} {
		for id := range fixture.Models[lane] {
			if strings.Contains(id, "fable-5.1") || strings.Contains(id, "fable-5-1") {
				t.Errorf("thinking-levels fixture still carries %s for lane %s", id, lane)
			}
		}
	}
}
