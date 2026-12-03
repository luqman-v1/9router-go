package guardrails

import "bytes"

// secretGateLiterals are the fixed bytes every secretDetectors pattern
// requires: a provider's key prefix, or a label that names a credential field.
// A payload whose wire bytes (lowercased) contain no literal cannot produce a
// secrets-policy finding, so a caller holding the payload's bytes can skip the
// decode and the recursive tree walk entirely — the walk re-runs the whole
// detector set over every string in the payload, which is the expensive half
// of masking a stored request detail that turns out to hold no secret.
//
// The literals are matched against bytes.ToLower(raw), so every literal is
// checked case-insensitively. The gate is an over-approximation by design: a
// case-sensitive key prefix like "sk-" fires the gate on any letter case,
// which only ever costs a false positive (the walk runs, finds nothing). The
// failure mode that matters is a false negative, and
// TestSecretGateMatchesEveryDetectorSample keeps the list in sync with
// secretDetectors — a new detector or detector sample without its literal
// fails that test.
//
// The literals are plain byte scans, not one alternation regexp: the (?i)
// alternation form measured ~200us on a 350-byte payload, twice the cost of
// the walk it was meant to replace.
var secretGateLiterals = func() [][]byte {
	literals := []string{
		// Provider key prefixes: openai / anthropic / openrouter sk-, google,
		// hugging face, github, slack, aws.
		"sk-", "aiza", "hf_",
		"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_",
		"xoxb-", "xoxa-", "xoxp-", "xoxr-",
		"akia", "asia",
		// Scheme and labels the bearer/labelled detectors carry.
		"bearer", "password", "passwd", "secret",
		"pi_key", "pikey", "pi-key",
		"access_key", "access-key", "accesskey",
		"access_token", "access-token", "accesstoken",
		"auth_token", "auth-token", "authtoken",
		"refresh_token", "refresh-token", "refreshtoken",
		"private_token", "private-token", "privatetoken",
	}
	out := make([][]byte, len(literals))
	for i, literal := range literals {
		out[i] = []byte(literal)
	}
	return out
}()

// HasSecretShape reports whether raw may carry text the secrets policy would
// match, so a caller can decide whether the scan is worth running. It never
// reports false on bytes the secrets detectors would match; it may report
// true on bytes they would not.
func HasSecretShape(raw []byte) bool {
	lowered := bytes.ToLower(raw)
	for _, literal := range secretGateLiterals {
		if bytes.Contains(lowered, literal) {
			return true
		}
	}
	return false
}
