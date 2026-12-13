package chat

import "9router/proxy/internal/providers"

// withCodexIdentity stamps the live codex_cli_rs version (npm-resolved by the
// background refresher, never below the bundled constant) onto the codex
// provider's cloned config.
func (h *ChatHandler) withCodexIdentity(provider string, cfg *providers.ProviderConfig) *providers.ProviderConfig {
	if cfg == nil || provider != "codex" {
		return cfg
	}
	ua, ver := providers.CodexIdentityHeaders()
	cloned := *cfg
	cloned.StaticHeaders = make(map[string]string, len(cfg.StaticHeaders)+2)
	for k, v := range cfg.StaticHeaders {
		cloned.StaticHeaders[k] = v
	}
	cloned.StaticHeaders["User-Agent"] = ua
	cloned.StaticHeaders["version"] = ver
	return &cloned
}
