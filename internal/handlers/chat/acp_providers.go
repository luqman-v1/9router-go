package chat

// isACPProvider reports whether a provider is served by spawning a CLI over
// the Agent Client Protocol rather than by an HTTP call.
//
// Such a provider resolves its own credentials: agy-acp from a referenced
// antigravity connection or copied tokens, opencode-acp from the OpenCode
// CLI's own signed-in session. A blank API key on the connection is therefore
// valid, and the chat layer must not refuse the request for one.
func isACPProvider(provider string) bool {
	switch provider {
	case "agy-acp", "opencode-acp":
		return true
	default:
		return false
	}
}
