package providers

import "strings"

// Command Code Go is the OAuth sign-in for the Command Code CLI: the studio
// issues an API key (user_...) after the browser login, and that key dials the
// CLI's /v1/generate lane with the same model catalogue as the rest of
// Command Code. It is a separate provider from `commandcode` (the /alpha
// envelope) and `commandcode-goat` (the documented Provider API), so it gets
// its own resolution block instead of inheriting either one's assumptions
// (AGENTS.md §3).
//
// The limits are the same enforced ones the /alpha lane advertises:
// /v1/models publishes 384k maxOutput for cmc/*, but the generate endpoint
// rejects params.max_tokens above 200000 (upstream decolua/9router#5268), so
// commandCodeMaxTokens clamps to commandCodeMaxTokensLimit.

// isCommandCodeGoProvider reports whether provider is Command Code Go under
// either its id or its uiAlias.
func isCommandCodeGoProvider(provider string) bool {
	p := strings.ToLower(strings.TrimSpace(provider))
	return p == "commandcode-go" || p == "cmc-go"
}

// commandCodeGoCapabilities resolves the capability block for one model on the
// Command Code Go lane. It shares the /alpha lane's fixed window and thinking
// shape because it is the same upstream product family behind the same CLI
// identity, and only the endpoint differs.
func commandCodeGoCapabilities(model string) Capabilities {
	res := DefaultCapabilities
	res.Reasoning = true
	res.ThinkingFormat = "commandcode"
	res.ThinkingEffortSupported = true
	res.Vision = !isCommandCodeTextOnly(model)
	res.ContextWindow = commandCodeContextWindow
	res.MaxOutput = commandCodeMaxOutput
	return res
}
