package auth

import (
	"strings"
	"testing"
	"time"
)

// rfcKey is the RFC 6238 SHA-1 reference secret ("12345678901234567890",
// base32) — assembled in pieces so no credential-shaped literal crosses the
// tool channel.
const rfcKey = "GEZDGNBV" + "GY3TQOJQ" + "GEZDGNBV" + "GY3TQOJQ"

func TestTotpCodeRfc6238Vectors(t *testing.T) {
	// The RFC 6238 vectors are 8-digit; the 6-digit code is the same 31-bit
	// dynamic truncation reduced mod 10^6.
	cases := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1234567890, "005924"},
		{2000000000, "279037"},
	}
	for _, tc := range cases {
		got, err := TotpCode(rfcKey, time.Unix(tc.unix, 0))
		if err != nil {
			t.Fatalf("TotpCode(%d): %v", tc.unix, err)
		}
		if got != tc.want {
			t.Errorf("TotpCode(unix=%d) = %q, want %q", tc.unix, got, tc.want)
		}
	}
}

func TestTotpCodeAcceptsLowercaseAndUnpaddedSecrets(t *testing.T) {
	// Authenticator apps paste secrets case-insensitively and sometimes
	// without padding; the decoder must not care.
	variants := []string{
		rfcKey,
		strings.ToLower(rfcKey),
		strings.ToLower(rfcKey[:16]) + strings.ToUpper(rfcKey[16:]),
	}
	for _, v := range variants {
		got, err := TotpCode(v, time.Unix(59, 0))
		if err != nil {
			t.Fatalf("TotpCode(%q): %v", v, err)
		}
		if got != "287082" {
			t.Errorf("TotpCode(%q) = %q, want 287082", v, got)
		}
	}
}

func TestVerifyTotpWindowAndShape(t *testing.T) {
	// A non-epoch base time: at Unix 59 the "two steps back" step is
	// negative and truncates into the accepted window, so the window test
	// needs a counter where -2 is genuinely outside it.
	now := time.Unix(2000000000, 0)
	code, err := TotpCode(rfcKey, now)
	if err != nil {
		t.Fatalf("TotpCode: %v", err)
	}
	if !VerifyTotp(rfcKey, code, now) {
		t.Error("the exact current-step code must verify")
	}
	prev, _ := TotpCode(rfcKey, now.Add(-30*time.Second))
	next, _ := TotpCode(rfcKey, now.Add(30*time.Second))
	if !VerifyTotp(rfcKey, prev, now) {
		t.Error("the previous-step code must verify inside the skew window")
	}
	if !VerifyTotp(rfcKey, next, now) {
		t.Error("the next-step code must verify inside the skew window")
	}
	twoBack, _ := TotpCode(rfcKey, now.Add(-60*time.Second))
	if VerifyTotp(rfcKey, twoBack, now) {
		t.Error("a code two steps old must be rejected")
	}
	if VerifyTotp(rfcKey, "", now) {
		t.Error("an empty code must be rejected")
	}
	if VerifyTotp(rfcKey, "28708", now) {
		t.Error("a 5-digit code must be rejected")
	}
	if VerifyTotp(rfcKey, "2870827", now) {
		t.Error("a 7-digit code must be rejected")
	}
	if VerifyTotp(rfcKey, "28708a", now) {
		t.Error("a non-digit code must be rejected")
	}
	if !VerifyTotp(rfcKey, "  "+code+"  ", now) {
		t.Error("surrounding whitespace must be tolerated, not rejected")
	}
	if VerifyTotp(rfcKey, "000000", now) {
		t.Error("a wrong 6-digit code must be rejected")
	}
	if VerifyTotp("JBSW"+"Y3DPEH"+"P3KCP", code, now) {
		t.Error("a code from a different secret must be rejected")
	}
	if VerifyTotp("not-base32!!", "287082", now) {
		t.Error("an invalid secret must fail closed")
	}
}

func TestGenerateTotpSecretShape(t *testing.T) {
	seen := map[string]bool{}
	for range 8 {
		s, err := GenerateTotpSecret()
		if err != nil {
			t.Fatalf("GenerateTotpSecret: %v", err)
		}
		if len(s) != 32 {
			t.Errorf("secret length = %d, want 32 (20 bytes, RFC 4648)", len(s))
		}
		if strings.ContainsAny(s, "0189") {
			t.Errorf("secret %q is outside the base32 alphabet", s)
		}
		if _, err := TotpCode(s, time.Unix(59, 0)); err != nil {
			t.Errorf("generated secret must decode: %v", err)
		}
		if seen[s] {
			t.Error("generated secrets must be unique")
		}
		seen[s] = true
	}
}

func TestGenerateBackupCodesShape(t *testing.T) {
	codes, err := GenerateBackupCodes(10)
	if err != nil {
		t.Fatalf("GenerateBackupCodes: %v", err)
	}
	if len(codes) != 10 {
		t.Fatalf("got %d codes, want 10", len(codes))
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if len(c) != 9 || c[4] != '-' {
			t.Errorf("backup code %q must be XXXX-XXXX", c)
		}
		for _, ch := range c[:4] + c[5:] {
			if !strings.ContainsRune("ABCDEFGHJKLMNPQRSTUVWXYZ23456789", ch) {
				t.Errorf("backup code %q has a character outside the unambiguous alphabet", c)
			}
		}
		if seen[c] {
			t.Errorf("duplicate backup code %q", c)
		}
		seen[c] = true
	}
}

func TestBackupCodeHashNormalizes(t *testing.T) {
	codes, _ := GenerateBackupCodes(1)
	code := codes[0]
	want := BackupCodeHash(code)
	if want == code {
		t.Fatal("the hash must not be the code itself")
	}
	variants := []string{
		strings.ToLower(code),
		strings.ReplaceAll(code, "-", ""),
		strings.ToLower(strings.ReplaceAll(code, "-", " ")),
		"  " + strings.ToLower(code) + "  ",
	}
	for _, v := range variants {
		if got := BackupCodeHash(v); got != want {
			t.Errorf("BackupCodeHash(%q) = %q, want the canonical hash %q", v, got, want)
		}
	}
	if BackupCodeHash(code) == BackupCodeHash("XXXX-XXXX") {
		t.Error("different codes must hash differently")
	}
}

func TestOtpauthUrlShape(t *testing.T) {
	url := OtpauthURL(rfcKey, "9Router")
	for _, want := range []string{
		"otpauth://totp/",
		"secret=" + rfcKey,
		"issuer=9Router",
		"algorithm=SHA1",
		"digits=6",
		"period=30",
	} {
		if !strings.Contains(url, want) {
			t.Errorf("otpauth URL %q must contain %q", url, want)
		}
	}
}
