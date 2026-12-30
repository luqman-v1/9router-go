package chat

import (
	"testing"

	"9router/proxy/internal/providers"
)

func TestWithCodexIdentity(t *testing.T) {
	h := &ChatHandler{}
	cfg := &providers.ProviderConfig{StaticHeaders: map[string]string{"User-Agent": "x", "originator": "codex_cli_rs"}}
	tests := []struct {
		name     string
		provider string
		stamped  bool
	}{
		{"codex stamped", "codex", true},
		{"other untouched", "claude", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := h.withCodexIdentity(tt.provider, cfg)
			ua, ver := providers.CodexIdentityHeaders()
			if tt.stamped != (got.StaticHeaders["User-Agent"] == ua && got.StaticHeaders["version"] == ver) {
				t.Fatalf("headers = %v", got.StaticHeaders)
			}
			if cfg.StaticHeaders["User-Agent"] != "x" {
				t.Fatal("input config mutated")
			}
		})
	}
}
