package guardrails

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// maskAllowKey is a value that satisfies the generic OpenAI key detector:
// sk- + at least 20 key characters.
const maskAllowKey = "sk-aaaaaaaaaaaaaaaaaaaaaaaa1234"

func TestMaskAllowRoundTrip(t *testing.T) {
	engine := NewEngine([]string{"secrets"}, ActionMask)

	// Inbound: the agent's request is masked and the masked originals are
	// recorded on the decision.
	payload := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "my key is " + maskAllowKey},
		},
	}
	scanned, decision := engine.ScanJSON(payload)
	if !decision.WasMutated() {
		t.Fatal("inbound scan did not mask the key")
	}
	if len(decision.Masked) == 0 {
		t.Fatal("decision recorded no masked originals")
	}
	if !strings.Contains(serializePayload(scanned), "REDACTED") {
		t.Fatalf("scanned payload has no placeholder: %s", serializePayload(scanned))
	}
	if strings.Contains(serializePayload(scanned), maskAllowKey) {
		t.Fatal("scanned payload still carries the key")
	}

	allow := make(map[string]struct{}, len(decision.Masked))
	for _, v := range decision.Masked {
		allow[v] = struct{}{}
	}

	// Outbound: the provider echoes the same key back — it passes through
	// unmasked, because that value belongs to the agent.
	echo := "you sent me " + maskAllowKey + " earlier"
	out := engine.scanWith(echo, allow)
	if out.WasMutated() {
		t.Fatalf("echoed value was masked again: %q", out.Mutated)
	}

	// A value the provider produced on its own is not in the restore set and
	// stays masked.
	other := "fresh key sk-bbbbbbbbbbbbbbbbbbbbbb9999 in reply"
	otherDecision := engine.scanWith(other, allow)
	if !otherDecision.WasMutated() {
		t.Fatal("a provider-generated key was not masked")
	}

	// The buffered response path applies the same restore set.
	body := []byte(`{"choices":[{"message":{"content":"echo ` + maskAllowKey + `"}}]}`)
	filtered, bd := ScanResponseBody(engine, body, allow)
	if bd.WasMutated() {
		t.Fatalf("buffered echo was masked: %s", filtered)
	}
	if !strings.Contains(string(filtered), maskAllowKey) {
		t.Fatalf("buffered echo lost the value: %s", filtered)
	}
}

func TestMaskAllowContext(t *testing.T) {
	ctx := WithMaskAllow(context.Background(), map[string]struct{}{maskAllowKey: {}})
	got := MaskAllowFrom(ctx)
	if _, ok := got[maskAllowKey]; !ok {
		t.Fatalf("MaskAllowFrom lost the value: %v", got)
	}
	if MaskAllowFrom(context.Background()) != nil {
		t.Fatal("empty context returned a set")
	}
	if WithMaskAllow(context.Background(), nil) == nil {
		t.Fatal("nil set was not a no-op")
	}
}

func serializePayload(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
