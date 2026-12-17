package tokensaver

import (
	"fmt"
	"strings"
	"testing"
)

// A 3,000-line npm ls --all listing: ten depth-1 packages, each with three
// depth-2 deps, each carrying a 100-line healthy subtree; the problem markers
// and the ELSPROBLEMS tail ride at the end.
func npmLsFixture() string {
	var b strings.Builder
	b.WriteString("my-app@1.0.0 /repo\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "├─┬ pkg%d@1.0.%d\n", i, i)
		for j := 0; j < 3; j++ {
			fmt.Fprintf(&b, "│ ├── dep%d-%d@2.0.%d\n", i, j, j)
			for k := 0; k < 100; k++ {
				fmt.Fprintf(&b, "│ │ └── deep%d-%d-%d@3.0.%d\n", i, j, k, k)
			}
		}
	}
	b.WriteString("├── UNMET DEPENDENCY react@^18.0.0\n")
	b.WriteString("└─┬ webpack@5.90.0\n")
	b.WriteString("  └── deduped\n")
	b.WriteString("npm ERR! code ELSPROBLEMS\n")
	b.WriteString("npm ERR! missing: react@^18.0.0, required by my-app@1.0.0\n")
	return b.String()
}

func TestNpmLsCollapsesDeepHealthySubtrees(t *testing.T) {
	in := npmLsFixture()
	got, changed := collapseNpmLs(in)
	if !changed {
		t.Fatal("the deep subtrees were not elided")
	}
	for _, want := range []string{
		"my-app@1.0.0 /repo",
		"├─┬ pkg0@1.0.0",
		"│ ├── dep0-0@2.0.0",
		"├── UNMET DEPENDENCY react@^18.0.0",
		"└─┬ webpack@5.90.0",
		"  └── deduped",
		"npm ERR! code ELSPROBLEMS",
		"npm ERR! missing: react@^18.0.0, required by my-app@1.0.0",
		"... (100 deeper levels elided under dep0-0@2.0.0)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("a kept line was dropped: %q\n%s", want, truncateForMessage(got))
		}
	}
	if strings.Contains(got, "deep0-0-0@3.0.0") || strings.Contains(got, "deep9-2-99@3.0.99") {
		t.Fatal("deep healthy lines survived the elision")
	}
	if gotLines := rtkBodyLineCount(got); gotLines > 80 {
		t.Fatalf("the listing did not shrink enough: %d lines out", gotLines)
	}
}

// A problem marker at depth rides out the elision verbatim.
func TestNpmLsKeepsDeepProblemMarkers(t *testing.T) {
	var b strings.Builder
	b.WriteString("my-app@1.0.0 /repo\n")
	b.WriteString("├─┬ pkg@1.0.0\n")
	b.WriteString("│ ├── broken@1.0.0\n")
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "│ │ └── nested%d@1.0.%d\n", i, i)
	}
	b.WriteString("│ │ └── UNMET DEPENDENCY react@^18.0.0\n")
	in := b.String()
	got, changed := collapseNpmLs(in)
	if !changed {
		t.Fatal("the deep subtree was not elided")
	}
	if !strings.Contains(got, "UNMET DEPENDENCY react@^18.0.0") {
		t.Fatalf("the deep problem marker was dropped:\n%s", truncateForMessage(got))
	}
	if strings.Contains(got, "nested299@1.0.299") {
		t.Fatal("deep healthy lines survived")
	}
}

// Listings under 200 lines pass through untouched.
func TestNpmLsSmallListingUntouched(t *testing.T) {
	in := "my-app@1.0.0 /repo\n" + strings.Repeat("├── pkg@1.0.0\n", 49)
	got, changed := collapseNpmLs(in)
	if changed || got != in {
		t.Fatal("a 50-line listing was rewritten although the floor is 200")
	}
}

// The command-known lane, and the command scope of the filter.
func TestNpmLsCommandLane(t *testing.T) {
	cfg := DefaultRTKConfig()
	got := CompressTextWithCommand(npmLsFixture(), "npm ls --all", cfg)
	if !strings.Contains(got, "... (100 deeper levels elided under dep0-0@2.0.0)") {
		t.Fatalf("the elision marker is missing on the npm ls lane:\n%s", truncateForMessage(got))
	}
	if strings.Contains(got, "deep0-0-0@3.0.0") {
		t.Fatal("deep healthy lines survived the pipeline")
	}
	if !strings.Contains(got, "npm ERR! code ELSPROBLEMS") {
		t.Fatal("the ELSPROBLEMS exit was lost")
	}
	for _, command := range []string{"npm ls", "npm list --depth=0", "pnpm ls -r --depth 10", "yarn why react", "bun ls"} {
		if m := MatchFilter("my-app@1.0.0 /repo\n├── pkg@1.0.0\n", command, cfg); m == nil || m.ID != "npm-ls" {
			t.Fatalf("%q routed to %v, want npm-ls", command, m)
		}
	}
}

// The per-filter toggle routes the command away from the elision.
func TestNpmLsToggleOff(t *testing.T) {
	cfg := DefaultRTKConfig()
	cfg.Filters = map[string]bool{"npm-ls": false}
	if m := MatchFilter("my-app@1.0.0 /repo\n├── pkg@1.0.0\n", "npm ls", cfg); m != nil && m.ID == "npm-ls" {
		t.Fatal("rtkFilters[npm-ls]=false did not disable the filter")
	}
}
