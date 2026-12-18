package oauth

import (
	"strings"
	"testing"
)

// The device-flow login registers the account's device with the plan
// gateway, so its requests must carry the shipped client's source headers
// (buildCliZCodeSourceHeaders in the ZCode 4.2.1 bundle) instead of Go's
// default http-client identity.
func TestZcodeLoginHeadersMirrorShippedClient(t *testing.T) {
	h := zcodeLoginHeaders()
	wants := map[string]string{
		"User-Agent":          "ZCode/4.2.1",
		"X-ZCode-App-Version": "4.2.1",
		"X-Title":             "Z Code@electron",
		"HTTP-Referer":        "https://zcode.z.ai",
		"X-Release-Channel":   "production",
	}
	for k, want := range wants {
		if got := h[k]; got != want {
			t.Errorf("header %q = %q, want %q", k, got, want)
		}
	}
	if got := h["X-Platform"]; !strings.Contains(got, "-") {
		t.Errorf("X-Platform = %q, want <platform>-<arch>", got)
	}
	if got := h["X-Os-Category"]; got != "linux" && got != "windows" && got != "macos" {
		t.Errorf("X-Os-Category = %q, want a client OS category", got)
	}
}
