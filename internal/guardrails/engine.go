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

func (e *Engine) Scan(text string) *Decision {
	return e.scanWithRestore(text, nil, nil)
}

func (e *Engine) scanWith(text string, allow map[string]struct{}) *Decision {
	return e.scanWithRestore(text, allow, nil)
}

// scanWithRestore first substitutes the placeholders recorded for this
// request's session with the values they stand for (#3038), then scans the
// restored text with those values added to the allow set, so a value the
// gateway just put back is not masked again on its way out.
func (e *Engine) scanWithRestore(text string, allow map[string]struct{}, restore map[string]string) *Decision {
	if !e.Enabled() || text == "" {
		return &Decision{Action: ActionAllow}
	}
	if len(restore) > 0 {
		if restored, values, changed := restoreText(text, restore); changed {
			d := e.scanDetected(restored, allowUnion(allow, values))
			if !d.Blocked() && !d.WasMutated() {
				// Nothing the policy acts on changed; the restore itself is
				// the only edit, and the caller must re-encode it.
				d.Mutated = restored
			}
			return d
		}
	}
	return e.scanDetected(text, allow)
}

func (e *Engine) scanDetected(text string, allow map[string]struct{}) *Decision {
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
				if e.action == ActionMask {
					// The configured string is lossy — every value maps to the
					// same token, so the reply can never be restored (#3038).
					// The hash suffix keeps the placeholder stable per value
					// and carries none of the value.
					f.Redacted = valuePlaceholder(f.Detector, text[f.Start:f.End])
				}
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
		if mutated, applied, pairs := maskFindings(text, findings); mutated != text {
			d.Mutated = mutated
			d.Masked = applied
			d.Restore = pairs
		}
	}
	return d
}

func (e *Engine) ScanJSON(payload any) (any, *Decision) {
	return e.ScanJSONAllow(payload, nil)
}

func (e *Engine) ScanJSONAllow(payload any, allow map[string]struct{}) (any, *Decision) {
	return e.scanJSONAllow(payload, allow, nil)
}

func (e *Engine) scanJSONAllow(payload any, allow map[string]struct{}, restore map[string]string) (any, *Decision) {
	if !e.Enabled() {
		return payload, &Decision{Action: ActionAllow}
	}

	worst := ActionAllow
	var all []Finding
	var maskedValues []string
	var restorePairs map[string]string
	var mutated bool

	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			d := e.scanWithRestore(t, allow, restore)
			worst = StrictestAction(worst, d.Action)
			all = append(all, d.Findings...)
			maskedValues = append(maskedValues, d.Masked...)
			restorePairs = mergeRestorePairs(restorePairs, d.Restore)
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
					// The restore (#3038) happens before the labelled join, so
					// a placeholder inside the value is put back regardless of
					// what the scan then does with the value it revealed.
					rs := s
					var values []string
					if len(restore) > 0 {
						rs, values, _ = restoreText(s, restore)
					}
					rewritten := rs != s
					maskedRewrote := false
					prefix := len(k) + len(": ")
					d := e.scanWith(k+": "+rs, allowUnion(allow, values))
					worst = StrictestAction(worst, d.Action)
					findings, spans := splitMapFindings(prefix, d.Findings)
					all = append(all, findings...)
					// d.Masked already covers these spans from the joined scan;
					// only the value-only re-mask's applied list is kept here.
					if d.Action == ActionMask {
						if masked, applied, pairs := maskFindings(rs, spans); masked != rs {
							mutated = true
							maskedRewrote = true
							t[k] = masked
							maskedValues = append(maskedValues, applied...)
							restorePairs = mergeRestorePairs(restorePairs, pairs)
						}
					}
					if rewritten && !maskedRewrote {
						// The restore was the only edit; write it or the
						// placeholder survives. (A mask rewrite above already
						// carries the restored value.)
						mutated = true
						t[k] = rs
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
	if len(all) == 0 && !mutated {
		return out, &Decision{Action: ActionAllow}
	}
	return out, &Decision{Action: worst, Findings: all, Masked: maskedValues, Mutated: boolMutated(mutated), Restore: restorePairs}
}

func boolMutated(b bool) string {
	if b {
		return "1"
	}
	return ""
}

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
