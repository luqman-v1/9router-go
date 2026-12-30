package tokensaver

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// npmLsMinLines is the shortest listing the filter touches: package listings
// under this many lines pass through untouched.
const npmLsMinLines = 200

// npmLsKeptDepth is the deepest tree level kept verbatim: the root line plus
// this many levels stay, deeper healthy subtrees elide.
const npmLsKeptDepth = 2

// npmLsDepth reports the tree depth of a listing line (one per ├──/└──/│
// connector rune) and the text after the glyphs. A line with no glyphs is
// depth 0 — the root line, an npm ERR! line, or yarn-why prose.
func npmLsDepth(line string) (int, string) {
	depth := 0
	i := 0
	for i < len(line) {
		r, size := utf8.DecodeRuneInString(line[i:])
		switch r {
		case '│', '├', '└':
			depth++
		case '─', '┬', '┆', '┝', '━', ' ', '\t':
		default:
			return depth, strings.TrimSpace(line[i:])
		}
		i += size
	}
	return depth, ""
}

// reNpmLsProblem matches the problem markers a listing line can carry at any
// depth: npm's UNMET/invalid/extraneous/missing/deduped vocabulary.
var reNpmLsProblem = regexp.MustCompile(`(?i)unmet dependency|\binvalid\b|\bextraneous\b|\bmissing\b|\bdeduped\b`)

// isNpmLsProblemLine reports whether a listing line carries a problem marker
// the model needs verbatim, at any depth.
func isNpmLsProblemLine(name string) bool {
	if strings.Contains(name, "npm ERR!") || strings.Contains(name, "ERR_") || strings.HasPrefix(name, "error ") {
		return true
	}
	return reNpmLsProblem.MatchString(name)
}

// collapseNpmLs elides the deep healthy subtrees of an npm/pnpm/yarn/bun
// ls|list|why listing. The root line, the first two tree levels, and every
// problem-marker or error line pass through verbatim; the deeper lines under
// an already-listed subtree become one marker per elided subtree:
//
//	... (N deeper levels elided under <package>)
//
// A listing under npmLsMinLines, or one with nothing to elide, is returned
// byte-identical.
func collapseNpmLs(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	if len(lines) < npmLsMinLines {
		return s, false
	}
	out := make([]string, 0, len(lines))
	ancestor := ""
	pending := 0
	changed := false
	flush := func() {
		if pending > 0 {
			if ancestor == "" {
				ancestor = "the tree"
			}
			out = append(out, fmt.Sprintf("... (%d deeper levels elided under %s)", pending, ancestor))
			pending = 0
			changed = true
		}
	}
	for _, line := range lines {
		depth, name := npmLsDepth(line)
		switch {
		case depth <= npmLsKeptDepth:
			flush()
			out = append(out, line)
			if depth > 0 && name != "" {
				ancestor = name
			}
		case isNpmLsProblemLine(name):
			flush()
			out = append(out, line)
		default:
			pending++
		}
	}
	flush()
	if !changed {
		return s, false
	}
	joined := strings.Join(out, "\n")
	if len(joined) >= len(s) {
		return s, false
	}
	return joined, true
}
