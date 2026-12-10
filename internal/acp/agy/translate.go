package agy

import (
	"encoding/json"
	"fmt"
	"strings"

	"9router/proxy/internal/acp"
)

// The prompt folding, the update parsing and the content types are shared
// with the other CLI-backed ACP provider (internal/acp/opencode); the aliases
// in transport.go expose them under the agy names.

// gatewayPreamble is prepended to every folded prompt. agy 1.5.x sometimes
// answers a turn with a single "checking model/config in background" status
// line and then emits no further chunks, leaving the client waiting forever
// with no answer. The preamble tells the agent to finish the answer in the
// same turn; it is protocol data for this gateway, not a user message.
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

// toolCallText renders the tool calls of an assistant message so the agent
// sees what it asked for before the tool results arrive.
func toolCallText(m ChatMessage) string {
	text := m.Text()
	if m.Role != "assistant" || len(m.ToolCalls) == 0 {
		return text
	}
	var calls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(m.ToolCalls, &calls) != nil {
		return text
	}
	for _, c := range calls {
		text += fmt.Sprintf("\n[Tool call %s id=%s]\n%s\n", c.Function.Name, c.ID, c.Function.Arguments)
	}
	return text
}

// isDeferredStatus reports whether the whole turn is one of agy's "I'll check
// the model/config in the background" status lines. agy 1.5.x emits these as
// ordinary agent_message_chunk text and ends the turn with end_turn, with no
// answer following — the client sees one line and the stream closes. Treat it
// as a stalled turn so the router can surface an error instead of a fake
// empty success (and so failover can try another account).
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

// isAgentDiagnostic reports whether a whole turn's text is one of agy's
// fatal fault banners rather than model output. agy prefixes these with
// "⚠" and ends the turn with end_turn; the marker set is taken from the
// agy binary's own diagnostic strings (1.5.x).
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

// isAgentDiagnosticPrefix reports whether buffered turn-leading text could
// still become a fatal banner. Anything else means real model output has
// started and streaming resumes unbuffered.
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
