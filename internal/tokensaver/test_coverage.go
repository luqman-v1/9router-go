package tokensaver

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// defaultCoverageThreshold is the collapse threshold: file rows at or above it
// are elided from a long coverage table (issue #2669). No knob ships for it.
const defaultCoverageThreshold = 90

// minCoverageRows is the min-save heuristic: a table with fewer file rows
// than this passes through untouched.
const minCoverageRows = 30

var (
	// rePytestCovHeader matches pytest-cov's column header
	// ("Name  Stmts  Miss  Cover  Missing").
	rePytestCovHeader = regexp.MustCompile(`^\s*Name\s+Stmts\s+Miss\s+Cover\b`)
	// reJestCovHeader matches istanbul's text-report header
	// ("File | % Stmts | % Branch | % Funcs | % Lines | ...").
	reJestCovHeader = regexp.MustCompile(`^\s*File\s*\|.*% Stmts`)
	// rePctCell matches a pytest coverage cell ("100%", "83.3%").
	rePctCell = regexp.MustCompile(`^(\d{1,3}(?:\.\d+)?)%$`)
	// reJestSep matches an istanbul separator row ("------|------|---").
	reJestSep = regexp.MustCompile(`^[\s|:-]+$`)
)

// coverageRow is one file row of a coverage table: its line index and the
// coverage percentage the row reports.
type coverageRow struct {
	idx int
	pct float64
}

// applyCoverageStage runs the coverage-table collapse when the command-known
// lane names a coverage command (pytest --cov / go test -cover / jest|vitest
// --coverage) and the test-coverage filter is enabled. The output must be
// strictly shorter — a stage that saves nothing changes nothing.
func applyCoverageStage(s, command string, cfg RTKConfig) (string, bool) {
	if commandGatedFilter("test-coverage", command, cfg) == nil {
		return s, false
	}
	c, ok := compressCoverageTables(s, 0)
	if !ok || len(c) >= len(s) {
		return s, false
	}
	return c, true
}

// applyHexdumpStage runs the hexdump run-collapse for xxd/hexdump/od output.
func applyHexdumpStage(s, command string, cfg RTKConfig) (string, bool) {
	if commandGatedFilter("hexdump", command, cfg) == nil {
		return s, false
	}
	c, ok := collapseHexdumpRows(s)
	if !ok || len(c) >= len(s) {
		return s, false
	}
	return c, true
}

// compressCoverageTables elides rows at or above the threshold from a long
// coverage table, keeping the header, every under-threshold row and the
// TOTAL/All files summary verbatim. `go test -cover` prints one
// `coverage: XX.X% of statements` line per package — no table to parse — so
// those one-liners are never touched. ok is false when the text carries no
// collapsible table (the caller keeps the text unchanged).
func compressCoverageTables(s string, threshold int) (string, bool) {
	if threshold <= 0 {
		threshold = defaultCoverageThreshold
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	changed := false
	i := 0
	for i < len(lines) {
		dialect := 0 // 1 = pytest-cov, 2 = istanbul (jest/vitest)
		if rePytestCovHeader.MatchString(lines[i]) {
			dialect = 1
		} else if reJestCovHeader.MatchString(lines[i]) {
			dialect = 2
		}
		if dialect == 0 {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i + 1
		if j < len(lines) && reJestSep.MatchString(lines[j]) {
			j++ // the rule under the header (pytest dashes, istanbul pipes)
		}
		rowStart := j
		rows := make([]coverageRow, 0, 64)
		for j < len(lines) {
			idx, ok := coverageRowIdx(dialect, lines, j)
			if !ok {
				break
			}
			if idx >= 0 {
				rows = append(rows, coverageRow{idx: j, pct: idx})
			}
			j++
		}
		// Header and separator lines verbatim.
		out = append(out, lines[i])
		for k := i + 1; k < rowStart; k++ {
			out = append(out, lines[k])
		}
		if len(rows) < minCoverageRows {
			for k := rowStart; k < j; k++ {
				out = append(out, lines[k])
			}
			i = j
			continue
		}
		// Collapse runs of covered rows: the run's first row is kept, the
		// rest are replaced by one counter line placed where the run starts.
		ri := 0
		for k := rowStart; k < j; k++ {
			if ri < len(rows) && rows[ri].idx == k {
				out = append(out, lines[k])
				if rows[ri].pct >= float64(threshold) {
					e := ri
					for e+1 < len(rows) && rows[e+1].pct >= float64(threshold) {
						e++
					}
					out = append(out, fmt.Sprintf("... (%d files ≥ %d%% elided)", e-ri+1, threshold))
					changed = true
					k = rows[e].idx // skip the dropped rows
					ri = e + 1
				} else {
					ri++
				}
			} else {
				out = append(out, lines[k]) // All files / blanks / stragglers
			}
		}
		i = j
	}
	if !changed {
		return s, false
	}
	return strings.Join(out, "\n"), true
}

// coverageRowIdx parses line j of a table. It returns (pct, true) for a file
// row, (0, true) for a non-row line kept verbatim (summary row, blank), and
// (0, false) when the table ends.
func coverageRowIdx(dialect int, lines []string, j int) (float64, bool) {
	l := lines[j]
	if dialect == 1 {
		fields := strings.Fields(l)
		if len(fields) < 4 || fields[0] == "TOTAL" {
			return 0, false
		}
		for _, f := range fields {
			if m := rePctCell.FindStringSubmatch(f); m != nil {
				pct, err := strconv.ParseFloat(m[1], 64)
				if err != nil {
					return 0, false
				}
				return pct, true
			}
		}
		return 0, false
	}
	// istanbul: rows are pipe-separated; a separator line ends the table.
	if strings.TrimSpace(l) == "" || reJestSep.MatchString(l) || !strings.Contains(l, "|") {
		return 0, false
	}
	cells := strings.Split(l, "|")
	if len(cells) < 5 {
		return 0, false
	}
	if strings.HasPrefix(strings.TrimSpace(cells[0]), "All files") {
		return -1, true // summary row: keep verbatim, not counted
	}
	pct, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(cells[1]), "%"), 64)
	if err != nil {
		return 0, false
	}
	return pct, true
}
