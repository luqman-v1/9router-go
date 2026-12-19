package smart

import (
	json "encoding/json/v2"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Matching modes. A rule names one; an empty mode reads as glob so a client
// that omits it gets the behaviour the pattern looks like.
const (
	ModeGlob    = "glob"
	ModeKeyword = "keyword"
	ModeRegex   = "regex"
)

// Rule effects. An exclude rule always wins over an include rule, the same
// precedence the per-key allowlist gives a deny term.
const (
	EffectInclude = "include"
	EffectExclude = "exclude"
)

// RegexPrefix marks a regex pattern. It is required rather than inferred from
// the characters: a model id may legitimately contain regex metacharacters, and
// a pattern silently read as a regex stops matching the model it names.
const RegexPrefix = "re:"

// DefaultMaxMembers bounds how many models one rule may contribute. A pattern
// like "*" selects most of a catalogue, and a combo is a fallback chain: every
// extra member is another slot the gateway may have to try, on a box that may
// have one cpu. 0 means unlimited and is an explicit operator choice.
const DefaultMaxMembers = 20

// KindLLM is the only kind a rule matches unless it sets AllKinds. Embedding,
// image, tts and stt models cannot serve a chat turn, so they are not
// candidates for a fallback chain by default.
const KindLLM = "llm"

// Rule is one stored pattern and the membership it currently owns.
type Rule struct {
	ID         string `json:"id"`
	Pattern    string `json:"pattern"`
	Mode       string `json:"mode"`
	Effect     string `json:"effect"`
	Enabled    bool   `json:"enabled"`
	MaxMembers int    `json:"maxMembers"`
	AllKinds   bool   `json:"allKinds"`
	// Resolved is the snapshot of what this rule put into the combo. It is the
	// rule's claim, and the only thing a rule is allowed to take back out.
	Resolved []string `json:"resolved,omitempty"`
	// Excluded holds ids the operator removed from the combo by hand. A rule
	// never re-adds them, so a manual removal survives every later reconcile.
	Excluded []string `json:"excluded,omitempty"`
}

// Candidate is one addressable model the rules may consider.
type Candidate struct {
	// ID is the spelling a combo stores: "alias/model".
	ID string
	// Bare is the other spelling a client may write: "model". Rules match
	// against both, the same way the per-key allowlist does.
	Bare string
	// AltID is a second qualified spelling of the same model that a stored
	// member may use — the canonical provider id where it differs from the
	// alias ("deepseek/gpt-x" beside "ds/gpt-x"), or a provider node's id
	// beside its display prefix. It exists so a member is never pruned for
	// being spelled the other way round; a rule pattern written with that
	// spelling selects the candidate too, while the membership it adds still
	// lands under ID, so it cannot create a second slot for one model.
	AltID string
	// Kind is KindLLM for chat-capable models and the provider's own kind
	// otherwise.
	Kind string
	// Addable reports whether a rule may put this model into a combo.
	Addable bool
	// Live reports whether the model still exists. A member that is not live
	// is pruned whatever the pattern says.
	Live bool
	// Score is the synced model-intelligence score for this model (issue
	// #2678), carried by the caller so this package stays database-free.
	// Scored reports whether a score exists: unscored candidates keep the
	// alphabetical order behind scored ones instead of ranking as zero.
	Score  float64
	Scored bool
}

// RulePreview reports what one rule contributes on a dry run.
type RulePreview struct {
	ID      string `json:"id"`
	Matched int    `json:"matched"` // selected by the pattern, before the cap
	Applied int    `json:"applied"` // actually contributed, after the cap
	Capped  bool   `json:"capped"`
}

// PreviewResult is what a dry run reports. Nothing is written.
type PreviewResult struct {
	Models  []string      `json:"models"`
	Added   []string      `json:"added"`
	Removed []string      `json:"removed"`
	Rules   []RulePreview `json:"rules"`
}

// ruleWire is the decode shape of a rule. The fields that carry a default are
// pointers so an absent key can be told apart from an explicit zero: "enabled"
// omitted means enabled, and "maxMembers" omitted means the default cap rather
// than unlimited.
type ruleWire struct {
	ID         string   `json:"id"`
	Pattern    string   `json:"pattern"`
	Mode       string   `json:"mode"`
	Effect     string   `json:"effect"`
	Enabled    *bool    `json:"enabled"`
	MaxMembers *int     `json:"maxMembers"`
	AllKinds   bool     `json:"allKinds"`
	Resolved   []string `json:"resolved"`
	Excluded   []string `json:"excluded"`
}

func (w ruleWire) rule() Rule {
	r := Rule{
		ID:       strings.TrimSpace(w.ID),
		Pattern:  strings.TrimSpace(w.Pattern),
		Mode:     strings.TrimSpace(w.Mode),
		Effect:   strings.TrimSpace(w.Effect),
		AllKinds: w.AllKinds,
	}
	if r.Mode == "" {
		r.Mode = ModeGlob
	}
	if r.Effect == "" {
		r.Effect = EffectInclude
	}
	r.Enabled = w.Enabled == nil || *w.Enabled
	if w.MaxMembers == nil {
		r.MaxMembers = DefaultMaxMembers
	} else {
		r.MaxMembers = *w.MaxMembers
	}
	r.Resolved = cleanIDs(w.Resolved)
	r.Excluded = cleanIDs(w.Excluded)
	return r
}

// Validate reports the first problem with a rule as a stable code plus a
// human-readable message. An empty code means the rule is usable.
func Validate(r Rule) (code, msg string) {
	pattern := strings.TrimSpace(r.Pattern)
	if pattern == "" {
		return "EMPTY_PATTERN", "a rule needs a pattern"
	}
	// The allowlist spells a deny "!term" or "-term"; a rule is a structured
	// object with an effect field, so a LEADING sigil is refused rather than
	// given a second meaning here. A `!` in the middle of a glob is a
	// different thing: it negates one `*`-separated segment, which is how
	// "every provider except this one" is written without one rule per
	// provider. The leading-position refusal stays, because a pattern that
	// opens with a negation has no positive term to select with.
	if strings.HasPrefix(pattern, "!") || strings.HasPrefix(pattern, "-") {
		return "INVALID_RULE_PATTERN",
			`a pattern may not start with "!" or "-"; set effect to "exclude" instead`
	}
	if r.Mode == ModeGlob && strings.Contains(pattern, "!") {
		// A `!` that opens a `*`-separated segment negates it. One buried
		// inside a literal is part of the model id and stays literal, so only
		// the segment-opening position is special — and a pattern that opens
		// with a negation is already refused above, because it has no
		// positive term left to select with.
		for _, seg := range strings.Split(pattern, "*") {
			if strings.HasPrefix(seg, "!") && strings.TrimPrefix(seg, "!") == "" {
				return "INVALID_RULE_PATTERN",
					`a "!" must be followed by the segment it excludes; write "* !term"`
			}
		}
	}
	switch r.Mode {
	case ModeGlob, ModeKeyword:
	case ModeRegex:
		expr, ok := strings.CutPrefix(pattern, RegexPrefix)
		if !ok {
			return "INVALID_REGEX", `a regex pattern must start with "re:"`
		}
		if _, err := regexp.Compile(expr); err != nil {
			return "INVALID_REGEX", fmt.Sprintf("regex does not compile: %v", err)
		}
	default:
		return "INVALID_RULE_MODE", `mode must be one of "glob", "keyword", "regex"`
	}
	switch r.Effect {
	case EffectInclude, EffectExclude:
	default:
		return "INVALID_RULE_EFFECT", `effect must be "include" or "exclude"`
	}
	if r.MaxMembers < 0 {
		return "INVALID_RULE_LIMIT", "maxMembers may not be negative (0 means unlimited)"
	}
	return "", ""
}

// ValidateAll reports the first problem in a rule list.
func ValidateAll(rules []Rule) (code, msg string) {
	for _, r := range rules {
		if code, msg := Validate(r); code != "" {
			return code, msg
		}
	}
	return "", ""
}

// DecodeRules reads a rule list from a request body: a JSON array of rule
// objects, the raw JSON string the column holds, or nil for "no rules". Ids are
// assigned to rules that arrive without one.
func DecodeRules(v any) ([]Rule, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case []Rule:
		out := make([]Rule, 0, len(t))
		for _, r := range t {
			out = append(out, normalizeRule(r))
		}
		assignIDs(out)
		return out, nil
	case string:
		return ParseRules(t)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("smart: encode rules: %w", err)
		}
		var wire []ruleWire
		if err := json.Unmarshal(b, &wire); err != nil {
			return nil, fmt.Errorf("smart: rules must be an array of rule objects: %w", err)
		}
		out := make([]Rule, 0, len(wire))
		for _, w := range wire {
			out = append(out, w.rule())
		}
		assignIDs(out)
		return out, nil
	}
}

// ParseRules reads the stored column. A blank column, "[]" and "null" all mean
// no rules, which is what every combo written before this feature holds.
// Older rows stored the rules column as a double-encoded JSON string;
// when direct unmarshaling fails, unquoting is attempted recursively up to 3 levels.
func ParseRules(raw string) ([]Rule, error) {
	return parseRules(raw, 0)
}

func parseRules(raw string, depth int) ([]Rule, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil, nil
	}
	var wire []ruleWire
	if err := json.Unmarshal([]byte(trimmed), &wire); err != nil {
		if depth < 3 {
			var inner string
			if strErr := json.Unmarshal([]byte(trimmed), &inner); strErr == nil {
				if innerTrimmed := strings.TrimSpace(inner); innerTrimmed != "" {
					return parseRules(innerTrimmed, depth+1)
				}
				return nil, nil
			}
		}
		return nil, fmt.Errorf("smart: stored rules unreadable: %w", err)
	}
	out := make([]Rule, 0, len(wire))
	for _, w := range wire {
		out = append(out, w.rule())
	}
	assignIDs(out)
	return out, nil
}

// EncodeRules writes the column form. An empty list encodes as "[]" so the
// early-out query and the default agree.
func EncodeRules(rules []Rule) (string, error) {
	if len(rules) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return "", fmt.Errorf("smart: encode rules: %w", err)
	}
	return string(b), nil
}

// HasRules reports whether a stored column carries anything, without parsing
// it. It is the cheap check a caller makes before doing any work at all.
func HasRules(raw string) bool {
	switch strings.TrimSpace(raw) {
	case "", "[]", "null":
		return false
	}
	return true
}

// AutoMembers is the set of models the rules currently own: the union of every
// enabled include rule's snapshot. It is derived, never stored, so the
// dashboard can badge managed members without guessing.
func AutoMembers(rules []Rule) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(rules))
	for _, r := range rules {
		if !r.Enabled || r.Effect != EffectInclude {
			continue
		}
		for _, id := range r.Resolved {
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// Reconcile applies the rules to one combo's membership and reports the new
// model list, the new rule list (snapshots refreshed) and whether anything
// changed. Calling it twice with the same inputs changes nothing the second
// time.
func Reconcile(models []string, rules []Rule, candidates []Candidate) ([]string, []Rule, bool, error) {
	p, err := buildPlan(models, rules, candidates)
	if err != nil {
		return nil, nil, false, err
	}
	return p.models, p.rules, p.dirty, nil
}

// Preview is Reconcile without the write: it reports what would change.
func Preview(models []string, rules []Rule, candidates []Candidate) (PreviewResult, error) {
	p, err := buildPlan(models, rules, candidates)
	if err != nil {
		return PreviewResult{}, err
	}
	return PreviewResult{
		Models:  p.models,
		Added:   p.added,
		Removed: p.removed,
		Rules:   p.previews,
	}, nil
}
