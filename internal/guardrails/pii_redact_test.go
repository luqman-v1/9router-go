package guardrails

import (
	"strings"
	"testing"
)

// piiOn arms the pass for one test and restores the previous mode afterwards.
func piiOn(t *testing.T, mode string) {
	t.Helper()
	t.Setenv(EnvPIIRedaction, "true")
	t.Setenv(EnvPIIMode, mode)
	t.Cleanup(func() {
		// t.Setenv restores the previous value; nothing else to undo.
	})
}

func TestStoredPIIRedactionIsOffByDefault(t *testing.T) {
	out, changed, classes := RedactStoredPII("mail billing@acme-corp.com now")
	if changed || classes != nil {
		t.Fatalf("an unset pass changed the payload: changed=%v classes=%v", changed, classes)
	}
	if out != "mail billing@acme-corp.com now" {
		t.Fatalf("payload mutated with the pass off: %q", out)
	}
	if StoredPIIRedactionEnabled() {
		t.Fatal("the pass must default to off")
	}
}

func TestStoredPIIRedactsEveryClass(t *testing.T) {
	piiOn(t, "redact")

	cases := []struct {
		name   string
		in     string
		marker string
	}{
		{"email", "mail billing@acme-corp.com now", "[EMAIL_REDACTED]"},
		{"ssn", "id 123-45-6789 end", "[SSN_REDACTED]"},
		{"cpf", "doc 123.456.789-09 end", "[CPF_REDACTED]"},
		{"cnpj", "doc 12.345.678/0001-95 end", "[CNPJ_REDACTED]"},
		{"phone_us", "call (555) 123-4567 now", "[PHONE_REDACTED]"},
		{"phone_br", "call +55 (11) 91234-5678 now", "[PHONE_REDACTED]"},
		{"ip_address", "host 192.168.10.20 up", "[IP_REDACTED]"},
		{"ipv6_url", "at http://[::1]:8080/ now", "[IP_REDACTED]"},
		{"aws_key", "key AKIA" + "ABCDEFGHIJKLMNOP" + " here", "[AWS_KEY_REDACTED]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, changed, classes := RedactStoredPII(tc.in)
			if !changed {
				t.Fatalf("nothing redacted in %q (classes %v)", tc.in, classes)
			}
			text, _ := out.(string)
			if !strings.Contains(text, tc.marker) {
				t.Fatalf("marker %q missing from %q", tc.marker, text)
			}
		})
	}
}

// A value the shape proposes but the checksum rejects is not an identifier: a
// 16-digit git SHA or an arbitrary digit run stays readable.
func TestStoredPIIKeepsChecksumRejects(t *testing.T) {
	piiOn(t, "redact")
	for _, in := range []string{
		"sha 0123456789abcdef end",
		"count 1234567890123456 end",
		"revision 1111111111111111 end",
	} {
		out, changed, _ := RedactStoredPII(in)
		if changed {
			t.Fatalf("%q was redacted: %q", in, out)
		}
	}
}

func TestStoredPIIKeepsCodeShapes(t *testing.T) {
	piiOn(t, "redact")
	// Python slicing and a Rust path are colon-bearing code, not addresses; the
	// bare "::" alternative is deliberately absent from the pattern.
	for _, in := range []string{"s[::-1]", "use std::fmt;", "x :: Int"} {
		out, changed, _ := RedactStoredPII(in)
		if changed {
			t.Fatalf("%q was redacted as an address: %q", in, out)
		}
	}
}

func TestStoredPIIWarnDetectsWithoutMutating(t *testing.T) {
	piiOn(t, "warn")
	in := "mail billing@acme-corp.com now"
	out, changed, classes := RedactStoredPII(in)
	if changed {
		t.Fatalf("warn mode must not mutate: %q", out)
	}
	if out != in {
		t.Fatalf("warn mode rewrote the payload: %q", out)
	}
	if len(classes) != 1 || classes[0] != "email" {
		t.Fatalf("warn mode reported classes %v, want [email]", classes)
	}
}

func TestStoredPIIModeOffDisablesThePass(t *testing.T) {
	t.Setenv(EnvPIIRedaction, "true")
	t.Setenv(EnvPIIMode, "off")
	if StoredPIIRedactionEnabled() {
		t.Fatal("mode off must disable the pass even with the flag on")
	}
}

// A zero-width character inside an address obfuscates it from a plain scan;
// the pass strips those bytes before matching.
func TestStoredPIISeesThroughZeroWidthObfuscation(t *testing.T) {
	piiOn(t, "redact")
	in := "mail bil\u200bling@acme-corp.com now"
	out, changed, _ := RedactStoredPII(in)
	if !changed {
		t.Fatal("a zero-width split address was not redacted")
	}
	text, _ := out.(string)
	if strings.Contains(text, "acme-corp") {
		t.Fatalf("the address survived: %q", text)
	}
	if !strings.Contains(text, "[EMAIL_REDACTED]") {
		t.Fatalf("marker missing: %q", text)
	}
}

func TestStoredPIIWalksNestedPayloads(t *testing.T) {
	piiOn(t, "redact")
	payload := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "mail billing@acme-corp.com"},
			map[string]any{"role": "assistant", "content": "no personal data here"},
		},
		"meta": map[string]any{"tokens": 12},
	}
	out, changed, _ := RedactStoredPII(payload)
	if !changed {
		t.Fatal("a nested address was not redacted")
	}
	row, _ := out.(map[string]any)
	msgs, _ := row["messages"].([]any)
	first, _ := msgs[0].(map[string]any)
	content, _ := first["content"].(string)
	if !strings.Contains(content, "[EMAIL_REDACTED]") {
		t.Fatalf("nested address survived: %q", content)
	}
	second, _ := msgs[1].(map[string]any)
	if second["content"] != "no personal data here" {
		t.Fatalf("a PII-free string was rewritten: %q", second["content"])
	}
	if row["meta"] == nil {
		t.Fatal("non-string members were dropped")
	}
}

// A number only a real card carries (Luhn) is masked; the grouped form is what
// the reference proposes, and the repository's own Luhn gate decides.
func TestStoredPIIMasksALuhnValidCard(t *testing.T) {
	piiOn(t, "redact")
	out, changed, _ := RedactStoredPII("card 4111-1111-1111-1111 end")
	if !changed {
		t.Fatal("a Luhn-valid card was not redacted")
	}
	text, _ := out.(string)
	if !strings.Contains(text, "[CC_REDACTED]") {
		t.Fatalf("card marker missing: %q", text)
	}
	if strings.Contains(text, "4111") {
		t.Fatalf("the card number survived: %q", text)
	}
}

// Two adjacent values keep both masks: the boundary byte between them is not
// consumed by the first match.
func TestStoredPIIMasksAdjacentValues(t *testing.T) {
	piiOn(t, "redact")
	out, changed, _ := RedactStoredPII("a@b.co 10.0.0.1 x")
	if !changed {
		t.Fatal("adjacent values were not redacted")
	}
	text, _ := out.(string)
	if strings.Count(text, "[") != 2 || !strings.Contains(text, "[EMAIL_REDACTED] [IP_REDACTED]") {
		t.Fatalf("adjacent masks wrong: %q", text)
	}
}
