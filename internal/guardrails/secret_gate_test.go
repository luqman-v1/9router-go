package guardrails

import "testing"

// TestSecretGateMatchesEveryDetectorSample pins the one failure mode that
// matters for the stored-secret redaction fast path: a payload whose wire
// bytes contain no gate literal skips the detector walk, so a detector whose
// credential carries no literal would be silently unmasked in stored
// request details. Every detector sample must gate-match; adding a detector
// without adding its literal to secretGateLiterals fails here.
func TestSecretGateMatchesEveryDetectorSample(t *testing.T) {
	for _, tt := range secretDetectorSamples {
		if !HasSecretShape([]byte(tt.text)) {
			t.Errorf("%s sample %q carries no secret-gate literal — stored redaction would skip it", tt.detector, tt.text)
		}
	}
}

// TestSecretGateMatchesCaseVariants covers the case-folding half: the
// case-sensitive key prefixes are matched by the gate in either letter case,
// which costs a false positive at most (the walk runs, finds nothing).
func TestSecretGateMatchesCaseVariants(t *testing.T) {
	keyBody := "A1B2A1B2A1B2A1B2"
	for _, text := range []string{
		"sk-" + "ABCDEFGHIJKLMNOPQRST",
		"BEARER " + "abcdefghijklmnopqrstuvwx",
		"PASSWORD=" + "s3cr3t-value-12345",
		"akia" + keyBody,
		"Hf_AbCdEfGhIjKlMnOpQrStUvWxYz1234",
	} {
		if !HasSecretShape([]byte(text)) {
			t.Errorf("HasSecretShape(%q) = false, want true", text)
		}
	}
}

// TestSecretGateLeavesOrdinaryBodiesClean keeps the fast path reachable: a
// request body's own field names must not trip the gate, or the gate does
// nothing and the walk stays on every path.
func TestSecretGateLeavesOrdinaryBodiesClean(t *testing.T) {
	for _, text := range []string{
		`"max_tokens":512`,
		`{"model":"gpt-4o","messages":[{"role":"user","content":"explain quicksort"}]}`,
		`"tools":[{"name":"get_weather","description":"look up a city"}]`,
		`"temperature":0.7,"stream":true`,
	} {
		if HasSecretShape([]byte(text)) {
			t.Errorf("HasSecretShape(%q) = true on ordinary content", text)
		}
	}
}
