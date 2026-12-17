package oauth

import "testing"

// deviceSupported must admit both OpenCode Console providers: one Console
// device grant is shared by OpenCode Go and Zen (upstream decolua/9router
// 3fd1242, src/lib/oauth/providers/opencode-console.js). These assertions use
// only base-tree symbols, so the same file proves the behavioural red on the
// pristine base before the implementation exists.
func TestDeviceSupportedOpencodeConsole(t *testing.T) {
	for _, id := range []string{"opencode-go", "opencode-zen"} {
		if !deviceSupported(id) {
			t.Errorf("deviceSupported(%q) = false, want true", id)
		}
	}
}
