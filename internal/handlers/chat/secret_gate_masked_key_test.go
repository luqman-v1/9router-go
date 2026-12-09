package chat

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"9router/proxy/internal/guardrails"
)

// detailPayloadFixture builds the request-detail payload shape logUsage
// stores, with the fields a plain successful request carries. The apiKey
// field is the gateway's own masked connection key.
func detailPayloadFixture(maskedKey string, messages []any) map[string]any {
	return map[string]any{
		"id":             "1-mock/mock-model",
		"provider":       "openai-compatible-chat-bench",
		"model":          "mock/mock-model",
		"requestedModel": "mock/mock-model",
		"connectionId":   "bench-conn",
		"connName":       "mock",
		"apiKey":         maskedKey,
		"status":         "success",
		"timestamp":      "2026-12-03T00:00:00.000Z",
		"latency":        map[string]int64{"ttft": 5, "total": 20},
		"tokens":         map[string]int{"prompt_tokens": 10, "completion_tokens": 2},
		"request":        map[string]any{"messages": messages},
		"response":       map[string]any{"content": "Hello world"},
	}
}

// allocBytesPerCall reports the bytes one call of fn allocates in the steady
// state: the pool-warming runs are discarded and a GC is forced before the
// measurement window so nothing already-garbage is counted.
func allocBytesPerCall(t *testing.T, warmup, runs int, fn func()) float64 {
	t.Helper()
	for range warmup {
		fn()
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// TestRedactStoredSecretsSkipsWalkWhenOnlyTheMaskedKeyCarriesALiteral pins the
// fast path #1737 added. MaskAPIKey keeps the key's first 8 runes, so a stored
// detail's `sk-…` prefix carries a gate literal, and a request whose detail
// holds no real credential must not pay the detector walk for it: the bytes a
// call allocates stay at marshal scale, not walk scale.
func TestRedactStoredSecretsSkipsWalkWhenOnlyTheMaskedKeyCarriesALiteral(t *testing.T) {
	payload := detailPayloadFixture(maskAPIKey("sk-mock-key-1234"),
		[]any{map[string]any{"role": "user", "content": "Hello"}})
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !guardrails.HasSecretShape(raw) {
		t.Skip("this payload does not even fire the gate, so the fast path is not exercised")
	}

	marshalCost := allocBytesPerCall(t, 20, 200, func() {
		_, _ = json.Marshal(payload)
	})
	redactCost := allocBytesPerCall(t, 20, 200, func() {
		if got := redactStoredSecrets(payload); len(got) == 0 {
			t.Errorf("redactStoredSecrets returned an empty payload")
		}
	})

	// The walk decodes the payload into a generic tree and re-runs every
	// detector over every string, which costs several times one marshal.
	// Skipping it must leave the call near marshal scale.
	if redactCost > 3*marshalCost {
		t.Fatalf("redactStoredSecrets allocated %.0f bytes per call with no credential in the payload (one marshal costs %.0f): the detector walk is still running on the gateway's own masked key", redactCost, marshalCost)
	}
}

// TestRedactStoredSecretsStillMasksAPastedCredential is the control: a real
// credential in the stored request must still be masked, so removing the
// masked-key false positive cannot become a leak.
func TestRedactStoredSecretsStillMasksAPastedCredential(t *testing.T) {
	pasted := "sk-" + "live-" + "abcdefghijklmnopqrstuvwxyz012345"
	payload := detailPayloadFixture(maskAPIKey("sk-mock-key-1234"),
		[]any{map[string]any{"role": "user", "content": "use my key " + pasted}})
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !guardrails.HasSecretShape(raw) {
		t.Fatalf("gate did not fire on a payload carrying a real credential")
	}
	got := redactStoredSecrets(payload)
	out, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if strings.Contains(string(out), pasted) {
		t.Fatalf("the pasted credential survived the redaction: %s", out)
	}
}
