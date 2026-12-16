package chat

import (
	"net/http"
	"strings"
)

// Claude Code's conversation compaction can be served by a different model
// than the rest of the conversation. The client marks the turn
// (x-claude-code-compaction: auto|manual|reactive, request-class compaction)
// and names the model in x-9router-compact-model, sent through
// ANTHROPIC_CUSTOM_HEADERS because that is the only header Claude Code lets an
// operator add. Port of decolua/9router@ad5ba898
// (src/sse/handlers/chat.js getClaudeCompactModel, src/shared/constants/cliTools.js).
const (
	claudeCompactHeader      = "x-9router-compact-model"
	claudeCompactMarker      = "x-claude-code-compaction"
	claudeRequestClassHeader = "x-claude-code-request-class"
	maxClaudeCompactModelLen = 512
)

// ValidClaudeCompactModel is isValidClaudeCompactModel for callers outside the
// package: the settings route refuses an unusable compact model with a 400
// rather than writing a header the router will silently ignore.
func ValidClaudeCompactModel(model string) bool { return isValidClaudeCompactModel(model) }

// claudeCompactModel returns the compact-model override this request carries,
// or "" when the turn must route to its own model. The preference is honored
// only on a turn Claude Code marked as compaction: the header alone, on a
// normal turn, changes nothing.
func claudeCompactModel(r *http.Request) string {
	if r == nil {
		return ""
	}
	model := strings.TrimSpace(r.Header.Get(claudeCompactHeader))
	if !isValidClaudeCompactModel(model) {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get(claudeCompactMarker))) {
	case "auto", "manual", "reactive":
	default:
		return ""
	}
	// A marked turn whose request class names something else (tool, summarize)
	// is not the compaction turn the preference was meant for.
	if class := strings.ToLower(strings.TrimSpace(r.Header.Get(claudeRequestClassHeader))); class != "" && class != "compaction" {
		return ""
	}
	return model
}

// isValidClaudeCompactModel is upstream isValidClaudeCompactModel: printable
// ASCII, no comma (the header rides a header-list value upstream), within the
// length cap, and something other than a bare context marker. Everything else
// is treated as no preference at all rather than as a routing instruction.
func isValidClaudeCompactModel(model string) bool {
	if model == "" || len(model) > maxClaudeCompactModelLen || strings.Contains(model, ",") {
		return false
	}
	for _, r := range model {
		if r < 0x20 || r > 0x7E {
			return false
		}
	}
	bare := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(model), "[1m]"))
	return bare != ""
}
