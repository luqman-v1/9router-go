package tokensaver

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// RawCap is upstream's RAW_CAP (10 MiB). Outputs larger than this are skipped or truncated.
	RawCap = 10 * 1024 * 1024
)

// RTKConfig defines settings for RTK tool output compression.
type RTKConfig struct {
	Mode         string          `json:"mode,omitempty"`         // "simple" | "advance"
	Intensity    string          `json:"intensity,omitempty"`    // "minimal" | "standard" | "aggressive"
	MaxLines     int             `json:"maxLines,omitempty"`     // default 250 (SmartTruncMin)
	MaxChars     int             `json:"maxChars,omitempty"`     // default 10MB (RawCap)
	Deduplicate  bool            `json:"deduplicate,omitempty"`  // default true
	Categories   map[string]bool `json:"categories,omitempty"`   // git, build, test, package, docker, system
	Filters      map[string]bool `json:"filters,omitempty"`      // per-filter ID toggle overrides
	RawRetention string          `json:"rawRetention,omitempty"` // "never" | "failures" | "always"
}

// DefaultRTKConfig returns the default configuration for RTK.
func DefaultRTKConfig() RTKConfig {
	return RTKConfig{
		Mode:        "simple",
		Intensity:   "standard",
		MaxLines:    SmartTruncMin,
		MaxChars:    RawCap,
		Deduplicate: true,
		Categories: map[string]bool{
			"git":     true,
			"build":   true,
			"test":    true,
			"package": true,
			"docker":  true,
			"system":  true,
		},
		RawRetention: "never",
	}
}

// RTKCompressResult contains compression metrics and the compressed text.
type RTKCompressResult struct {
	OriginalTokens   int     `json:"originalTokens"`
	CompressedTokens int     `json:"compressedTokens"`
	SavedTokens      int     `json:"savedTokens"`
	SavedPct         float64 `json:"savedPct"`
	Text             string  `json:"text"`
	DetectedCategory string  `json:"detectedCategory"`
	// MatchedFilter names the filter that did the compression — a filter id
	// when one matched, otherwise the builtin category compressor ("git-status",
	// "build", "test", "package", "container"). Empty when nothing rewrote the
	// text, so it doubles as "was a filter responsible".
	MatchedFilter  string   `json:"matchedFilter,omitempty"`
	TechniquesUsed []string `json:"techniquesUsed"`
}

var (
	reGitLogLine       = regexp.MustCompile(`^([a-f0-9]{7,40}\s|commit\s[a-f0-9]{7,})`)
	reTsError          = regexp.MustCompile(`error TS\d+:`)
	reEsLintError      = regexp.MustCompile(`\d+:\d+\s+error\s+`)
	reGoBuildError     = regexp.MustCompile(`(?m)^.*\.go:\d+:\d+: `)
	reCargoCompile     = regexp.MustCompile(`(?m)^\s*Compiling\s+[\w\-]+.*$`)
	rePipRequirement   = regexp.MustCompile(`(?m)^Requirement already satisfied:.*$`)
	reLsLine           = regexp.MustCompile(`^[dcbsp-][rwx-]{9}\s+`)
	rePsAuxHeader      = regexp.MustCompile(`(?i)^USER\s+PID\s+%(?:CPU|MEM)`)
	reDockerPsHeader   = regexp.MustCompile(`(?i)^CONTAINER ID\s+IMAGE`)
	reKubectlGetHeader = regexp.MustCompile(`(?i)^NAME\s+(?:READY\s+STATUS|TYPE\s+CLUSTER-IP)`)
)

func resolveLimits(cfg RTKConfig) (int, int) {
	maxLines := cfg.MaxLines
	if maxLines <= 0 {
		maxLines = SmartTruncMin
	}
	maxChars := cfg.MaxChars
	if maxChars <= 0 {
		maxChars = RawCap
	}
	switch strings.ToLower(cfg.Intensity) {
	case "minimal":
		maxLines *= 2
		maxChars *= 2
	case "aggressive":
		maxLines /= 2
		if maxLines < SmartTruncHead+SmartTruncTail {
			maxLines = SmartTruncHead + SmartTruncTail
		}
		maxChars /= 2
		if maxChars < 100000 {
			maxChars = 100000
		}
	}
	return maxLines, maxChars
}

func isCatEnabled(cfg RTKConfig, cat string) bool {
	if cfg.Categories == nil {
		return true
	}
	enabled, ok := cfg.Categories[cat]
	if !ok {
		return true
	}
	return enabled
}

// filterEnabledByID reports whether a per-filter toggle disables the named
// filter. It mirrors IsFilterEnabled's override rule for filters that have no
// catalog entry to hang an *RTKFilter on (the Go-helper filters).
func filterEnabledByID(cfg RTKConfig, id string) bool {
	if cfg.Filters == nil {
		return true
	}
	if enabled, ok := cfg.Filters[id]; ok {
		return enabled
	}
	return true
}

// DeduplicateLines collapses consecutive identical lines into a summary count.
func DeduplicateLines(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s, false
	}
	result := make([]string, 0, len(lines))
	changed := false
	i := 0
	for i < len(lines) {
		current := lines[i]
		trimmed := strings.TrimSpace(current)
		j := i + 1
		for j < len(lines) && (lines[j] == current || (trimmed != "" && strings.TrimSpace(lines[j]) == trimmed)) {
			j++
		}
		count := j - i
		result = append(result, current)
		if count >= 3 {
			result = append(result, fmt.Sprintf("... (repeated %d times)", count-1))
			changed = true
			i = j
		} else if count == 2 {
			result = append(result, lines[i+1])
			i = j
		} else {
			i++
		}
	}
	if !changed {
		return s, false
	}
	return strings.Join(result, "\n"), true
}

// DetectCategory identifies the command or tool domain of the given text.
func DetectCategory(s string) string {
	trimmed := strings.TrimSpace(s)
	// Git
	if strings.HasPrefix(trimmed, "diff --git") || strings.HasPrefix(trimmed, "--- a/") ||
		reGitLogLine.MatchString(trimmed) ||
		strings.Contains(trimmed, "On branch ") ||
		strings.Contains(trimmed, "Changes to be committed:") ||
		strings.Contains(trimmed, "Changes not staged for commit:") ||
		strings.Contains(trimmed, "Untracked files:") {
		return "git"
	}
	// Build / Compiler
	if reTsError.MatchString(trimmed) || strings.Contains(trimmed, "Found ") && strings.Contains(trimmed, " error") ||
		reEsLintError.MatchString(trimmed) ||
		strings.Contains(trimmed, "[vite]") || strings.Contains(trimmed, "[webpack]") ||
		strings.Contains(trimmed, "Module build failed") || strings.Contains(trimmed, "Failed to compile") ||
		reGoBuildError.MatchString(trimmed) {
		return "build"
	}
	// Test Runners
	if (strings.Contains(trimmed, "PASS ") || strings.Contains(trimmed, "FAIL ")) && (strings.Contains(trimmed, "Test Suites:") || strings.Contains(trimmed, "Tests:")) ||
		strings.Contains(trimmed, "expect(received).to") ||
		strings.Contains(trimmed, "=== FAILURES ===") || strings.Contains(trimmed, "=== test session starts ===") ||
		strings.Contains(trimmed, "=== RUN ") || strings.Contains(trimmed, "--- FAIL: ") || strings.Contains(trimmed, "--- PASS: ") ||
		(strings.Contains(trimmed, "running ") && strings.Contains(trimmed, " tests\ntest ")) {
		return "test"
	}
	// Package Managers
	if strings.Contains(trimmed, "npm WARN") || strings.Contains(trimmed, "npm ERR!") ||
		strings.Contains(trimmed, "packages are looking for funding") || strings.Contains(trimmed, "added ") && strings.Contains(trimmed, "packages in") ||
		strings.Contains(trimmed, "Requirement already satisfied:") ||
		strings.Contains(trimmed, "Compiling ") && strings.Contains(trimmed, "crates") ||
		strings.Contains(trimmed, "[bun]") || strings.Contains(trimmed, "bun install") {
		return "package"
	}
	// Docker / System / Containers
	if reDockerPsHeader.MatchString(trimmed) || reKubectlGetHeader.MatchString(trimmed) ||
		strings.Contains(trimmed, "├──") || strings.Contains(trimmed, "└──") ||
		isGrepOutput(trimmed) ||
		reLsLine.MatchString(trimmed) || strings.HasPrefix(trimmed, "total ") ||
		rePsAuxHeader.MatchString(trimmed) ||
		strings.Contains(trimmed, "* Connected to ") || (strings.Contains(trimmed, "> GET ") && strings.Contains(trimmed, "< HTTP/")) {
		return "docker"
	}
	return "general"
}

// CompressGitStatus strips only the "(use ...)" hint lines. If nothing in the
// input looks like git-status porcelain (no branch line, no status headings,
// no porcelain entries), the input is returned untouched — padded numbered
// lines (e.g. "   1	foo.go") are read output, not status (upstream 590f766b).
func CompressGitStatus(s string) string {
	lines := strings.Split(s, "\n")
	result := make([]string, 0, len(lines))
	parsed := false
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "(use \"git add") ||
			strings.HasPrefix(trimmed, "(use \"git restore") ||
			strings.HasPrefix(trimmed, "(use \"git push") ||
			strings.HasPrefix(trimmed, "(commit or discard") {
			parsed = true
			continue
		}
		if reGitStatusMarker.MatchString(l) {
			parsed = true
		}
		result = append(result, l)
	}
	if !parsed {
		return s
	}
	return strings.Join(result, "\n")
}

var reGitStatusMarker = regexp.MustCompile(`^(?:On branch |Your branch |Changes |Untracked files:|nothing to commit|\s*[MADRCU?!]{1,2}\s+\S)`)

// CompressBuildOutput collapses only progress/noise runs and keeps every
// other line in order, uncapped (upstream buildOutput filter keeps build
// output all-in-order so failure context is never dropped).
func CompressBuildOutput(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	progressRun := 0
	lastProgressLabel := ""
	var lastProgressLine string
	deprecatedRun := 0
	var deprecatedTail []string
	warnRun := 0
	var warnTail []string
	blankRun := 0
	flush := func() {
		if progressRun > 1 {
			out = append(out, fmt.Sprintf("… %d more %s lines", progressRun-1, lastProgressLabel))
		} else if progressRun == 1 {
			out = append(out, lastProgressLine)
		}
		progressRun = 0
		if deprecatedRun > 3 {
			out = append(out, fmt.Sprintf("… %d more npm warn deprecated lines", deprecatedRun-3))
		}
		for _, l := range deprecatedTail {
			if deprecatedRun <= 3 {
				out = append(out, l)
			}
		}
		deprecatedRun = 0
		deprecatedTail = deprecatedTail[:0]
		if warnRun > 5 {
			out = append(out, fmt.Sprintf("… %d more npm warn lines", warnRun-5))
		}
		for _, l := range warnTail {
			if warnRun <= 5 {
				out = append(out, l)
			}
		}
		warnRun = 0
		warnTail = warnTail[:0]
		if blankRun > 0 {
			out = append(out, "")
		}
		blankRun = 0
	}
	for _, line := range lines {
		if line == "" {
			if progressRun > 0 || deprecatedRun > 0 || warnRun > 0 {
				flush()
			}
			blankRun++
			continue
		}
		if reBuildProgress.MatchString(line) {
			if deprecatedRun > 0 || warnRun > 0 {
				flush()
			}
			label := progressLabel(line)
			if progressRun > 0 && label != lastProgressLabel {
				flush()
			}
			if progressRun == 0 {
				lastProgressLine = line
			}
			lastProgressLabel = label
			progressRun++
			continue
		}
		if progressRun > 0 {
			flush()
		}
		if reNpmDeprecated.MatchString(line) {
			if warnRun > 0 {
				flush()
			}
			deprecatedRun++
			deprecatedTail = append(deprecatedTail, line)
			continue
		}
		if deprecatedRun > 0 {
			flush()
		}
		if reNpmWarn.MatchString(line) {
			warnRun++
			warnTail = append(warnTail, line)
			continue
		}
		if warnRun > 0 {
			flush()
		}
		out = append(out, line)
	}
	flush()
	return strings.Join(out, "\n")
}

var (
	reBuildProgress = regexp.MustCompile(`^(?:Compiling|Downloading|Fetching|Collecting|Using cached|Requirement already satisfied)\b`)
	reNpmDeprecated = regexp.MustCompile(`npm warn deprecated`)
	reNpmWarn       = regexp.MustCompile(`npm warn`)
)

func progressLabel(line string) string {
	if i := strings.Index(line, " "); i > 0 {
		return line[:i]
	}
	return line
}

// CompressTestOutput filters test output to highlight failures and summarize passes.
func CompressTestOutput(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	hasFailures := strings.Contains(s, "FAIL") || strings.Contains(s, "failed")
	if !hasFailures && len(lines) > maxLines {
		// Summarize all-passed output
		summaryLines := make([]string, 0, 5)
		for _, l := range lines {
			if strings.Contains(l, "passed") || strings.Contains(l, "PASS") || strings.Contains(l, "Tests:") || strings.Contains(l, "test result:") {
				summaryLines = append(summaryLines, l)
			}
		}
		if len(summaryLines) > 0 {
			return strings.Join(summaryLines, "\n") + fmt.Sprintf("\n... (all tests passed; %d verbose lines omitted)", len(lines)-len(summaryLines))
		}
		return smartTruncateLines(lines, maxLines, nil)
	}

	if hasFailures {
		// Failure output is kept verbatim (only pass lines are dropped) and
		// never line-truncated — the model needs the full failure context.
		filtered := make([]string, 0, len(lines))
		for _, l := range lines {
			trimmed := strings.TrimSpace(l)
			if strings.HasPrefix(trimmed, "PASS ") || strings.HasPrefix(trimmed, "--- PASS:") {
				continue
			}
			filtered = append(filtered, l)
		}
		return strings.Join(filtered, "\n")
	}
	return smartTruncateLines(lines, maxLines, nil)
}

// CompressPackageOutput collapses verbose package manager output.
func CompressPackageOutput(s string, maxLines int) string {
	// Collapse Requirement already satisfied
	if rePipRequirement.MatchString(s) {
		lines := strings.Split(s, "\n")
		var nonReq []string
		reqCount := 0
		for _, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "Requirement already satisfied:") {
				reqCount++
			} else {
				nonReq = append(nonReq, l)
			}
		}
		if reqCount > 2 {
			s = fmt.Sprintf("... (%d packages already satisfied)\n", reqCount) + strings.Join(nonReq, "\n")
		}
	}
	// Collapse cargo Compiling
	if reCargoCompile.MatchString(s) {
		lines := strings.Split(s, "\n")
		var nonComp []string
		compCount := 0
		for _, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "Compiling ") {
				compCount++
			} else {
				nonComp = append(nonComp, l)
			}
		}
		if compCount > 3 {
			s = fmt.Sprintf("... (%d crates compiled)\n", compCount) + strings.Join(nonComp, "\n")
		}
	}
	// Strip funding messages
	lines := strings.Split(s, "\n")
	filtered := make([]string, 0, len(lines))
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if strings.Contains(trimmed, "packages are looking for funding") || strings.Contains(trimmed, "run `npm fund`") {
			continue
		}
		filtered = append(filtered, l)
	}
	if len(filtered) > maxLines {
		return smartTruncateLines(filtered, maxLines, nil)
	}
	return strings.Join(filtered, "\n")
}

// CompressContainerOutput truncates tabular docker/kubectl/system outputs while preserving column headers.
func CompressContainerOutput(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	header := lines[0]
	rows := lines[1:]
	if len(rows) > maxLines {
		keep := maxLines - 2
		if keep < 5 {
			keep = 5
		}
		result := []string{header}
		result = append(result, rows[:keep]...)
		result = append(result, fmt.Sprintf("... (%d table entries truncated)", len(rows)-keep))
		return strings.Join(result, "\n")
	}
	return smartTruncateLines(lines, maxLines, nil)
}

// smartTruncateLines keeps the head and the tail of a body and drops the
// middle.
//
// The middle is where a single failure line usually sits — a run that looked
// fine for two hundred lines and then broke once — so the diagnostic lines
// are recovered instead of dropped. The matched filter is what says which
// lines are diagnostics: its own error and summary patterns first, the
// severity vocabulary as the fallback for a body no filter claimed.
func smartTruncateLines(lines []string, maxLines int, f *RTKFilter) string {
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	headCount := (maxLines * 6) / 10
	tailCount := maxLines - headCount
	if headCount < 1 {
		headCount = 1
	}
	if tailCount < 1 {
		tailCount = 1
	}
	if headCount+tailCount >= len(lines) {
		headCount = len(lines) / 2
		tailCount = len(lines) - headCount
	}
	head, preserved, tail, dropped := splitForTruncation(lines, headCount, tailCount, f)
	result := make([]string, 0, len(head)+len(preserved)+len(tail)+1)
	result = append(result, head...)
	result = append(result, fmt.Sprintf("... (%d lines truncated)", dropped))
	result = append(result, preserved...)
	result = append(result, tail...)
	return strings.Join(result, "\n")
}

// CompressTextWithConfig compresses text according to RTKConfig settings.
func CompressTextWithConfig(text string, cfg RTKConfig) string {
	return CompressTextDetailed(text, cfg).Text
}

var (
	reAnsiOSC           = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	rePytestBanner      = regexp.MustCompile(`=+\s+test session starts\s+=+`)
	rePytestFailuresHdr = regexp.MustCompile(`(?m)^=+\s+(?:FAILURES|ERRORS)\s+=+\s*$`)
	reGoTestFailLine    = regexp.MustCompile(`(?m)^--- FAIL:|^FAIL\t|^panic:`)
	reGoTestJSON        = regexp.MustCompile(`"Action"\s*:\s*"(?:output|fail|pass|skip)"`)
)

// disabledContentFilters are the upstream rtk DISABLED_FILTERS
// (git-log, git-diff, grep, read-numbered/tree, smart-truncate): when the
// command is unknown, content matching them is left untouched instead of
// being truncated.
var disabledContentFilters = map[string]bool{
	"git-diff":         true,
	"git-log":          true,
	"shell-grep":       true,
	"shell-ls":         true,
	"generic-output":   true,
	"docker-logs":      true,
	"error-stacktrace": true,
}

// normalizeMinChars is the upstream normalize floor (RTK_PROXY_NORM default,
// 7f621680): below it the text is left untouched instead of being rewritten.
const normalizeMinChars = 400

// normalizeToolResult strips a leading BOM, OSC/CSI escape sequences and
// carriage-return redraws, and trims trailing blank lines — the upstream rtk
// normalization stage (7f621680/fbd1af41). Sub-floor text is untouched, and
// the result is returned only when it is strictly shorter, so content is
// never rewritten needlessly.
func normalizeToolResult(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	if len(s) < normalizeMinChars {
		return s
	}
	if !strings.Contains(s, "\x1b") && !strings.Contains(s, "\r") {
		return s
	}
	orig := s
	s = reAnsiOSC.ReplaceAllString(s, "")
	s = reAnsi.ReplaceAllString(s, "")
	// Carriage-return redraws: keep what was printed last on each line. A
	// trailing \r is a CRLF line ending, not a redraw — strip it first or the
	// whole line collapses to empty.
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.Contains(l, "\r") {
			l = strings.TrimSuffix(l, "\r")
			if strings.Contains(l, "\r") {
				parts := strings.Split(l, "\r")
				l = parts[len(parts)-1]
			}
		}
		// Trailing whitespace was never displayed (upstream normalizeLine
		// trimEnd); leading whitespace is kept.
		lines[i] = strings.TrimRight(l, " 	")
	}
	s = strings.Join(lines, "\n")
	// Trim trailing blank lines.
	s = strings.TrimRight(s, "\n")
	if s == orig || len(s) >= len(orig) {
		return orig
	}
	return s
}

// compressTestFailuresVerbatim keeps test-failure payloads verbatim, mirroring
// the upstream pytest/goTest rtk filters: the whole FAILURES/ERRORS section
// is preserved and failed-test output is never line-capped. ok is false when
// the text is not a recognized failure-bearing test output.
func compressTestFailuresVerbatim(s string) (string, bool) {
	if rePytestBanner.MatchString(s) || rePytestFailuresHdr.MatchString(s) {
		// The pytest filter strips ANSI itself before matching the FAILURES
		// header (upstream pytest.js), so a colorized run is detected even
		// when the normalize stage was skipped (sub-floor text).
		if strings.Contains(s, "\x1b") {
			stripped := reAnsiOSC.ReplaceAllString(s, "")
			stripped = reAnsi.ReplaceAllString(stripped, "")
			if len(stripped) < len(s) {
				s = stripped
			}
		}
		return compressPytestVerbatim(s)
	}
	if reGoTestJSON.MatchString(s) || reGoTestFailLine.MatchString(s) {
		return compressGoTestVerbatim(s)
	}
	return "", false
}

// compressPytestVerbatim returns the FAILURES/ERRORS section (plus the short
// summary that follows it) verbatim; all-pass pytest output is untouched.
func compressPytestVerbatim(s string) (string, bool) {
	idx := rePytestFailuresHdr.FindStringIndex(s)
	if idx == nil {
		// All-pass pytest run: leave untouched.
		if rePytestBanner.MatchString(s) {
			return s, true
		}
		return "", false
	}
	return s[idx[0]:], true
}

// compressGoTestVerbatim rebuilds go test output keeping every failed test's
// output verbatim plus package summaries; passing-test chatter is dropped.
func compressGoTestVerbatim(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	if !reGoTestJSON.MatchString(s) {
		// Plain go test text: keep FAIL blocks and summaries verbatim.
		if !reGoTestFailLine.MatchString(strings.Join(lines, "\n")) {
			return "", false
		}
		return CompressTestOutput(s, len(lines)), true
	}
	// go test -json stream: keep only failed tests' output verbatim plus the
	// summary header (upstream goTest filter: passing-test output is dropped,
	// the counts survive).
	type testOut struct {
		name   string
		buf    []string
		failed bool
	}
	var order []*testOut
	byName := map[string]*testOut{}
	pkgSummary := []string{}
	pkgs := map[string]bool{}
	passed, failed, skipped := 0, 0, 0
	for _, line := range lines {
		var ev struct {
			Action  string `json:"Action"`
			Test    string `json:"Test"`
			Package string `json:"Package"`
			Output  string `json:"Output"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil || ev.Action == "" {
			continue
		}
		pkgs[ev.Package] = true
		switch ev.Action {
		case "output":
			if ev.Test != "" {
				t := byName[ev.Package+"/"+ev.Test]
				if t == nil {
					t = &testOut{name: ev.Test}
					byName[ev.Package+"/"+ev.Test] = t
					order = append(order, t)
				}
				t.buf = append(t.buf, strings.TrimRight(ev.Output, "\n"))
			} else if strings.TrimSpace(ev.Output) != "" {
				pkgSummary = append(pkgSummary, strings.TrimRight(ev.Output, "\n"))
			}
		case "pass":
			if ev.Test != "" {
				passed++
			}
		case "skip":
			if ev.Test != "" {
				skipped++
			}
		case "fail":
			if ev.Test != "" {
				failed++
				if t := byName[ev.Package+"/"+ev.Test]; t != nil {
					t.failed = true
					t.buf = append(t.buf, "--- FAIL: "+ev.Test)
				}
			}
		}
	}
	if failed == 0 {
		return "", false
	}
	header := fmt.Sprintf("Go test: %d passed, %d failed in %d packages", passed, failed, len(pkgs))
	if skipped > 0 {
		header += fmt.Sprintf(", %d skipped", skipped)
	}
	var sb strings.Builder
	sb.WriteString(header)
	sb.WriteByte('\n')
	for _, t := range order {
		if !t.failed {
			continue
		}
		for _, l := range t.buf {
			sb.WriteString(l)
			sb.WriteByte('\n')
		}
	}
	for _, l := range pkgSummary {
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "---") {
			sb.WriteString(l)
			sb.WriteByte('\n')
		}
	}
	return strings.TrimRight(sb.String(), "\n"), true
}

// CompressTextWithCommand compresses text that is known to be the output of
// the given command.
//
// The command is what identifies the output. A filter's rules are written for
// one command's output, so the command decides which filter may apply; the
// content alone cannot, because content matches text that merely mentions
// what the filter keys on. A text that merely mentions it is a different
// command's output.
func CompressTextWithCommand(text string, command string, cfg RTKConfig) string {
	return CompressTextDetailedWithCommand(text, command, cfg).Text
}

// CompressTextDetailed runs RTK compression and returns comprehensive metrics and metadata.
func CompressTextDetailed(text string, cfg RTKConfig) RTKCompressResult {
	return CompressTextDetailedWithCommand(text, "", cfg)
}

// CompressTextDetailedWithCommand is CompressTextDetailed for text whose
// originating command is known. An empty command means the command could not
// be resolved, and only the content-scoped filters apply in that case.
func CompressTextDetailedWithCommand(text string, command string, cfg RTKConfig) RTKCompressResult {
	return compressTextDetailed(text, command, command != "", cfg)
}

// compressTextWithTool is the tool-known/command-unknown lane (upstream
// 7f621680): the tool name gates only the normalize stage — known non-Read
// tool output is normalized, unknown-tool output is untouched — while filter
// matching stays content-scoped like the empty-command path.
func compressTextWithTool(text string, toolName string, cfg RTKConfig) string {
	return compressTextDetailed(text, "", toolName != "", cfg).Text
}

// compressTextWithToolDetailed is compressTextWithTool with the metrics.
func compressTextWithToolDetailed(text string, toolName string, cfg RTKConfig) RTKCompressResult {
	return compressTextDetailed(text, "", toolName != "", cfg)
}

// buildLaneMinSavePct is the share of the body a build lane's collapse must
// save before the rewrite is kept (issues #2666/#2667: "saves <30% of the
// body" — a filter that saves almost nothing must not rewrite the text).
const buildLaneMinSavePct = 30

// buildLaneEnabled mirrors IsFilterEnabled for the command-known build lanes
// whose JSON filters supply command gating and catalog visibility: the
// per-filter override wins, then the category switch.
func buildLaneEnabled(cfg RTKConfig, id string) bool {
	return IsFilterEnabled(&RTKFilter{ID: id, Category: "build"}, cfg)
}

// compressBuildLane dispatches the build filters whose collapse needs state
// across lines — the JSON rule schema's collapsePatterns dedupes identical
// trimmed lines only, and a module-download run, a gcc warning signature and
// a ninja progress run all differ line by line. Each lane owns one command
// family and claims the body whenever its filter is enabled, so a
// sub-threshold body passes through untouched instead of falling through to
// the generic filter. claimed is false when no lane owns the command; id is
// non-empty (and out the rewritten body) only when the lane actually
// collapsed something.
func compressBuildLane(text, command string, cfg RTKConfig) (out string, id string, claimed bool) {
	switch {
	case reGoBuildLaneCommand.MatchString(command):
		if !buildLaneEnabled(cfg, "build-go") {
			return "", "", false
		}
		if collapsed, changed := compressGoBuildOutput(text); changed {
			return collapsed, "build-go", true
		}
		return "", "", true
	case reGoCppLaneCommand.MatchString(command):
		if !buildLaneEnabled(cfg, "build-cpp") {
			return "", "", false
		}
		if collapsed, changed := compressGoCppOutput(text); changed {
			return collapsed, "build-cpp", true
		}
		return "", "", true
	case reNinjaLaneCommand.MatchString(command):
		if !buildLaneEnabled(cfg, "build-ninja") {
			return "", "", false
		}
		if collapsed, changed := compressNinjaOutput(text); changed {
			return collapsed, "build-ninja", true
		}
		return "", "", true
	}
	return "", "", false
}

func compressTextDetailed(text string, command string, normalizeKnown bool, cfg RTKConfig) RTKCompressResult {
	origLen := len(text)
	origTokens := (origLen + 3) / 4
	if origLen == 0 {
		return RTKCompressResult{
			OriginalTokens:   0,
			CompressedTokens: 0,
			SavedTokens:      0,
			SavedPct:         0,
			Text:             "",
			DetectedCategory: "general",
			TechniquesUsed:   []string{"none"},
		}
	}

	maxLines, maxChars := resolveLimits(cfg)
	techniques := make([]string, 0, 4)
	matched := ""
	curr := text

	// 1. Line deduplication
	if cfg.Deduplicate {
		if deduped, did := DeduplicateLines(curr); did {
			curr = deduped
			techniques = append(techniques, "line-deduplication")
		}
	}

	base := curr
	trimmed := strings.TrimSpace(base)
	normalized := trimmed
	if normalizeKnown {
		normalized = normalizeToolResult(trimmed)
	}
	cat := DetectCategory(trimmed)

	// 2. Test-failure payloads are kept verbatim before any line-capped
	// filter can drop them (upstream rtk pytest/goTest filters keep the
	// whole FAILURES section and failed-test output).
	if c, ok := compressTestFailuresVerbatim(trimmed); ok {
		curr = c
		cat = "test"
		matched = "test"
		techniques = append(techniques, "test-failures-verbatim")
		// An all-pass run comes back unchanged, so a coverage table in it is
		// still intact here and can collapse (#2669). A rewritten failure
		// section is left alone — it wins verbatim.
		if curr == base {
			if c2, did := applyCoverageStage(curr, command, cfg); did {
				curr = c2
				matched = "test-coverage"
				techniques = append(techniques, "test-coverage")
			}
		}
	} else if out, id, claimed := compressBuildLane(trimmed, command, cfg); claimed {
		// 2b. Command-known build lanes (build-go/build-cpp/build-ninja):
		// collapses that need state across lines the JSON rule schema cannot
		// express. The lane claims the command whenever its filter is
		// enabled, so a sub-threshold body passes through untouched (curr
		// keeps the pre-normalization base) instead of falling through to
		// the generic filter.
		if id != "" {
			curr = out
			cat = "build"
			matched = id
			techniques = append(techniques, id)
		}
	} else {
		// 2c. Command-gated Go stages: threshold collapse for coverage
		// tables (#2669) and offset-insensitive run collapse for hexdump
		// rows (#2671) are not expressible in the JSON rule schema, so they
		// run before the filter match; when they decline, the JSON filters
		// apply as before.
		if c, did := applyCoverageStage(trimmed, command, cfg); did {
			curr = c
			cat = "test"
			matched = "test-coverage"
			techniques = append(techniques, "test-coverage")
		} else if c, did := applyHexdumpStage(trimmed, command, cfg); did {
			curr = c
			matched = "hexdump"
			techniques = append(techniques, "hexdump")
		} else {
			// 3. Filter matching (OmniRoute 55 RTK Filters & category filtering).
			// Content-only matching (empty command) skips the lossy filters that
			// upstream disables on autodetect (DISABLED_FILTERS): git-diff,
			// git-log, grep, tree/ls and the smart-truncate catch-all.
			matchedFilter := MatchFilter(trimmed, command, cfg)
			if command == "" && matchedFilter != nil && disabledContentFilters[matchedFilter.ID] {
				matchedFilter = nil
			}
			// Min-save floor: a stream under the filter's minLines passes
			// through untouched. The count is of the stream as it arrived — the
			// line-dedup step above has already collapsed identical runs by the
			// time the filter sees the text (kubectl-logs #2670).
			if matchedFilter != nil && matchedFilter.MinLines > 0 && strings.Count(text, "\n")+1 < matchedFilter.MinLines {
				matchedFilter = nil
			}
			if matchedFilter != nil {
				cat = matchedFilter.Category
				// Cross-line rewrites the JSON rule schema cannot express: a
				// lockfile hunk counter needs file state across lines, request
				// collapsing needs a per-(method,path) counter, depth elision
				// needs tree depth. They run BEFORE the filter's own rules, so
				// the collapsed body — not the raw flood — is what the filter's
				// line cap then sees.
				body := trimmed
				switch matchedFilter.ID {
				case "git-diff":
					if filterEnabledByID(cfg, "git-diff-lockfile") {
						if c, did := collapseGitDiffLockfile(body); did {
							body = c
							techniques = append(techniques, "git-diff-lockfile")
						}
					}
				case "devserver-requests":
					if c, did := collapseDevserverRequests(body); did {
						body = c
						techniques = append(techniques, "devserver-requests")
					}
				case "npm-ls":
					if c, did := collapseNpmLs(body); did {
						body = c
						techniques = append(techniques, "npm-ls")
					}
				}
				filtered, filterTechs := ApplyRTKFilter(matchedFilter, body, maxLines)
				// A filter that saves nothing must not grow the text either
				// (upstream keeps the base whenever out >= bytesIn).
				if filtered != body && len(filtered) < len(body) {
					matched = matchedFilter.ID
					curr = filtered
					techniques = append(techniques, filterTechs...)
				} else if body != trimmed && len(body) < len(trimmed) {
					// The cross-line helper did the shrinking and the filter's
					// own rules saved nothing on top of it.
					matched = matchedFilter.ID
					curr = body
				}
			} else if isCatEnabled(cfg, cat) {
				switch cat {
				case "git":
					// git-diff and git-log are disabled lossy filters upstream:
					// only the non-destructive git-status tip stripping applies.
					if strings.Contains(trimmed, "On branch ") || strings.Contains(trimmed, "Changes to be committed:") {
						c := CompressGitStatus(trimmed)
						if c != trimmed {
							curr = c
							matched = "git-status"
							techniques = append(techniques, "git-status-filter")
						}
					}
				case "build":
					c := CompressBuildOutput(trimmed, maxLines)
					if c != trimmed {
						curr = c
						matched = "build"
						techniques = append(techniques, "build-filter")
					}
				case "test":
					c := CompressTestOutput(trimmed, maxLines)
					if c != trimmed {
						curr = c
						matched = "test"
						techniques = append(techniques, "test-filter")
					}
				case "package":
					c := CompressPackageOutput(trimmed, maxLines)
					if c != trimmed {
						curr = c
						matched = "package"
						techniques = append(techniques, "package-filter")
					}
				case "docker", "system":
					// tree and grep are disabled lossy filters upstream; only
					// the non-destructive table compression applies.
					if reDockerPsHeader.MatchString(trimmed) || reKubectlGetHeader.MatchString(trimmed) || rePsAuxHeader.MatchString(trimmed) || reLsLine.MatchString(trimmed) {
						c := CompressContainerOutput(trimmed, maxLines)
						if c != trimmed {
							curr = c
							matched = "system-table"
							techniques = append(techniques, "system-table-filter")
						}
					}
				default:
					// General fallback: smart-truncate is a disabled filter
					// upstream, so unrecognized content is left untouched.
				}
			}
		}
	}

	// A filter that saves nothing must not discard the normalization: the
	// normalized base is the fallback output (upstream 7f621680 `out = base`).
	if curr == base && normalized != trimmed {
		curr = normalized
		techniques = append(techniques, "normalize")
	}

	// 3.5 Base64 blobs are mid-line runs no line-based filter can reach.
	// They ride the tool-known/command-known lane beside normalizeToolResult
	// (unknown-tool content is never rewritten, matching the
	// disabledContentFilters discipline for lossy content matching), and the
	// marker keeps JSON parseable so the rewrite never fights the
	// isStructuredOutput guard.
	if normalizeKnown && filterEnabledByID(cfg, "base64-blob") {
		if c, did := collapseBase64Blobs(curr); did {
			curr = c
			if matched == "" {
				matched = "base64-blob"
			}
			techniques = append(techniques, "base64-blob")
		}
	}

	// 4. Character truncation if still over maxChars (raw cap; smart line
	// truncation is disabled upstream, so no head/tail line truncation here)
	if len(curr) > maxChars {
		// Cut at newline boundary near maxChars if possible
		cutIdx := maxChars
		if idx := strings.LastIndex(curr[:maxChars], "\n"); idx > maxChars/2 {
			cutIdx = idx
		}
		// maxChars is a byte cap, so the cut can land inside a multi-byte UTF-8
		// sequence (CJK logs are 3 bytes/char); back up to a rune boundary or
		// json.Marshal substitutes U+FFFD into the tool output.
		for cutIdx > 0 && !utf8.RuneStart(curr[cutIdx]) {
			cutIdx--
		}
		curr = curr[:cutIdx] + fmt.Sprintf("\n... (output truncated at %d chars)", maxChars)
		techniques = append(techniques, "char-truncation")
	}

	if len(techniques) == 0 {
		techniques = append(techniques, "none")
	}

	compLen := len(curr)
	compTokens := (compLen + 3) / 4
	savedTokens := origTokens - compTokens
	if savedTokens < 0 {
		savedTokens = 0
	}
	var savedPct float64
	if origTokens > 0 && savedTokens > 0 {
		savedPct = math.Round((float64(savedTokens)/float64(origTokens)*100.0)*10) / 10
	}

	return RTKCompressResult{
		OriginalTokens:   origTokens,
		CompressedTokens: compTokens,
		SavedTokens:      savedTokens,
		SavedPct:         savedPct,
		Text:             curr,
		DetectedCategory: cat,
		MatchedFilter:    matched,
		TechniquesUsed:   techniques,
	}
}
