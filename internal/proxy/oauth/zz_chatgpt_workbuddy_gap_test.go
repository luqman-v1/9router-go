package oauth

import "testing"

// ChatGPT (SIWC) refreshes with the issued oaiapp_ client id, the API
// resource and the earliest_refresh_at gate; WorkBuddy rides the
// X-Refresh-Token header on its own gateway. Both are custom refreshers
// (upstream decolua/9router 91c02d64, tokenRefresh/providers.js), so both
// must be registered at package init.
func TestChatGptWorkBuddyRefreshersRegistered(t *testing.T) {
	for _, provider := range []string{"chatgpt", "workbuddy"} {
		if Get(provider) == nil {
			t.Errorf("no refresher registered for %q (upstream 91c02d64 tokenRefresh/providers.js)", provider)
		}
	}
}
