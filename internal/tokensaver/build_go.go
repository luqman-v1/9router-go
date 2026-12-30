package tokensaver

import (
	"fmt"
	"regexp"
	"strings"
)

// reGoBuildLaneCommand is the #2666 command scope: the Go toolchain commands
// whose fresh-tree output is a wall of module progress lines.
var reGoBuildLaneCommand = regexp.MustCompile(`(?i)^go\s+(?:build|vet|install|generate|mod\s+(?:download|tidy|get|verify))\b`)

// reGoModuleProgress matches one module progress line (`go: downloading …`,
// `go: finding module …`). Anchored at line start: prose that merely mentions
// a `go:` prefix is a different command's output and is never touched.
var reGoModuleProgress = regexp.MustCompile(`^go: (?:downloading|finding module) `)

// goBuildMinRun is the run length a module-progress run must exceed before it
// collapses (issue #2666: "beyond 10 consecutive" — a run of 10 or fewer
// stays verbatim).
const goBuildMinRun = 10

// compressGoBuildOutput collapses runs of `go: downloading`/`go: finding
// module` lines longer than goBuildMinRun into one counter line that keeps the
// run's last line visible, so the stream's shape stays readable while every
// compiler diagnostic (`file.go:line:col: …`), `# package/path` header and
// build-fail summary is kept verbatim. ok is false when nothing collapsed or
// the rewrite would save less than buildLaneMinSavePct of the body — a filter
// that saves almost nothing must not rewrite the text.
func compressGoBuildOutput(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	changed := false
	for i := 0; i < len(lines); {
		if !reGoModuleProgress.MatchString(lines[i]) {
			out = append(out, lines[i])
			i++
			continue
		}
		start := i
		for i < len(lines) && reGoModuleProgress.MatchString(lines[i]) {
			i++
		}
		if run := i - start; run > goBuildMinRun {
			out = append(out, fmt.Sprintf("... (%d modules downloaded; last: %s)", run, lines[i-1]))
			changed = true
		} else {
			out = append(out, lines[start:i]...)
		}
	}
	if !changed {
		return s, false
	}
	collapsed := strings.Join(out, "\n")
	if (len(s)-len(collapsed))*100 < buildLaneMinSavePct*len(s) {
		return s, false
	}
	return collapsed, true
}
