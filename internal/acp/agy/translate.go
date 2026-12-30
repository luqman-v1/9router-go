package agy

import (
	"strings"

	"9router/proxy/internal/acp"
)

const gatewayPreamble = `[9router gateway instruction]
Answer the request below directly and completely in THIS turn. Do not reply
with a status note such as "checking model and configuration in the
background" and do not defer the answer to a later message. Any progress
notice must be followed in the same turn by the actual answer, or by a tool
call whose result you will use to produce the answer. If you cannot answer,
end the turn with a short error explanation.
`

// BuildPrompt folds an OpenAI message history into one ACP prompt using the
// labelled format proven by upstream devin-cli.js. Tool calls and results are
// rendered explicitly so agy treats a returned result as data, not as a
// fresh instruction or prompt injection.
func BuildPrompt(req *ChatRequest) []PromptBlock {
	return acp.BuildPrompt(req, gatewayPreamble)
}

func isDeferredStatus(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" || len(t) > 300 || strings.Contains(t, "\n") {
		return false
	}
	// agy's own status (English) or the model's translated status (Indonesian
	// "di latar belakang") both count. Require a check/model/config word plus
	// a background phrase so ordinary prose that mentions "model" is safe.
	hasCheck := strings.Contains(t, "checking") || strings.Contains(t, "check ") ||
		strings.Contains(t, "model") || strings.Contains(t, "configur") ||
		strings.Contains(t, "konfigurasi")
	hasBackground := strings.Contains(t, "background") || strings.Contains(t, "latar belakang")
	return hasCheck && hasBackground
}

func isAgentDiagnostic(text string) bool {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "⚠") {
		return false
	}
	for _, marker := range []string{
		"failed to construct executor",
		"plan model not specified",
		"needs sign-in", "needs sign in", "needs setup",
		"quota", "rate limit", "rate_limit",
		"unauthorized", "invalid_grant", "authentication",
		"permission denied", "403",
		// Google's permanent account ban. agy reports it as a "⚠" line
		// followed by end_turn, so without this marker it was billed as
		// model output and the failover loop never advanced past the
		// banned account (live capture 2026-12-03, agy 1.5.23).
		"disabled in this account", "violation of terms of service",
		"not have a valid license",
	} {
		if strings.Contains(strings.ToLower(t), marker) {
			return true
		}
	}
	return false
}

func isAgentDiagnosticPrefix(buf string) bool {
	t := strings.TrimSpace(buf)
	if t == "" {
		return true
	}
	if !strings.HasPrefix(t, "⚠") {
		return strings.HasPrefix("⚠", t)
	}
	// A banner is a single short line; long or multi-line text is content.
	if len(t) > 512 || strings.Contains(strings.Trim(buf, " \t\r\n"), "\n") {
		return false
	}
	return true
}
