package oauth

import "testing"

// plausibleZedToken is the guard against the PKCS#1 v1.5 fallback returning
// random bytes instead of throwing: those can be empty or a few valid UTF-8
// characters, so the decision is "does this look like a token", not "does it
// contain replacement characters". Mirrors upstream decolua/9router 25e67940.
func TestPlausibleZedToken(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty random bytes", "", false},
		{"short garbage", "k7#Q", false},
		{"fifteen printable chars", "fifteen-chars!!", false},
		{"sixteen UTF-16 units with non-ascii", "sixteen chars éé", false},
		{"valid length with binary byte", "abc\x00defghijklmnop", false},
		{"real shaped token", "zed-access-token-0123456789abcdef", true},
		{"token with trailing newline", "zed-access-token-0123456789\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := plausibleZedToken(tc.in); got != tc.want {
				t.Fatalf("plausibleZedToken(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}
