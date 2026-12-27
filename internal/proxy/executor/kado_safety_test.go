package executor

import (
	"strings"
	"testing"
)

func TestEnsureKadoSafetyIdentifier_StampsWhenMissing(t *testing.T) {
	body := []byte(`{"model":"kado","messages":[{"role":"user","content":"hi"}]}`)
	out := EnsureKadoSafetyIdentifier(body, "key-123", "conn-1")
	s := string(out)
	if !strings.Contains(s, `"safety_identifier"`) {
		t.Fatalf("expected safety_identifier stamped, got %s", s)
	}
	if !strings.Contains(s, `"model":"kado"`) {
		t.Fatalf("model field must survive the stamp, got %s", s)
	}
}

func TestEnsureKadoSafetyIdentifier_StablePerKey(t *testing.T) {
	body := []byte(`{"model":"kado","messages":[{"role":"user","content":"hi"}]}`)
	a := string(EnsureKadoSafetyIdentifier(body, "key-123", "conn-1"))
	b := string(EnsureKadoSafetyIdentifier(body, "key-123", "conn-2"))
	if a != b {
		t.Errorf("same downstream key must keep one identity across connections:\n%s\n%s", a, b)
	}
	c := string(EnsureKadoSafetyIdentifier(body, "key-999", "conn-1"))
	if a == c {
		t.Error("different downstream keys must not share an identity")
	}
}

func TestEnsureKadoSafetyIdentifier_ClientValueWins(t *testing.T) {
	body := []byte(`{"model":"kado","safety_identifier":"usr_client","messages":[{"role":"user","content":"hi"}]}`)
	out := string(EnsureKadoSafetyIdentifier(body, "key-123", "conn-1"))
	if !strings.Contains(out, `"usr_client"`) {
		t.Fatalf("client-supplied safety_identifier must be preserved, got %s", out)
	}
}

func TestEnsureKadoSafetyIdentifier_FallbacksAndMalformed(t *testing.T) {
	body := []byte(`{"model":"kado","messages":[{"role":"user","content":"hi"}]}`)
	if out := string(EnsureKadoSafetyIdentifier(body, "", "conn-9")); !strings.Contains(out, `"safety_identifier"`) {
		t.Errorf("connection id alone must still stamp an identity, got %s", out)
	}
	if out := EnsureKadoSafetyIdentifier(body, "", ""); string(out) != string(body) {
		t.Errorf("no identity source must leave the body untouched, got %s", out)
	}
	broken := []byte(`{not json`)
	if out := EnsureKadoSafetyIdentifier(broken, "key-123", ""); string(out) != string(broken) {
		t.Errorf("malformed body must pass through untouched, got %s", out)
	}
}
