package tokensaver

import (
	"fmt"
	"regexp"
	"strings"
)

// reGoCppLaneCommand is the #2667 command scope: the C/C++ compiler drivers.
var reGoCppLaneCommand = regexp.MustCompile(`(?i)^(?:gcc|g\+\+|cc|c(?:89|99|11|17)|clang(?:\+\+)?)\b`)

// reCppWarningLine matches one compiler warning diagnostic and captures its
// signature (the message with the `file:line:col:` prefix stripped — the
// `[-W…]` tag is part of the message). The `\d+:\d+:` anchor finds the real
// location even when the path itself carries colons.
var reCppWarningLine = regexp.MustCompile(`^(.+?):\d+:\d+:\s+warning:\s+(.+)$`)

// cppMinWarningLines is the warning-line count a body must reach before
// signature dedupe applies (issue #2667: "≥20 warning lines").
const cppMinWarningLines = 20

// compressGoCppOutput folds repeated gcc/clang warning signatures: the first
// occurrence of each signature stays in place verbatim (its location is what
// the model reads), later occurrences fold into one trailing counter line per
// signature. Every `error:` diagnostic, linker error and the compiler's final
// summary are not warning lines and are kept verbatim. ok is false when the
// body has fewer than cppMinWarningLines warning lines, nothing folded, or
// the rewrite would save less than buildLaneMinSavePct of the body.
func compressGoCppOutput(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	warnings := 0
	for _, l := range lines {
		if reCppWarningLine.MatchString(l) {
			warnings++
		}
	}
	if warnings < cppMinWarningLines {
		return s, false
	}
	out := make([]string, 0, len(lines))
	folded := make(map[string]int)
	var order []string
	changed := false
	for _, l := range lines {
		m := reCppWarningLine.FindStringSubmatch(l)
		if m == nil {
			out = append(out, l)
			continue
		}
		sig := m[2]
		if _, seen := folded[sig]; seen {
			folded[sig]++
			changed = true
			continue
		}
		folded[sig] = 0
		order = append(order, sig)
		out = append(out, l)
	}
	if !changed {
		return s, false
	}
	for _, sig := range order {
		if n := folded[sig]; n > 0 {
			out = append(out, fmt.Sprintf("... (warning ×%d: %s)", n, sig))
		}
	}
	collapsed := strings.Join(out, "\n")
	if (len(s)-len(collapsed))*100 < buildLaneMinSavePct*len(s) {
		return s, false
	}
	return collapsed, true
}
