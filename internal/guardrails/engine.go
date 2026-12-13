package guardrails

import (
	"regexp"
)

// Engine applies a resolved policy to text. It holds no state, so it is safe
// for concurrent use without a lock.
type Engine struct {
	// detectors selects which detector sets run. "pii", "injection" and
	// "secrets" are the names; an empty slice means the policy enables
	// nothing.
	detectors []string
	// action is what fires when any detector matches.
	action Action
	// customDetectors holds compiled custom regex patterns.
	customDetectors []detector
	// customReplacements maps detector name to a custom replacement string.
	customReplacements map[string]string
}

// NewEngine builds an engine from a policy's detector names and action.
func NewEngine(detectors []string, action Action) *Engine {
	if action == "" {
		action = ActionLogOnly
	}
	return &Engine{detectors: resolveDetectorNames(detectors), action: action}
}

// detectorGroups maps a detector name to the group it runs in. The detectors are
// declared in three lists and the engine runs lists, so a request naming a single
// detector has to be resolved to its list or it matches nothing.
var detectorGroups = func() map[string]string {
	out := map[string]string{}
	for group, list := range map[string][]detector{
		"pii":       piiDetectors,
		"injection": injectionDetectors,
		"secrets":   secretDetectors,
	} {
		for _, d := range list {
			out[d.name] = group
		}
	}
	return out
}()

// resolveDetectorNames widens what NewEngine accepts.
//
// The engine runs detector GROUPS — pii, injection, secrets — because the
// detectors are declared in lists. An operator who names one detector, as the
// settings surface invites them to, got an engine that ran nothing at all: the
// name matched no group and every group's run was skipped. That is a silent
// failure, the worst kind for a security policy, so a name is now resolved to the
// group it belongs to and both spellings work.
//
// A group name passes through, and a name that is neither a group nor a known
// detector passes through too, so an unknown spelling fails loudly elsewhere
// rather than being quietly dropped here.
func resolveDetectorNames(names []string) []string {
	if len(names) == 0 {
		return names
	}
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if group, ok := detectorGroups[n]; ok {
			n = group
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// NewEngineWithCustom builds an engine with detector names, action, and custom patterns.
func NewEngineWithCustom(detectors []string, action Action, customPatterns []CustomPattern) *Engine {
	e := NewEngine(detectors, action)
	if len(customPatterns) > 0 {
		e.customDetectors = make([]detector, 0, len(customPatterns))
		e.customReplacements = make(map[string]string)
		for _, cp := range customPatterns {
			if cp.Regex == "" {
				continue
			}
			re, err := regexp.Compile(cp.Regex)
			if err != nil {
				continue
			}
			name := cp.Name
			if name == "" {
				name = "custom"
			}
			e.customDetectors = append(e.customDetectors, detector{
				name:     name,
				re:       re,
				entity:   "CUSTOM_PATTERN",
				severity: SeverityMedium,
			})
			if cp.Replacement != "" {
				e.customReplacements[name] = cp.Replacement
			}
		}
	}
	return e
}

// Enabled reports whether the engine runs anything at all. A disabled engine
// must not rewrite content, so callers check this before touching a body.
func (e *Engine) Enabled() bool {
	return e != nil && (len(e.detectors) > 0 || len(e.customDetectors) > 0) && e.action != ActionAllow
}

func (e *Engine) runs(name string) bool {
	for _, d := range e.detectors {
		if d == name {
			return true
		}
	}
	return false
}

// Scan evaluates text and returns the decision.
//
// Findings from every enabled detector are collected before the action is
// applied, so one decision covers the whole message and the audit log records
// everything that matched rather than only what stopped it.
func (e *Engine) Scan(text string) *Decision {
	return e.scanWith(text, nil)
}

// scanWith is Scan with an optional restore set: values the inbound tap
// already masked for this request are replaced with themselves on the way
// out, so a reply that echoes one of them back is restored rather than
// masked a second time (#2189). A value the provider produced on its own is
// not in the set and stays masked.
func (e *Engine) scanWith(text string, allow map[string]struct{}) *Decision {
	if !e.Enabled() || text == "" {
		return &Decision{Action: ActionAllow}
	}

	var findings []Finding
	if e.runs("pii") {
		findings = append(findings, run(piiDetectors, text)...)
	}
	if e.runs("injection") {
		findings = append(findings, run(injectionDetectors, text)...)
	}
	if e.runs("secrets") {
		findings = append(findings, run(secretDetectors, text)...)
	}
	if len(e.customDetectors) > 0 {
		for _, f := range run(e.customDetectors, text) {
			if repl, ok := e.customReplacements[f.Detector]; ok && repl != "" {
				f.Redacted = repl
			}
			findings = append(findings, f)
		}
	}
	if len(findings) == 0 {
		return &Decision{Action: ActionAllow}
	}
	if e.action == ActionMask && len(allow) > 0 {
		// The restore replaces the span with itself, so maskFindings writes
		// the original value back and the text comes out unchanged.
		for i, f := range findings {
			if f.Start >= 0 && f.Start < f.End && f.End <= len(text) {
				if _, ok := allow[text[f.Start:f.End]]; ok {
					findings[i].Redacted = text[f.Start:f.End]
				}
			}
		}
	}

	d := &Decision{Action: e.action, Findings: findings}
	if e.action == ActionMask {
		if mutated, applied := maskFindings(text, findings); mutated != text {
			d.Mutated = mutated
			d.Masked = applied
		}
	}
	return d
}

// ScanJSON walks a decoded request or response payload and applies the engine
// to every string value it finds, returning the mutated payload.
//
// It is used for the inbound tap: the caller has already parsed the body, so
// rewriting the strings in place avoids re-serialising arbitrary structures
// the gateway does not understand. A non-object, non-array payload is scanned
// as a plain string.
func (e *Engine) ScanJSON(payload any) (any, *Decision) {
	return e.ScanJSONAllow(payload, nil)
}

// ScanJSONAllow is ScanJSON with an optional restore set: values the inbound
// tap masked for this request pass through the response tap unmasked (#2189).
func (e *Engine) ScanJSONAllow(payload any, allow map[string]struct{}) (any, *Decision) {
	if !e.Enabled() {
		return payload, &Decision{Action: ActionAllow}
	}

	worst := ActionAllow
	var all []Finding
	var maskedValues []string
	var mutated bool

	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			d := e.scanWith(t, allow)
			worst = StrictestAction(worst, d.Action)
			all = append(all, d.Findings...)
			maskedValues = append(maskedValues, d.Masked...)
			if d.WasMutated() {
				mutated = true
				return d.Mutated
			}
			return t
		case map[string]any:
			for k, val := range t {
				// A string value is scanned with its key in front of it: the
				// labelled detector needs "client_secret" to be in the scanned
				// text to fire, and a structured body presents the value alone.
				// The value is masked from its own findings, never sliced out
				// of the mutated join: a detector that fires inside the key
				// shortens the join, and slicing at the original key length
				// then runs past the end of the shortened text.
				if s, ok := val.(string); ok {
					prefix := len(k) + len(": ")
					d := e.scanWith(k+": "+s, allow)
					worst = StrictestAction(worst, d.Action)
					findings, spans := splitMapFindings(prefix, d.Findings)
					all = append(all, findings...)
					// d.Masked already covers these spans from the joined scan;
					// only the value-only re-mask's applied list is kept here.
					if d.Action == ActionMask {
						if masked, applied := maskFindings(s, spans); masked != s {
							mutated = true
							t[k] = masked
							maskedValues = append(maskedValues, applied...)
						}
					}
					continue
				}
				t[k] = walk(val)
			}
			return t
		case []any:
			for i, val := range t {
				t[i] = walk(val)
			}
			return t
		default:
			return v
		}
	}

	out := walk(payload)
	if len(all) == 0 {
		return out, &Decision{Action: ActionAllow}
	}
	return out, &Decision{Action: worst, Findings: all, Masked: maskedValues, Mutated: boolMutated(mutated)}
}

func boolMutated(b bool) string {
	if b {
		return "1"
	}
	return ""
}

// splitMapFindings splits the findings of a map value that was scanned
// together with its key into the audit entries and the mask spans.
//
// The findings carry offsets into the joined "key: value" text, so the key's
// own matches and the value's matches have to be told apart before anything
// is rewritten: a match inside the key says nothing about the value's bytes,
// and a match that starts in the key and runs into the value — the labelled
// detector firing on "client_secret: <value>" — redacts only the value's half
// of it, because the label itself stays in the key.
//
// Key matches keep their key-relative offsets in the audit entries but never
// become mask spans: a JSON key is request structure, and renaming it would
// change the shape of the request the provider receives. Value matches are
// rebased onto the value. Spans are ordered widest-first at the same start, so
// the span covering more of the value wins the overlap instead of leaving a
// tail of it unmasked.
func splitMapFindings(prefix int, findings []Finding) ([]Finding, []Finding) {
	if len(findings) == 0 {
		return nil, nil
	}
	var kept []Finding
	var spans []Finding
	for _, f := range findings {
		start := f.Start - prefix
		end := f.End - prefix
		switch {
		case end <= 0:
			// Wholly inside the key: audited, left alone.
			kept = append(kept, f)
		case start < 0:
			// Starts in the key, runs into the value: the label lives in the
			// key, so the value's half is masked flat.
			kept = append(kept, Finding{Detector: f.Detector, Entity: f.Entity, Start: 0, End: end, Severity: f.Severity, Redacted: redactMask})
			spans = append(spans, Finding{Start: 0, End: end, Redacted: redactMask})
		default:
			kept = append(kept, Finding{Detector: f.Detector, Entity: f.Entity, Start: start, End: end, Severity: f.Severity, Redacted: f.Redacted})
			spans = append(spans, Finding{Start: start, End: end, Redacted: f.Redacted})
		}
	}
	for i := 1; i < len(spans); i++ {
		for j := i; j > 0 && (spans[j].Start < spans[j-1].Start || spans[j].Start == spans[j-1].Start && spans[j].End > spans[j-1].End); j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	return kept, spans
}
