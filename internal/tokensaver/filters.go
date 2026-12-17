package tokensaver

import (
	"embed"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

//go:embed filters/*.json
var filtersFS embed.FS

// RawFilterJSON represents the JSON schema of a filter in filters/*.json.
type RawFilterJSON struct {
	ID          string            `json:"id"`
	Label       string            `json:"label"`
	Description string            `json:"description"`
	Category    string            `json:"category"`
	Priority    int               `json:"priority"`
	Match       RawFilterMatch    `json:"match"`
	Rules       RawFilterRules    `json:"rules"`
	Preserve    RawFilterPreserve `json:"preserve"`
}

type RawFilterMatch struct {
	Commands    []string `json:"commands"`
	Patterns    []string `json:"patterns"`
	OutputTypes []string `json:"outputTypes"`
}

type RawFilterRules struct {
	StripAnsi        bool             `json:"stripAnsi"`
	MatchOutput      []RawMatchOutput `json:"matchOutput"`
	IncludePatterns  []string         `json:"includePatterns"`
	DropPatterns     []string         `json:"dropPatterns"`
	CollapsePatterns []string         `json:"collapsePatterns"`
	Deduplicate      bool             `json:"deduplicate"`
	MaxLines         int              `json:"maxLines"`
	HeadLines        int              `json:"headLines"`
	TailLines        int              `json:"tailLines"`
	MinLines         int              `json:"minLines"`
	OnEmpty          string           `json:"onEmpty"`
}

type RawMatchOutput struct {
	Pattern string `json:"pattern"`
	Message string `json:"message"`
	Unless  string `json:"unless,omitempty"`
}

type RawFilterPreserve struct {
	ErrorPatterns   []string `json:"errorPatterns"`
	SummaryPatterns []string `json:"summaryPatterns"`
}

// RTKFilter represents a loaded and compiled RTK filter.
type RTKFilter struct {
	ID               string
	Label            string
	Description      string
	RawCategory      string
	Category         string // Normalized category: git, build, test, package, docker, system
	Priority         int
	Commands         []*regexp.Regexp
	Patterns         []*regexp.Regexp
	IncludePatterns  []*regexp.Regexp
	DropPatterns     []*regexp.Regexp
	CollapsePatterns []*regexp.Regexp
	MatchOutputs     []CompiledMatchOutput
	ErrorPatterns    []*regexp.Regexp
	SummaryPatterns  []*regexp.Regexp
	StripAnsi        bool
	Deduplicate      bool
	MaxLines         int
	HeadLines        int
	TailLines        int
	MinLines         int
	OnEmpty          string
}

type CompiledMatchOutput struct {
	Pattern *regexp.Regexp
	Message string
	Unless  *regexp.Regexp
}

// FilterInfo represents filter metadata returned by the API.
type FilterInfo struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Priority    int    `json:"priority"`
	Enabled     bool   `json:"enabled"`
}

var (
	loadedFilters     []*RTKFilter
	loadFiltersOnce   sync.Once
	reAnsi            = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	severityWordsList = []string{
		"error", "failed", "failure", "exception", "traceback", "fail",
		"ts\\d{4}", "✖", "fatal", "panic", "critical",
	}
	reSeverity = regexp.MustCompile(`(?i)` + strings.Join(severityWordsList, "|"))
)

// NormalizeFilterCategory maps raw category to standard categories.
func NormalizeFilterCategory(cat string) string {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "git":
		return "git"
	case "build":
		return "build"
	case "test":
		return "test"
	case "package":
		return "package"
	case "docker", "cloud", "infra":
		return "docker"
	case "system", "shell", "generic":
		return "system"
	default:
		return "system"
	}
}

func compileRegexSafe(pat string) *regexp.Regexp {
	if pat == "" {
		return nil
	}
	// Case-insensitive compilation matching upstream TypeScript behavior.
	//
	// The multiline flag mirrors upstream's /m on every autodetect regex
	// (open-sse/rtk/autodetect.js:18-26). Without it Go's ^ only matches at the
	// start of the whole string, so a single banner line ahead of the real
	// output — "Here is the diff:", a shell prompt, a leading blank — defeated
	// every anchored detection pattern and the body fell through to the
	// generic filter. Upstream anchors with /m precisely so it does not.
	re, err := regexp.Compile("(?im)" + pat)
	if err != nil {
		// Fallback without prefix
		re, err = regexp.Compile(pat)
		if err != nil {
			return nil
		}
	}
	return re
}

func compileRegexList(patterns []string) []*regexp.Regexp {
	res := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		if re := compileRegexSafe(p); re != nil {
			res = append(res, re)
		}
	}
	return res
}

// LoadFilters dynamically loads and parses the 55 embedded filter JSON files.
func LoadFilters() []*RTKFilter {
	loadFiltersOnce.Do(func() {
		entries, err := filtersFS.ReadDir("filters")
		if err != nil {
			return
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			data, err := filtersFS.ReadFile("filters/" + entry.Name())
			if err != nil {
				continue
			}
			var raw RawFilterJSON
			if err := json.Unmarshal(data, &raw); err != nil {
				continue
			}

			normCat := NormalizeFilterCategory(raw.Category)

			matchOutputs := make([]CompiledMatchOutput, 0, len(raw.Rules.MatchOutput))
			for _, mo := range raw.Rules.MatchOutput {
				pat := compileRegexSafe(mo.Pattern)
				if pat == nil {
					continue
				}
				var un *regexp.Regexp
				if mo.Unless != "" {
					un = compileRegexSafe(mo.Unless)
				}
				matchOutputs = append(matchOutputs, CompiledMatchOutput{
					Pattern: pat,
					Message: mo.Message,
					Unless:  un,
				})
			}

			f := &RTKFilter{
				ID:               raw.ID,
				Label:            raw.Label,
				Description:      raw.Description,
				RawCategory:      raw.Category,
				Category:         normCat,
				Priority:         raw.Priority,
				Commands:         compileRegexList(raw.Match.Commands),
				Patterns:         compileRegexList(raw.Match.Patterns),
				IncludePatterns:  compileRegexList(raw.Rules.IncludePatterns),
				DropPatterns:     compileRegexList(raw.Rules.DropPatterns),
				CollapsePatterns: compileRegexList(raw.Rules.CollapsePatterns),
				MatchOutputs:     matchOutputs,
				ErrorPatterns:    compileRegexList(raw.Preserve.ErrorPatterns),
				SummaryPatterns:  compileRegexList(raw.Preserve.SummaryPatterns),
				StripAnsi:        raw.Rules.StripAnsi,
				Deduplicate:      raw.Rules.Deduplicate,
				MaxLines:         raw.Rules.MaxLines,
				HeadLines:        raw.Rules.HeadLines,
				TailLines:        raw.Rules.TailLines,
				MinLines:         raw.Rules.MinLines,
				OnEmpty:          raw.Rules.OnEmpty,
			}
			loadedFilters = append(loadedFilters, f)
		}

		// Sort by Priority descending, then ID ascending
		sort.Slice(loadedFilters, func(i, j int) bool {
			if loadedFilters[i].Priority != loadedFilters[j].Priority {
				return loadedFilters[i].Priority > loadedFilters[j].Priority
			}
			return loadedFilters[i].ID < loadedFilters[j].ID
		})
	})
	return loadedFilters
}

// GetFilterCatalog returns all filters mapped to FilterInfo with enabled status.
func GetFilterCatalog(cfg RTKConfig) []FilterInfo {
	filters := LoadFilters()
	res := make([]FilterInfo, len(filters))
	for i, f := range filters {
		res[i] = FilterInfo{
			ID:          f.ID,
			Label:       f.Label,
			Category:    f.Category,
			Description: f.Description,
			Priority:    f.Priority,
			Enabled:     IsFilterEnabled(f, cfg),
		}
	}
	return res
}

// IsFilterEnabled checks if a filter is enabled according to category settings and filter ID overrides.
func IsFilterEnabled(f *RTKFilter, cfg RTKConfig) bool {
	// 1. Check explicit per-filter override if present
	if cfg.Filters != nil {
		if enabled, exists := cfg.Filters[f.ID]; exists {
			return enabled
		}
	}
	// 2. Fall back to category enabled status
	return isCatEnabled(cfg, f.Category)
}

// A JSON document must never be rewritten by a prose filter. Every filter
// reduces its input line by line, so applying one to structured output silently
// deletes the data lines and leaves unparseable JSON behind. The per-filter
// command patterns cannot cover it: they name the command that produced the
// body, not the shape of the body, and a command's output is not always
// prose — `cat package.json` is a JSON document, and json-output's
// includePatterns keep the structural lines and a few named keys, so applying
// it deletes every other data line and the result no longer parses.
//
// Go's RE2 has no negative lookahead, so the two filters that document this
// exclusion upstream (gh, kubectl) cannot express it as a single pattern.
// Detection is therefore done on the payload itself: anything that parses as
// JSON is passed through untouched.

// reStructuredJSON matches a complete JSON document spanning the whole input.
var reStructuredJSON = regexp.MustCompile(`\A\s*[[{][\s\S]*[\]}]\s*\z`)

// isStructuredOutput reports whether text is a single JSON document, i.e. the
// kind of payload a line-based filter would corrupt.
//
// The check stays deliberately permissive. This gate exists so a body v2 would
// reject still reaches the model intact rather than being filtered line by
// line, so duplicate names and invalid UTF-8 must not fail it; IsValid rejects both
// by default. AllowDuplicateNames and AllowInvalidUTF8 restore what a lenient
// reader accepts, leaving only genuine syntax errors to reject the payload.
func isStructuredOutput(text string) bool {
	trimmed := strings.TrimSpace(text)
	if !reStructuredJSON.MatchString(trimmed) {
		return false
	}
	return jsontext.Value(trimmed).IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

// reHTTPStatusLine matches the status line of a curl-style exchange dump.
var reHTTPStatusLine = regexp.MustCompile(`(?m)^HTTP/\d(?:\.\d)? \d{3}`)

// isHTTPExchangeJSON reports whether text is an HTTP exchange (a status line
// and headers) whose body is a JSON document.
//
// The structured-output gate above only fires when the whole payload is one
// JSON document, so a curl dump — headers plus a JSON body — falls through to
// the curl filter, whose include patterns keep the status line and the lines
// starting with `{` or `<`. Every other body line is a data line, so a
// pretty-printed JSON body is cut down to its opening brace and the model gets
// a payload that no longer parses. The same rationale as isStructuredOutput
// applies to the body half of an exchange, so it is detected on the body:
// anything after the first blank line that parses as JSON passes through.
func isHTTPExchangeJSON(text string) bool {
	if !reHTTPStatusLine.MatchString(text) {
		return false
	}
	sep := reBlankLineSeparator.FindStringIndex(text)
	if sep == nil {
		return false
	}
	body := strings.TrimSpace(text[sep[1]:])
	if body == "" || (body[0] != '{' && body[0] != '[') {
		return false
	}
	return jsontext.Value(body).IsValid(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

var reBlankLineSeparator = regexp.MustCompile(`\r?\n\r?\n`)

// commandGatedFilter returns the loaded filter with the given id when the
// command-known lane names its commands and the filter is enabled — the gate
// a JSON filter file provides for a Go-side stage. An empty command never
// gates: these stages are command-scoped, so content alone (a Read of a
// saved report) stays intact.
func commandGatedFilter(id, command string, cfg RTKConfig) *RTKFilter {
	if strings.TrimSpace(command) == "" {
		return nil
	}
	cmd := normalizeCommand(strings.TrimSpace(command))
	for _, f := range LoadFilters() {
		if f.ID != id {
			continue
		}
		if !IsFilterEnabled(f, cfg) {
			return nil
		}
		for _, re := range f.Commands {
			if re.MatchString(cmd) {
				return f
			}
		}
		return nil
	}
	return nil
}

// MatchFilter finds the highest priority matching enabled filter for the given text or command.
//
// A filter is chosen by the command that produced the output whenever the
// command is known: a filter that names commands was written for that
// command's output, and matching it on content alone fires its rules on a
// file that merely mentions what the filter keys on — a result replaced by
// "git: already on branch", which the model has no way to account for.
//
// A complete JSON document is never filtered. Every filter reduces its input
// line by line, so applying one to structured output deletes the lines no
// includePattern matches and leaves unparseable JSON behind. The guard
// therefore runs before every selection path: a command that names a filter
// does not make the body prose.
// normalizeCommand folds the global options git accepts before its subcommand
// out of the command line, so "git -C /repo diff" names the same output as
// "git diff". Filter command patterns are written against the bare form, and
// the global flags say where to run and how to page — not what the output is.
// Upstream never needed this: open-sse/rtk/autodetect.js selects on content
// alone, so a wrapped invocation still met the git-diff patterns.
func normalizeCommand(cmd string) string {
	if !strings.HasPrefix(cmd, "git ") {
		return cmd
	}
	fields := strings.Fields(cmd)
	i := 1
	for i < len(fields) {
		f := fields[i]
		if !strings.HasPrefix(f, "-") {
			break
		}
		// These carry their value as the next token rather than after "=".
		switch f {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--super-prefix":
			i += 2
			continue
		}
		i++
	}
	if i >= len(fields) {
		return cmd
	}
	return "git " + strings.Join(fields[i:], " ")
}

func MatchFilter(text string, command string, cfg RTKConfig) *RTKFilter {
	filters := LoadFilters()
	trimmedCmd := normalizeCommand(strings.TrimSpace(command))

	// The guard runs before every selection path, so a command that names a
	// filter does not make the body prose. json-output is the case that
	// matters: it is the one filter whose command list names commands that
	// produce JSON, and its includePatterns keep the structural lines and a
	// few named keys, so applying it deletes every other data line and the
	// result no longer parses. An HTTP exchange whose body is a JSON document
	// is the same shape with a header block in front, so it is guarded too.
	if isStructuredOutput(text) || isHTTPExchangeJSON(text) {
		return nil
	}

	// Phase 1: Try command matching if command is provided
	if trimmedCmd != "" {
		for _, f := range filters {
			if !IsFilterEnabled(f, cfg) {
				continue
			}
			for _, cmdRe := range f.Commands {
				if cmdRe.MatchString(trimmedCmd) {
					return f
				}
			}
		}
	}

	// Phase 2: Try pattern matching against the content.
	//
	// A filter that names commands was written for that command's output. When
	// the command is known and no filter claims it, the output is not any
	// filter's output, so matching one on content alone would rewrite text the
	// agent asked for: a file that merely mentions "Already on" was rewritten
	// to "git: already on branch", and the model had no way to tell. The
	// command identifies the output; the content alone does not.
	//
	// When the command could not be resolved, content matching is all there is,
	// so it stays available.
	for _, f := range filters {
		if !IsFilterEnabled(f, cfg) {
			continue
		}
		// Skip generic-output in first pass so specific filters match first
		if f.ID == "generic-output" {
			continue
		}
		if trimmedCmd != "" && len(f.Commands) > 0 {
			continue
		}
		for _, patRe := range f.Patterns {
			if patRe.MatchString(text) {
				return f
			}
		}
	}

	// Fall back to generic-output if enabled
	for _, f := range filters {
		if f.ID == "generic-output" && IsFilterEnabled(f, cfg) {
			return f
		}
	}

	return nil
}

// ApplyRTKFilter applies the filter rules to text.
func ApplyRTKFilter(f *RTKFilter, text string, maxLinesLimit int) (string, []string) {
	techniques := make([]string, 0, 4)
	techniques = append(techniques, f.ID)

	curr := text
	if f.StripAnsi {
		curr = reAnsi.ReplaceAllString(curr, "")
	}

	// matchOutput check
	if len(f.MatchOutputs) > 0 {
		for _, mo := range f.MatchOutputs {
			if mo.Pattern.MatchString(curr) {
				if mo.Unless != nil && mo.Unless.MatchString(curr) {
					continue
				}
				techniques = append(techniques, f.ID+":match-output")
				return mo.Message, techniques
			}
		}
	}

	rawLines := strings.Split(curr, "\n")
	origLineCount := len(rawLines)
	lines := rawLines

	// 1. Drop patterns
	if len(f.DropPatterns) > 0 {
		filtered := make([]string, 0, len(lines))
		for _, line := range lines {
			drop := false
			for _, dp := range f.DropPatterns {
				if dp.MatchString(line) {
					drop = true
					break
				}
			}
			if !drop {
				filtered = append(filtered, line)
			}
		}
		lines = filtered
	}

	// 2. Include patterns (severity lines bypass drop if includePatterns specified)
	if len(f.IncludePatterns) > 0 {
		kept := make([]string, 0, len(lines))
		for _, line := range lines {
			keep := false
			for _, ip := range f.IncludePatterns {
				if ip.MatchString(line) {
					keep = true
					break
				}
			}
			if !keep && reSeverity.MatchString(line) {
				keep = true
			}
			if keep {
				kept = append(kept, line)
			}
		}
		if len(kept) > 0 {
			lines = kept
			techniques = append(techniques, f.ID+":include")
		}
	}

	// 3. Collapse patterns (collapse duplicates matching collapse patterns)
	if len(f.CollapsePatterns) > 0 {
		seen := make(map[string]bool)
		collapsed := make([]string, 0, len(lines))
		for _, line := range lines {
			matchesCollapse := false
			for _, cp := range f.CollapsePatterns {
				if cp.MatchString(line) {
					matchesCollapse = true
					break
				}
			}
			if matchesCollapse {
				key := strings.TrimSpace(line)
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			collapsed = append(collapsed, line)
		}
		lines = collapsed
	}

	// 4. Per-filter deduplicate
	if f.Deduplicate {
		joined := strings.Join(lines, "\n")
		if deduped, did := DeduplicateLines(joined); did {
			lines = strings.Split(deduped, "\n")
			techniques = append(techniques, f.ID+":deduplicate")
		}
	}

	// 5. Line truncation (smart truncation using filter's maxLines or config maxLines)
	effMaxLines := f.MaxLines
	if effMaxLines <= 0 || (maxLinesLimit > 0 && maxLinesLimit < effMaxLines) {
		effMaxLines = maxLinesLimit
	}
	if effMaxLines > 0 && len(lines) > effMaxLines {
		headCount := f.HeadLines
		tailCount := f.TailLines
		if headCount <= 0 {
			headCount = effMaxLines / 2
		}
		if tailCount <= 0 {
			tailCount = effMaxLines / 2
		}
		if headCount+tailCount >= len(lines) {
			headCount = len(lines) / 2
			tailCount = len(lines) - headCount
		}
		// The head and the tail are kept, and the middle is dropped — but the
		// middle is where a single failure line usually sits, and that line is
		// the one the agent needs. Diagnostic lines are recovered instead of
		// dropped, so the marker reports the lines that were really lost.
		head, preserved, tail, dropped := splitForTruncation(lines, headCount, tailCount, f)
		truncMsg := fmt.Sprintf("... (%d lines truncated by %s)", dropped, f.ID)
		result := make([]string, 0, len(head)+len(preserved)+len(tail)+1)
		result = append(result, head...)
		result = append(result, truncMsg)
		result = append(result, preserved...)
		result = append(result, tail...)
		lines = result
		techniques = append(techniques, f.ID+":truncate")
	}

	out := strings.Join(lines, "\n")
	if strings.TrimSpace(out) == "" && f.OnEmpty != "" {
		out = f.OnEmpty
	}

	if len(lines) < origLineCount {
		techniques = append(techniques, f.ID+":filter")
	}

	return out, techniques
}
