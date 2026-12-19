package translator

import (
	"regexp"
	"strings"
)

// liftMidArraySystemTurns moves system turns that sit anywhere past the head
// into the top-level system field, and reports whether it changed anything.
//
// Anthropic reads a system turn, wherever it appears, as a directive it must be
// able to place: "role 'system' must precede an 'assistant' message or end the
// array; the directive-only form (content: [] with output_config) is accepted
// at any position." A harness that injects a reminder mid-history therefore
// fails the whole request, and the turn stays in history so every later turn
// fails too. Folding the text into the system field keeps the words and the
// conversation.
//
// The directive form is left untouched — the API already places it. A turn with
// nothing to say is dropped rather than moved.
//
// The text is folded into the adjacent user turn (the previous one, else the
// next) rather than the system field: Anthropic caches tools → system →
// messages, so growing the system field with every reminder re-bills the whole
// history each turn. An adjacent user turn keeps the earlier prefix byte-stable.
// Only a turn with no neighbouring user turn falls back to the system field.
//
// anthropicLane gates the directive exemption: only Anthropic places a
// directive turn mid-history. Claude Code also stamps output_config on turns
// that carry text, and any other Messages provider rejects those at the
// discriminator ("Expected 'user' | 'assistant' at messages.<n>.role").
func liftMidArraySystemTurns(req map[string]any, messages []any, anthropicLane bool) ([]any, bool) {
	var kept []any
	var moved, pending []string
	changed := false
	for i, mRaw := range messages {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			kept = append(kept, mRaw)
			continue
		}
		role, _ := msg["role"].(string)
		if role != "system" || i == 0 {
			if len(pending) > 0 {
				if role == "user" {
					appendClaudeUserText(msg, pending)
				} else {
					moved = append(moved, pending...)
				}
				pending = nil
			}
			kept = append(kept, mRaw)
			continue
		}
		if _, directive := msg["output_config"]; directive && anthropicLane {
			kept = append(kept, mRaw)
			continue
		}
		changed = true
		text := claudePlainText(msg["content"])
		if strings.TrimSpace(text) == "" {
			continue
		}
		if len(kept) > 0 {
			if prev, ok := kept[len(kept)-1].(map[string]any); ok && prev["role"] == "user" {
				appendClaudeUserText(prev, []string{text})
				continue
			}
		}
		pending = append(pending, text)
	}
	// Rare: no user turn after the reminder yet. Attaching it to an earlier
	// user turn would rewrite cached history, so fall back to the system field.
	moved = append(moved, pending...)
	if !changed || len(kept) == 0 {
		return messages, false
	}
	if len(moved) > 0 {
		appendClaudeSystemText(req, strings.Join(moved, "\n\n"))
	}
	return kept, true
}

// midConversationSystemModelRE are the models that accept a mid-history
// role:"system" turn behind the beta (upstream MID_CONVERSATION_SYSTEM_MODEL).
var midConversationSystemModelRE = regexp.MustCompile(`^claude-(opus|fable|sonnet-5-5|haiku-5-5)`)

// shouldUseMidConversationSystem reports whether the body's mid-history system
// turns may stay: newer Claude models accept them behind the
// mid-conversation-system beta, and only when the shape is one Anthropic
// accepts — a top-level system prompt, tools, the model capability, and at
// least one real user turn before the first system message (upstream
// shouldUseMidConversationSystem, decolua/9router 85e9243f).
func shouldUseMidConversationSystem(req map[string]any, model string) bool {
	var hasSystem bool
	switch sys := req["system"].(type) {
	case string:
		hasSystem = strings.TrimSpace(sys) != ""
	case []any:
		hasSystem = len(sys) > 0
	}
	tools, _ := req["tools"].([]any)
	hasTools := len(tools) > 0
	messages, _ := req["messages"].([]any)
	firstSystem := -1
	for i, raw := range messages {
		if msg, ok := raw.(map[string]any); ok {
			if role, _ := msg["role"].(string); role == "system" {
				firstSystem = i
				break
			}
		}
	}
	if firstSystem <= 0 {
		return false
	}
	for _, raw := range messages[:firstSystem] {
		if msg, ok := raw.(map[string]any); ok {
			if role, _ := msg["role"].(string); role == "user" {
				return hasSystem && hasTools && midConversationSystemModelRE.MatchString(strings.ToLower(model))
			}
		}
	}
	return false
}

// appendClaudeUserText appends system-reminder text blocks to a user turn. They
// go after existing blocks so any tool_result blocks stay first, as the API
// requires.
func appendClaudeUserText(msg map[string]any, texts []string) {
	var blocks []any
	switch c := msg["content"].(type) {
	case string:
		if c != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": c})
		}
	case []any:
		blocks = c
	case map[string]any:
		// A bare block object: normalizeMessageContent wraps it into an array
		// further down, so wrap it here too rather than dropping its text.
		blocks = []any{c}
	}
	for _, t := range texts {
		blocks = append(blocks, map[string]any{"type": "text", "text": "<system-reminder>\n" + t + "\n</system-reminder>"})
	}
	msg["content"] = blocks
}

// claudePlainText joins the text carried by a message's content, which is a
// string or an array of blocks.
func claudePlainText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, bRaw := range c {
			block, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := block["type"].(string); t != "text" {
				continue
			}
			if text, ok := block["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

// appendClaudeSystemText adds text to the top-level system field whatever shape
// the client sent it in: absent, a string, or a block array.
func appendClaudeSystemText(req map[string]any, text string) {
	switch system := req["system"].(type) {
	case nil:
		req["system"] = text
	case string:
		if strings.TrimSpace(system) == "" {
			req["system"] = text
			return
		}
		req["system"] = system + "\n\n" + text
	case []any:
		req["system"] = append(system, map[string]any{"type": "text", "text": text})
	default:
		req["system"] = text
	}
}
