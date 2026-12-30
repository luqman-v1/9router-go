package providers

// WorkBuddy (Tencent) gateway endpoints and channel-attribution identity.
// Mirrors upstream decolua/9router 91c02d64 (open-sse/config/workbuddy.js).
// WorkBuddy is a separate product from CodeBuddy CN/Intl: its own host,
// account and catalogue, so nothing here is shared with the codebuddy-*
// entries (§3 strict provider isolation).

const (
	workbuddyBaseURL = "https://www.workbuddy.ai"

	// workbuddyUAVersion is the WorkBuddy desktop build the CLI endpoints
	// expect; the UA, the X-IDE-Version header and the auth routes all
	// carry the same value.
	workbuddyUAVersion = "5.5.6"

	workbuddyUserAgent = "WorkBuddy/" + workbuddyUAVersion

	workbuddyChatURL    = workbuddyBaseURL + "/v2/chat/completions"
	workbuddyStateURL   = workbuddyBaseURL + "/v2/plugin/auth/state"
	workbuddyTokenURL   = workbuddyBaseURL + "/v2/plugin/auth/token"
	workbuddyRefreshURL = workbuddyBaseURL + "/v2/plugin/auth/token/refresh"

	// workbuddyConfigURL serves the account's live model catalogue: the
	// gateway publishes no /models route (upstream
	// src/app/api/providers/[id]/models/route.js).
	workbuddyConfigURL = workbuddyBaseURL + "/v3/config"

	// workbuddyPlatform is the device-flow platform tag the state request
	// carries (upstream WORKBUDDY_PLATFORM).
	workbuddyPlatform = "CLI"
)

// WorkBuddyChatURL is the chat-completions endpoint the workbuddy executor
// dials. Exported for the executor package, which owns the per-request
// attribution headers.
func WorkBuddyChatURL() string { return workbuddyChatURL }

// WorkBuddyStateURL is the device-flow state endpoint the login starts with.
func WorkBuddyStateURL() string { return workbuddyStateURL }

// WorkBuddyTokenURL is the device-flow poll endpoint.
func WorkBuddyTokenURL() string { return workbuddyTokenURL }

// WorkBuddyRefreshURL is the token refresh endpoint.
func WorkBuddyRefreshURL() string { return workbuddyRefreshURL }

// WorkBuddyConfigURL serves the account's live model catalogue.
func WorkBuddyConfigURL() string { return workbuddyConfigURL }

// WorkBuddyPlatform is the device-flow platform tag the state request carries.
func WorkBuddyPlatform() string { return workbuddyPlatform }

// WorkBuddyClientHeaders are the headers every WorkBuddy route carries,
// including the device-flow auth routes (upstream WORKBUDDY_CLIENT_HEADERS).
func WorkBuddyClientHeaders() map[string]string {
	return map[string]string{
		"User-Agent":       workbuddyUserAgent,
		"X-Product":        "SaaS",
		"X-IDE-Type":       "WorkBuddy",
		"X-IDE-Name":       "WorkBuddy",
		"X-IDE-Version":    workbuddyUAVersion,
		"X-Requested-With": "XMLHttpRequest",
		"X-Domain":         "www.workbuddy.ai",
	}
}
