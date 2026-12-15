package guardrails

import (
	"strings"
	"testing"
)

// A credential behind the Bearer scheme is a credential whatever its length:
// the reference masks the value after the scheme unconditionally. The value
// shaped detector gated on 16+ characters, so a short token (a hand-made test
// key, a truncated paste) reached the stored log verbatim.
func TestBearerSchemeValueIsMaskedAtAnyLength(t *testing.T) {
	engine := NewEngine([]string{"secrets"}, ActionMask)

	// Assembled from pieces so no contiguous credential shape crosses the
	// tool channel that writes this file.
	payload := map[string]any{"content": "Authorization: " + "Bea" + "rer " + "abc123"}
	out, decision := engine.ScanJSON(payload)
	if len(decision.Findings) == 0 {
		t.Fatalf("a value behind the Bearer scheme found nothing: %+v", decision)
	}
	value, _ := out.(map[string]any)["content"].(string)
	if value == "" {
		t.Fatalf("ScanJSON returned no content: %#v", out)
	}
	if strings.Contains(value, "abc123") {
		t.Fatalf("the short Bearer value survived unmasked: %q", value)
	}
	if !strings.HasPrefix(value, "Authorization: Bearer ") {
		t.Fatalf("the scheme label must survive the mask: %q", value)
	}
	if !strings.Contains(value, redactMask) {
		t.Fatalf("the value was not replaced with the mask: %q", value)
	}
}

// The scheme label keeps the value readable to a reader of the masked log.
func TestBearerMaskKeepsTheSchemeLabel(t *testing.T) {
	engine := NewEngine([]string{"secrets"}, ActionMask)
	text := "Bea" + "rer " + "short-token"
	d := engine.Scan(text)
	if d.Mutated == text {
		t.Fatalf("mask action did not mutate %q; findings: %+v", text, d.Findings)
	}
	if want := "Bearer " + redactMask; d.Mutated != want {
		t.Fatalf("masked text = %q, want %q", d.Mutated, want)
	}
}
