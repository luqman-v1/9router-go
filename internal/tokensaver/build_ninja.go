package tokensaver

import (
	"fmt"
	"regexp"
	"strings"
)

// reNinjaLaneCommand is the #2668 command scope: ninja and cmake's build
// driver.
var reNinjaLaneCommand = regexp.MustCompile(`(?i)^(?:ninja|cmake\s+--build)\b`)

// reNinjaProgress matches one `[N/M] <verb> <target>` progress line.
var reNinjaProgress = regexp.MustCompile(`^\[\d+/\d+\]\s+\S`)

// reNinjaProgressNums extracts the step numbers from a progress line.
var reNinjaProgressNums = regexp.MustCompile(`^\[(\d+)/(\d+)\]`)

// ninjaMinRun is the run length a progress run must exceed before it collapses
// (issue #2668: runs of 20 lines or fewer pass through untouched).
const ninjaMinRun = 20

// compressNinjaOutput collapses runs of ninja/cmake progress lines longer than
// ninjaMinRun into their first line, one counter line, and their last line;
// every `FAILED:` block, `error:`/`warning:` line and the `ninja: build
// stopped` summary are ordinary non-progress lines and stay verbatim in
// position. ok is false when no run exceeded the threshold, so a body with
// only short progress runs comes back byte-identical.
func compressNinjaOutput(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	changed := false
	for i := 0; i < len(lines); {
		if !reNinjaProgress.MatchString(lines[i]) {
			out = append(out, lines[i])
			i++
			continue
		}
		start := i
		for i < len(lines) && reNinjaProgress.MatchString(lines[i]) {
			i++
		}
		if run := i - start; run > ninjaMinRun {
			first, last := lines[start], lines[i-1]
			out = append(out, first)
			if f := reNinjaProgressNums.FindStringSubmatch(first); f != nil {
				if l := reNinjaProgressNums.FindStringSubmatch(last); l != nil {
					out = append(out, fmt.Sprintf("... (progress: %s → %s of %s steps)", f[1], l[1], l[2]))
				}
			}
			out = append(out, last)
			changed = true
		} else {
			out = append(out, lines[start:i]...)
		}
	}
	if !changed {
		return s, false
	}
	return strings.Join(out, "\n"), true
}
