package translator

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// buildCaisSignature builds a CAIS/CAQS-envelope signature like the newest
// Anthropic models emit: base64( protobuf{1: "claude.ai 2026-01-08", 2: protobuf{1: "CAQS", ...} } ).
func buildCaisSignature(t *testing.T, magic string, caqs bool) string {
	t.Helper()
	inner := []byte{0x0a, 0x04, 'C', 'A', 'Q', 'S'} // field 1, len 4, "CAQS"
	if !caqs {
		inner = []byte{0x0a, 0x04, 'X', 'A', 'Q', 'S'}
	}
	var outer []byte
	m := []byte(magic)
	outer = append(outer, 0x0a, byte(len(m)))
	outer = append(outer, m...)
	outer = append(outer, 0x12, byte(len(inner)))
	outer = append(outer, inner...)
	return "C" + base64.StdEncoding.EncodeToString(outer)[1:]
}

func TestIsValidClaudeSignatureCaisCaqs(t *testing.T) {
	if !IsValidClaudeSignature(buildCaisSignature(t, "claude.ai 2026-01-08", true)) {
		t.Fatal("CAIS/CAQS envelope must validate")
	}
	if IsValidClaudeSignature(buildCaisSignature(t, "claude.ai 2026-01-08", false)) {
		t.Fatal("wrong inner magic must not validate")
	}
	if IsValidClaudeSignature(buildCaisSignature(t, "evil.example 2026-01-08", true)) {
		t.Fatal("wrong outer magic must not validate")
	}
	if IsValidClaudeSignature("C" + strings.Repeat("A", 20)) {
		t.Fatal("non-protobuf payload must not validate")
	}
	// E/R envelopes still validate.
	if !IsValidClaudeSignature("E" + base64.StdEncoding.EncodeToString([]byte{0x12, 1, 2, 3})[1:]) {
		t.Fatal("E envelope must still validate")
	}
	if !HasClaudeSignaturePrefix(buildCaisSignature(t, "claude.ai 2026-01-08", true)) {
		t.Fatal("C prefix must be recognized")
	}
}

func TestClaudeThinkingStoreRoundTrip(t *testing.T) {
	ClearClaudeThinkingStore()
	sig := buildCaisSignature(t, "claude.ai 2026-01-08", true)
	content := []any{
		map[string]any{"type": "thinking", "thinking": "", "signature": sig},
		map[string]any{"type": "tool_use", "id": "toolu_1", "name": "f", "input": map[string]any{}},
	}
	if !StoreClaudeThinking(content, "claude", "claude-sonnet-4-5", "conn1") {
		t.Fatal("store failed")
	}
	RememberClaudeSignatures(content, "claude", "claude-sonnet-4-5")
	if !IsKnownClaudeSignature(sig, "claude", "claude-sonnet-4-5") {
		t.Fatal("remembered signature must be known")
	}
	if !isKnownClaudeSignatureAny(sig) {
		t.Fatal("signature must be known globally for the sanitize path")
	}
	// A signature in a new format is kept once seen, even though the format
	// check rejects it.
	if IsValidClaudeSignature(sig + "x") {
		t.Fatal("tampered signature must not pass the format check")
	}
	segs := RestoreClaudeThinking([]string{"toolu_1"}, "claude", "claude-sonnet-4-5", "conn1")
	if len(segs) != 1 || len(segs[0].Blocks) != 1 {
		t.Fatalf("restore returned %+v", segs)
	}
	// Wrong binding must not restore.
	if RestoreClaudeThinking([]string{"toolu_1"}, "claude", "claude-sonnet-4-5", "other") != nil {
		t.Fatal("restore across connections must fail")
	}
	// Restore splices blocks before their tool_use.
	body := []byte(`{"thinking":{"type":"enabled"},"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"f","input":{}}]}]}`)
	out := RestoreClaudeStoredThinkingBody(body, "claude", "claude-sonnet-4-5", "conn1")
	if !strings.Contains(string(out), `"signature"`) {
		t.Fatalf("restored body missing signature: %s", out)
	}
	// Recovery: a thinking rejection drops the restored blocks once.
	errText := `{"error":{"message":"invalid signature in thinking block"}}`
	var reqMap map[string]any
	if err := unmarshalJSON(out, &reqMap); err != nil {
		t.Fatal(err)
	}
	rec := BuildThinkingRecoveryBody(errText, reqMap)
	if rec == nil {
		t.Fatal("recovery body expected")
	}
	if strings.Contains(mustMarshal(rec), `"signature"`) {
		t.Fatal("recovery body must drop restored thinking")
	}
	if BuildThinkingRecoveryBody(`{"error":{"message":"some other error"}}`, reqMap) != nil {
		t.Fatal("unrelated errors must not trigger recovery")
	}
	ClearClaudeThinkingStore()
}

// A request with no thinking field (or a non-object one) must pass through
// unchanged — the restore path reads body["thinking"]["type"] and a naive
// type assertion panics on the nil map.
func TestRestoreClaudeStoredThinkingBodyNoThinkingObject(t *testing.T) {
	ClearClaudeThinkingStore()
	if !StoreClaudeThinking([]any{
		map[string]any{"type": "thinking", "thinking": "t", "signature": "sig"},
		map[string]any{"type": "tool_use", "id": "toolu_1", "name": "f", "input": map[string]any{}},
	}, "claude", "claude-sonnet-4-5", "conn1") {
		t.Fatal("store failed")
	}
	for _, b := range []string{
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"f","input":{}}]}]}`,
		`{"thinking":null,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"f","input":{}}]}]}`,
		`{"thinking":"enabled","messages":[]}`,
	} {
		out := RestoreClaudeStoredThinkingBody([]byte(b), "claude", "claude-sonnet-4-5", "conn1")
		if string(out) != b {
			t.Fatalf("body must be unchanged without a thinking object: %s", out)
		}
	}
	ClearClaudeThinkingStore()
}

func unmarshalJSON(b []byte, v any) error { return json.Unmarshal(b, v) }

func mustMarshal(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
