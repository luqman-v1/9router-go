package guardrails

import "bytes"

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
