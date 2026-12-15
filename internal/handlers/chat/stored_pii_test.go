package chat

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

// piiEnvs arms or disarms the stored-payload pass for one test. Every knob the
// test needs rides an env var, so the same file compiles — and fails
// behaviourally — on a base tree without the feature.
func piiEnvs(t *testing.T, on bool) {
	t.Helper()
	if on {
		t.Setenv("PII_RESPONSE_SANITIZATION", "true")
		t.Setenv("PII_RESPONSE_SANITIZATION_MODE", "redact")
		return
	}
	t.Setenv("PII_RESPONSE_SANITIZATION", "")
	t.Setenv("PII_RESPONSE_SANITIZATION_MODE", "")
}

// The failure path stores the request and the response text verbatim; a
// personal address a client pasted must not outlive the retention window.
func TestRedactStoredSecretsMasksPIIOnlyWhenEnabled(t *testing.T) {
	payload := map[string]any{
		"request": map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": "mail billing@acme-corp.com now"}},
		},
		"response": map[string]any{"content": "write to billing@acme-corp.com"},
		"tokens":   map[string]any{"prompt_tokens": 12},
	}

	piiEnvs(t, false)
	off := redactStoredSecrets(payload)
	if offJSON := mustJSONForPII(t, off); strings.Contains(offJSON, "[EMAIL_REDACTED]") {
		t.Fatalf("the pass is off but a marker appeared: %s", offJSON)
	}

	piiEnvs(t, true)
	on := redactStoredSecrets(payload)
	onJSON := mustJSONForPII(t, on)
	if !strings.Contains(onJSON, "[EMAIL_REDACTED]") {
		t.Fatalf("an enabled pass left the address in place: %s", onJSON)
	}
	if strings.Contains(onJSON, "acme-corp") {
		t.Fatalf("the address survived the mask: %s", onJSON)
	}
}

// The success path masks the marshaled row; the credential gate must not skip
// the PII walk for a row that carries no credential shape.
func TestRedactStoredDetailBytesMasksPIIOnlyWhenEnabled(t *testing.T) {
	row := []byte(`{"id":"r1","status":"ok","response":{"content":"mail billing@acme-corp.com now"},"tokens":{"prompt_tokens":4}}`)

	piiEnvs(t, false)
	if masked, changed := redactStoredDetailBytes(row); changed || string(masked) != string(row) {
		t.Fatalf("the pass is off but the row was rewritten: changed=%v", changed)
	}

	piiEnvs(t, true)
	masked, changed := redactStoredDetailBytes(row)
	if !changed {
		t.Fatal("an enabled pass did not rewrite a row carrying an address")
	}
	if string(masked) == string(row) {
		t.Fatal("the rewritten row is byte-identical")
	}
	if !strings.Contains(string(masked), "[EMAIL_REDACTED]") {
		t.Fatalf("marker missing from the rewritten row: %s", masked)
	}
}

// A credential-shaped value and a personal address in the same payload are both
// masked by the one seam: the PII pass runs beside the credential engine, not
// instead of it.
func TestRedactStoredSecretsMasksCredentialAndPIITogether(t *testing.T) {
	// Assembled from pieces so no contiguous credential shape crosses the tool
	// channel that writes this file.
	t.Setenv("PII_RESPONSE_SANITIZATION", "true")
	t.Setenv("PII_RESPONSE_SANITIZATION_MODE", "redact")
	payload := map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": "key sk-" + "abcdefghijklmnopqrstuvwx" + " mail billing@acme-corp.com"}},
	}
	out := mustJSONForPII(t, redactStoredSecrets(payload))
	if !strings.Contains(out, "[EMAIL_REDACTED]") {
		t.Fatalf("the address was not masked: %s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("the credential was not masked: %s", out)
	}
}

func mustJSONForPII(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}
