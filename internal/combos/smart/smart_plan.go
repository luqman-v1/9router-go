package smart

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// plan is one reconcile pass over a combo.
type plan struct {
	models   []string
	rules    []Rule
	added    []string
	removed  []string
	dirty    bool
	previews []RulePreview
}

func buildPlan(models []string, rules []Rule, candidates []Candidate) (*plan, error) {
	compiled, err := compileAll(rules)
	if err != nil {
		return nil, err
	}
	p := &plan{rules: make([]Rule, len(rules))}
	for i, r := range rules {
		p.rules[i] = cloneRule(r)
	}
	p.models = cleanIDs(models)
	if len(p.models) != len(models) {
		p.dirty = true
	}

	// Deny first: an exclude rule removes a model from every include rule's
	// reach, so a deny can never be outvoted by a broader include.
	deny := make(map[string]bool)
	for i := range compiled {
		c := &compiled[i]
		if !c.rule.Enabled || c.rule.Effect != EffectExclude {
			continue
		}
		for _, cand := range candidates {
			if c.matches(cand) {
				deny[cand.ID] = true
			}
		}
	}

	// Liveness is keyed by every spelling a stored member may use, so a member
	// is never pruned for being written the other way round.
	liveByID := make(map[string]Candidate, len(candidates)*2)
	for _, cand := range candidates {
		if !cand.Live {
			continue
		}
		liveByID[cand.ID] = cand
		if cand.Bare != "" {
			liveByID[cand.Bare] = cand
		}
		if cand.AltID != "" {
			liveByID[cand.AltID] = cand
		}
	}

	// presentCanonical tracks which live models already occupy a combo slot,
	// keyed by the candidate's own id rather than by the spelling the member
	// happens to use.
	presentCanonical := make(map[string]bool, len(p.models))
	for _, m := range p.models {
		if cand, ok := liveByID[m]; ok {
			presentCanonical[cand.ID] = true
		}
	}

	for i := range compiled {
		c := &compiled[i]
		r := &p.rules[i]
		if !r.Enabled || r.Effect != EffectInclude {
			// A frozen contribution stays in the combo: switching a rule off
			// must not silently drop the models it put there.
			p.previews = append(p.previews, RulePreview{
				ID: r.ID, Matched: len(r.Resolved), Applied: len(r.Resolved),
			})
			continue
		}

		// A member the operator pulled out of the combo by hand is recorded
		// FIRST, so the pass that notices the removal is also the pass that
		// stops offering the model back.
		var userRemoved []string
		for _, id := range r.Resolved {
			if !slices.Contains(p.models, id) {
				userRemoved = append(userRemoved, id)
			}
		}
		if len(userRemoved) > 0 {
			r.Excluded = unionIDs(r.Excluded, userRemoved)
			p.dirty = true
		}

		matched := 0
		desired := make([]string, 0, 8)
		// The operator's manual removals are keyed by every spelling the
		// candidate carries, so a member pulled out under the node-id or
		// provider-id spelling is not offered back under the addressable one.
		// The expansion is per candidate: an AltID two candidates share (the
		// test helper sets AltID to the alias) must not exclude the other one,
		// so the check below asks whether THIS candidate is excluded rather
		// than consulting a flattened set.
		excluded := make(map[string]bool, len(r.Excluded)*2)
		for _, id := range r.Excluded {
			excluded[id] = true
		}
		for _, cand := range candidates {
			if !cand.Addable || !cand.Live {
				continue
			}
			if deny[cand.ID] {
				continue
			}
			if !r.AllKinds && cand.Kind != KindLLM {
				continue
			}
			if excluded[cand.ID] || excluded[cand.Bare] ||
				(cand.AltID != "" && excluded[cand.AltID]) {
				continue
			}
			if !c.matches(cand) {
				continue
			}
			matched++
			desired = append(desired, cand.ID)
		}
		// The cap keeps the models that already occupy the combo first, then
		// fills the remaining slots in the order the gateway would try them.
		// The auto-picked order ranks by the synced model-intelligence score
		// (issue #2678) when any candidate carries one — the chain leads with
		// the models the leaderboard measured best — and falls back to the
		// alphabetical order (which made the cut arbitrary but at least
		// stable) when no score exists. Unscored candidates rank after
		// scored ones rather than as zero, so an empty intelligence table
		// reads exactly as the alphabetical behavior did.
		sortAutoPicked(desired, candidates)
		capped := false
		if r.MaxMembers > 0 && len(desired) > r.MaxMembers {
			kept := make([]string, 0, r.MaxMembers)
			for _, id := range desired {
				if presentCanonical[id] {
					kept = append(kept, id)
				}
			}
			for _, id := range desired {
				if len(kept) >= r.MaxMembers {
					break
				}
				if !presentCanonical[id] {
					kept = append(kept, id)
				}
			}
			desired = kept
			capped = true
		}

		var toRemove, toAdd []string
		for _, id := range r.Resolved {
			if slices.Contains(desired, id) {
				continue
			}
			cand, alive := liveByID[id]
			if !alive {
				// The model is gone: the row was deleted, the node was
				// removed, or the operator turned it off.
				toRemove = append(toRemove, id)
				continue
			}
			if !cand.Addable {
				// Alive but unreachable — a provider that lost its connection.
				// Absence of reachability is not evidence of death, so the
				// member stays and simply stops being a source of new ones.
				continue
			}
			if slices.Contains(desired, cand.ID) {
				// The claim is spelled differently from the candidate's own
				// id and is still selected under that spelling.
				continue
			}
			toRemove = append(toRemove, id)
		}
		for _, id := range desired {
			// A model already in the combo under ANY of its spellings is one
			// slot, not two: the alternate spelling is there so a member is
			// never pruned for being written the other way round, never so a
			// second rule can add the same model twice.
			if slices.Contains(r.Resolved, id) || presentCanonical[id] {
				continue
			}
			toAdd = append(toAdd, id)
		}
		if len(toRemove) > 0 {
			p.models = removeIDs(p.models, toRemove)
			p.removed = append(p.removed, toRemove...)
			p.dirty = true
		}
		if len(toAdd) > 0 {
			p.models = append(p.models, toAdd...)
			p.added = append(p.added, toAdd...)
			for _, id := range toAdd {
				presentCanonical[id] = true
			}
			p.dirty = true
		}
		r.Resolved = desired
		p.previews = append(p.previews, RulePreview{
			ID: r.ID, Matched: matched, Applied: len(desired), Capped: capped,
		})
	}
	return p, nil
}

// compiled is a rule with its regex already built, so a reconcile compiles
// each pattern once instead of once per candidate.
type compiled struct {
	rule Rule
	re   *regexp.Regexp
}

// sortAutoPicked orders the members a rule matched. With any scored
// candidate present the order is: scored members by score descending, then
// unscored members alphabetically; with none, plain alphabetical — the
// pre-intelligence behavior, byte for byte. Ties inside a group keep the
// alphabetical order, so the cut under MaxMembers stays deterministic.
func sortAutoPicked(ids []string, candidates []Candidate) {
	scored := false
	scores := make(map[string]float64, len(candidates))
	for _, cand := range candidates {
		if cand.Scored {
			scores[cand.ID] = cand.Score
			scored = true
		}
	}
	if !scored {
		sort.Strings(ids)
		return
	}
	slices.SortStableFunc(ids, func(a, b string) int {
		sa, aOk := scores[a]
		sb, bOk := scores[b]
		if aOk != bOk {
			if aOk {
				return -1
			}
			return 1
		}
		if aOk && sa != sb {
			if sa > sb {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
}

func compileAll(rules []Rule) ([]compiled, error) {
	out := make([]compiled, 0, len(rules))
	for _, r := range rules {
		c := compiled{rule: cloneRule(r)}
		if r.Mode == ModeRegex {
			expr := strings.TrimPrefix(strings.TrimSpace(r.Pattern), RegexPrefix)
			re, err := regexp.Compile("^(?:" + expr + ")$")
			if err != nil {
				return nil, fmt.Errorf("smart: rule %s: regex: %w", r.ID, err)
			}
			c.re = re
		}
		out = append(out, c)
	}
	return out, nil
}

// matches reports whether the rule's pattern selects the candidate. Every
// spelling the candidate carries is tried, so "deepseek*" and "kenari/deepseek*"
// both reach "kenari/deepseek-v4", and a pattern written with the provider id
// ("deepseek/*") or a node id ("node-cutad/deepseek*") reaches the same model
// the alias spelling reaches. The AltID is guarded because an empty one is not
// a spelling: a keyword would otherwise contain-match everything.
func (c compiled) matches(cand Candidate) bool {
	switch c.rule.Mode {
	case ModeRegex:
		if c.re.MatchString(cand.ID) || c.re.MatchString(cand.Bare) {
			return true
		}
		return cand.AltID != "" && c.re.MatchString(cand.AltID)
	case ModeKeyword:
		term := strings.ToLower(strings.TrimSpace(c.rule.Pattern))
		if strings.Contains(strings.ToLower(cand.ID), term) ||
			strings.Contains(strings.ToLower(cand.Bare), term) {
			return true
		}
		return cand.AltID != "" && strings.Contains(strings.ToLower(cand.AltID), term)
	default:
		if matchGlob(c.rule.Pattern, cand.ID) || matchGlob(c.rule.Pattern, cand.Bare) {
			return true
		}
		return cand.AltID != "" && matchGlob(c.rule.Pattern, cand.AltID)
	}
}

// matchGlob reports whether a model id matches an ALLOWLIST glob: `*` spans
// separators, the comparison is case-insensitive and anchored at both ends,
// and a pattern without `*` is a whole-string match. Everything but `*` is
// literal, so a pattern can never smuggle in regex syntax of its own.
//
// A `!` in front of a `*`-separated segment negates that segment, the same
// reading the per-key allowlist gives "!term": "* !deepseek*" selects every
// model except the deepseek family, which is the one shape a single rule could
// not otherwise express — "every provider except this one" needed one include
// rule per provider before this. The negation is per segment, so it narrows
// the pattern rather than replacing it: a pattern that is nothing but
// negations matches nothing, because there is no positive term left to select
// with.
//
// This is the semantics of providers.MatchAllowPattern (upstream parity with
// decolua/9router keyAccess.js, #365). It lives here rather than there because
// the commit this branch was cut from predates that function: the providers
// package only ships the segment-local MatchModelPattern, whose single `*`
// cannot cross a `/` and therefore cannot express "kenari/deepseek*". The two
// must never diverge — a pattern an operator writes here has to mean what the
// same pattern means in a per-key allowlist — so once providers ships the
// allowlist matcher this body becomes a delegation to it.
//
// MatchGlob is the exported face of matchGlob: the same pattern semantics
// for callers outside this package that must read the same patterns the same
// way — a per-model budget entry and a combo rule naming the same model must
// agree on whether it matches (issue #2718).
func MatchGlob(pattern, modelID string) bool {
	return matchGlob(pattern, modelID)
}

// matchGlob reports whether modelID matches pattern. A literal pattern is a
// case-insensitive equality; `*` splits the pattern into segments that must
// all appear in order, and a segment opening with `!` negates — it must NOT
// appear in the target. The negation tests the pattern rather than replacing
// it: a pattern that is nothing but
// negations matches nothing, because there is no positive term left to select
// with.
//
// This is the semantics of providers.MatchAllowPattern (upstream parity with
// decolua/9router keyAccess.js, #365). It lives here rather than there because
// the commit this branch was cut from predates that function: the providers
// package only ships the segment-local MatchModelPattern, whose single `*`
// cannot cross a `/` and therefore cannot express "kenari/deepseek*". The two
// must never diverge — a pattern an operator writes here has to mean what the
// same pattern means in a per-key allowlist — so once providers ships the
// allowlist matcher this body becomes a delegation to it.
func matchGlob(pattern, modelID string) bool {
	pattern = strings.TrimSpace(pattern)
	target := strings.TrimSpace(modelID)
	if pattern == "" || target == "" {
		return false
	}
	if !strings.Contains(pattern, "*") {
		return strings.EqualFold(pattern, target)
	}
	if pattern == "*" {
		return true
	}
	// A negated segment is checked against the whole target rather than built
	// into the regex: Go's regexp has no lookahead, and the reading wanted here
	// is "this literal must not appear anywhere", which a case-insensitive
	// substring test states directly. The positive segments still go through
	// the anchored regex, so a pattern keeps meaning what it meant before.
	//
	// Only a `!` that opens a segment negates. One buried inside a literal
	// ("ds/deep!seek") is part of the model id and stays literal: reading it as
	// a negation would silently match the wrong set, so the segment is put back
	// together before the split decides anything.
	var negatives []string
	var positives []string
	for _, part := range strings.Split(pattern, "*") {
		if strings.HasPrefix(part, "!") {
			negatives = append(negatives, strings.TrimPrefix(part, "!"))
			continue
		}
		positives = append(positives, part)
	}
	if len(negatives) > 0 {
		lower := strings.ToLower(target)
		for _, neg := range negatives {
			if neg == "" {
				continue
			}
			if strings.Contains(lower, strings.ToLower(neg)) {
				return false
			}
		}
	}
	if len(positives) == 0 || (len(positives) == 1 && positives[0] == "") {
		// Nothing but negations selects nothing: there is no term left that
		// says what to match.
		return false
	}
	var b strings.Builder
	b.WriteString("(?i)^")
	for i, part := range positives {
		if i > 0 {
			b.WriteString(".*")
		}
		b.WriteString(regexp.QuoteMeta(part))
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		// Unreachable: every literal run is quoted and `*` is the only
		// metacharacter left. Fail closed rather than allow on a parse error.
		return false
	}
	return re.MatchString(target)
}

func normalizeRule(r Rule) Rule {
	if strings.TrimSpace(r.Mode) == "" {
		r.Mode = ModeGlob
	}
	if strings.TrimSpace(r.Effect) == "" {
		r.Effect = EffectInclude
	}
	if r.MaxMembers == 0 {
		r.MaxMembers = DefaultMaxMembers
	}
	r.Pattern = strings.TrimSpace(r.Pattern)
	r.Resolved = cleanIDs(r.Resolved)
	r.Excluded = cleanIDs(r.Excluded)
	return r
}

func assignIDs(rules []Rule) {
	for i := range rules {
		if rules[i].ID == "" {
			rules[i].ID = fmt.Sprintf("r%d", i+1)
		}
	}
}

func cloneRule(r Rule) Rule {
	out := r
	out.Resolved = slices.Clone(r.Resolved)
	out.Excluded = slices.Clone(r.Excluded)
	return out
}

// cleanIDs trims, drops blanks and dedupes while keeping first-seen order.
func cleanIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func unionIDs(a, b []string) []string {
	return cleanIDs(append(slices.Clone(a), b...))
}

func removeIDs(ids, drop []string) []string {
	if len(drop) == 0 {
		return ids
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if slices.Contains(drop, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}
