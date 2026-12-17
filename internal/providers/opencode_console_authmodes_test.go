package providers

import (
	"strings"
	"testing"
)

// The OpenCode Console device grant (upstream decolua/9router 3fd1242) makes
// both OpenCode lanes dual-auth: the dashboard must offer a Console sign-in
// beside the API-key form. The assertions use only base-tree symbols, so the
// file doubles as the behavioural red on the pristine base.
func TestOpencodeConsoleAuthModes(t *testing.T) {
	for _, id := range []string{"opencode-go", "opencode-zen"} {
		entry, ok := ProviderRegistry[id]
		if !ok {
			t.Fatalf("%s missing from ProviderRegistry", id)
		}
		if entry.Category != CategoryAPIKey {
			t.Errorf("%s Category = %v, want apikey (Console sign-in is additive)", id, entry.Category)
		}
		var hasOAuth, hasAPIKey bool
		for _, mode := range entry.AuthModes {
			switch mode {
			case "oauth":
				hasOAuth = true
			case "apikey":
				hasAPIKey = true
			}
		}
		if !hasOAuth {
			t.Errorf("%s AuthModes = %v, want an oauth mode for the Console sign-in", id, entry.AuthModes)
		}
		if !hasAPIKey {
			t.Errorf("%s AuthModes = %v, want the apikey mode to stay", id, entry.AuthModes)
		}
		if entry.Notice == nil {
			t.Fatalf("%s Notice missing", id)
		}
		if !strings.Contains(entry.Notice.Text, "OpenCode Console") {
			t.Errorf("%s Notice.Text = %q, want the Console sign-in offer", id, entry.Notice.Text)
		}
	}
}
