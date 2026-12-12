package translator

import (
	"encoding/json"
	"strings"
)

// Block types the Claude Messages API accepts in a message content array.
const (
	claudeBlockText       = "text"
	claudeBlockThinking   = "thinking"
	claudeBlockToolResult = "tool_result"
	// ContainerUpload references a file uploaded through the Anthropic Files
	// API (upstream #4316); it carries a file_id instead of inline bytes.
	claudeBlockContainerUpload = "container_upload"
)

// knownEmptyBlock reports a block that carries nothing Anthropic will accept.
// The rule is a denylist: only shapes the gateway can prove empty are dropped.
// Anything else — container_upload, an inline-tools block, a type this release
// has never seen — is content, because silently deleting it hides the failure
// from both the caller and the log (design D1/D2).
//
// Text is empty when blank: Anthropic 400s on empty text, and a whitespace-only
// turn carries nothing either.
// Thinking is empty unless it carries a valid Claude signature, so unsigned
// thinking is dropped while valid blank thinking survives.
// A tool_result answers an assistant tool_use, so it keeps its turn alive
// whatever it carries: dropping it would leave the tool_use unanswered and the
// API rejects that pairing. A tool_use is never empty either, whatever its
// input holds.
func knownEmptyBlock(block map[string]any) bool {
	bType, _ := block["type"].(string)
	switch bType {
	case claudeBlockText:
		text, _ := block["text"].(string)
		return strings.TrimSpace(text) == ""
	case claudeBlockThinking:
		sig, _ := block["signature"].(string)
		// A thinking block survives when its signature passes the format
		// check or this gateway saw Anthropic issue it (a new signature
		// format must not drop genuine signed thinking) — upstream
		// decolua/9router f62c8c04.
		return !IsValidClaudeSignature(sig) && !isKnownClaudeSignatureAny(sig)
	}
	return false
}

// isContentfulBlock reports whether one content block keeps its message alive.
func isContentfulBlock(block map[string]any) bool { return !knownEmptyBlock(block) }

// isContentfulContent reports whether a message's `content` holds anything
// worth forwarding. Both wire shapes count: a bare string and a single content
// block object sent in place of the array.
func isContentfulContent(content any) bool {
	switch c := content.(type) {
	case string:
		return strings.TrimSpace(c) != ""
	case []any:
		for _, bRaw := range c {
			if block, ok := bRaw.(map[string]any); ok && isContentfulBlock(block) {
				return true
			}
		}
	case map[string]any:
		return isContentfulBlock(c)
	}
	return false
}

// markLastCacheableBlock puts a 5-minute ephemeral breakpoint on the last
// cache-eligible block of a message and reports whether one was found.
// thinking/redacted_thinking blocks do not accept cache_control.
func markLastCacheableBlock(content []any) bool {
	for i := len(content) - 1; i >= 0; i-- {
		block, ok := content[i].(map[string]any)
		if !ok {
			continue
		}
		if bType, _ := block["type"].(string); bType == claudeBlockThinking || bType == "redacted_thinking" {
			continue
		}
		block["cache_control"] = map[string]any{"type": "ephemeral"}
		return true
	}
	return false
}

// markFinalToolResults caches the tail of the conversation.
//
// A request ends after the head breakpoints (last system block, last tool), so
// its tail — the tool loop's final results, or a user's latest message — sits
// past the last breakpoint and is billed as uncached input. While the 4-marker
// budget has room, a 5m breakpoint on the final user turn writes that tail now
// so the next request reads it instead of paying for it again. A turn that
// already holds a marker is left alone, so re-anchoring stays idempotent.
//
// A typed user tail is normally left alone: it holds one message, and paying
// for that at full price beats writing it at 1.25x. On a long conversation the
// tail is the conversation, though — a session that wakes after the 5m window
// re-bills its whole history at full price on every request that ends in text.
// Past typedTailCacheMinBody the tail earns the breakpoint too.
const typedTailCacheMinBody = 200_000

func markFinalToolResults(req map[string]any, bodyLen int) bool {
	messages, ok := req["messages"].([]any)
	if !ok || len(messages) == 0 {
		return false
	}
	last, ok := messages[len(messages)-1].(map[string]any)
	if !ok {
		return false
	}
	if role, _ := last["role"].(string); role != "user" {
		return false
	}
	content, ok := last["content"].([]any)
	if !ok {
		if bodyLen < typedTailCacheMinBody {
			return false
		}
		text, isText := last["content"].(string)
		if !isText || strings.TrimSpace(text) == "" {
			return false
		}
		content = []any{map[string]any{"type": "text", "text": text}}
		last["content"] = content
	}
	hasResult := false
	for _, bRaw := range content {
		block, ok := bRaw.(map[string]any)
		if !ok {
			continue
		}
		if bType, _ := block["type"].(string); bType == claudeBlockToolResult {
			hasResult = true
		}
		if block["cache_control"] != nil {
			return false
		}
	}
	if !hasResult && bodyLen < typedTailCacheMinBody {
		return false
	}
	if countCacheControlBlocks(req) >= cacheControlMarkerBudget {
		return false
	}
	return markLastCacheableBlock(content)
}

// ToolResultIsError inspects a tool turn or tool_result block/message map and
// reports whether it indicates an error condition.
// Zed Editor and strict Anthropic consumers require `is_error: bool` to be
// explicitly emitted on every tool_result block.
// Returns true when:
// - `is_error` / `isError` boolean is true
// - `status` equals "error" (case-insensitive)
// - content contains an error payload or JSON error structure
func ToolResultIsError(m map[string]any) bool {
	if m == nil {
		return false
	}
	if b, ok := m["is_error"].(bool); ok && b {
		return true
	}
	if b, ok := m["isError"].(bool); ok && b {
		return true
	}
	if s, ok := m["status"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "error") {
		return true
	}

	// Check content/text fields for string error markers or JSON error payloads
	for _, key := range []string{"content", "output", "text"} {
		if raw, ok := m[key]; ok && raw != nil {
			if checkToolContentIsError(raw) {
				return true
			}
		}
	}
	return false
}

func checkToolContentIsError(content any) bool {
	switch v := content.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return false
		}
		// Check JSON error payload
		if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
			var obj map[string]any
			if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
				if b, ok := obj["is_error"].(bool); ok && b {
					return true
				}
				if b, ok := obj["isError"].(bool); ok && b {
					return true
				}
				if s, ok := obj["status"].(string); ok && strings.EqualFold(strings.TrimSpace(s), "error") {
					return true
				}
				if errVal, hasErr := obj["error"]; hasErr && errVal != nil && errVal != false && errVal != "" {
					return true
				}
			}
		}
		// Error string markers
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "error:") ||
			strings.HasPrefix(lower, "exception:") ||
			strings.HasPrefix(lower, "traceback (most recent call last):") {
			return true
		}
	case []any:
		for _, item := range v {
			if im, ok := item.(map[string]any); ok {
				if ToolResultIsError(im) {
					return true
				}
			}
		}
	case map[string]any:
		return ToolResultIsError(v)
	}
	return false
}
