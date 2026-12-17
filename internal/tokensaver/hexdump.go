package tokensaver

import (
	"fmt"
	"regexp"
	"strings"
)

// hexdumpMinRun is the min-save heuristic: only a run of at least this many
// consecutive rows with identical payload columns collapses; a dump without
// one passes through byte-identical (issue #2671).
const hexdumpMinRun = 10

// hexdumpEdgeLines are the first and last lines of a dump that never join a
// run, so the head of the dump and where it ends stay verbatim.
const hexdumpEdgeLines = 4

// reHexdumpRow matches one dump row: a hex offset column — xxd/hexdump -C
// print "offset:", od prints a bare offset — followed by the payload columns.
var reHexdumpRow = regexp.MustCompile(`^([0-9a-fA-F]{4,16}):?[ \t]+(\S.*)$`)

// collapseHexdumpRows replaces each run of >= hexdumpMinRun consecutive rows
// whose payload columns are identical (the offset column is ignored —
// DeduplicateLines cannot collapse these) with the run's first row and one
// range marker naming the run's first and last offsets. Zero-fill runs are
// the dominant case and collapse the same way. ok is false when nothing
// collapsed.
func collapseHexdumpRows(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	n := len(lines)
	if n < hexdumpMinRun {
		return s, false
	}
	exempt := func(k int) bool { return k < hexdumpEdgeLines || k >= n-hexdumpEdgeLines }
	out := make([]string, 0, n)
	changed := false
	i := 0
	for i < n {
		m := reHexdumpRow.FindStringSubmatch(lines[i])
		if m == nil || exempt(i) {
			out = append(out, lines[i])
			i++
			continue
		}
		key := m[2]
		j := i + 1
		for j < n {
			if exempt(j) {
				break
			}
			m2 := reHexdumpRow.FindStringSubmatch(lines[j])
			if m2 == nil || m2[2] != key {
				break
			}
			j++
		}
		out = append(out, lines[i])
		if j-i >= hexdumpMinRun {
			out = append(out, fmt.Sprintf("... (rows 0x%s-0x%s identical to previous)",
				hexOffset(m[1]), hexOffset(offsetOf(lines[j-1]))))
			changed = true
			i = j
		} else {
			for k := i + 1; k < j; k++ {
				out = append(out, lines[k])
			}
			i = j
		}
	}
	if !changed {
		return s, false
	}
	return strings.Join(out, "\n"), true
}

// offsetOf returns the offset column of a dump row ("" for a non-row).
func offsetOf(line string) string {
	if m := reHexdumpRow.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

// hexOffset normalizes an offset column to the marker's 0x180 spelling.
func hexOffset(tok string) string {
	t := strings.TrimLeft(tok, "0")
	if t == "" {
		t = "0"
	}
	return t
}
