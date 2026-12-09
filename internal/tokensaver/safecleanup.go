package tokensaver

import (
	"strings"

	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// Safe deterministic cleanup: whitespace folding + duplicate system-message
// removal, the two lossless techniques of OmniRoute's "lite" mode
// (open-sse/services/compression/lite.ts — collapseWhitespace and
// dedupSystemPrompt). A framework that prepends the same system prompt on
// every turn, or pads every message with blank lines, pays for those bytes on
// every request even though they carry no information the model lacks.
//
// Contract (issue #1594, acceptance criteria):
//   - Folding is fence-aware: a fenced code block (``` or ~~~) passes through
//     byte-identical, so a minified-JSON line or aligned code is never
//     reformatted. OmniRoute's collapseWhitespace is not fence-aware; the
//     stricter guarantee here is the issue's own requirement, not a port.
//   - Later system/developer messages whose normalized text equals an earlier
//     one are dropped; the first stays. Only string content participates, the
//     same guard OmniRoute applies.
//   - Tool results, tool schemas and error outputs are never touched: tool
//     messages are skipped outright and only string message content is folded,
//     so array-shaped tool_result blocks pass through untouched.
//   - The pass is deterministic: the same body folds to the same bytes on
//     every turn, so a provider prompt cache still hits.
//
// Deliberate divergence from OmniRoute, recorded per AGENTS.md §1: whitespace-
// only lines count as blank lines before runs are merged (OmniRoute collapses
// \n{3,} first, so a run of space-only lines escapes its collapse). The
// issue's own wording — "merge consecutive blank lines" — is the contract,
// and strip-then-merge is what those words say.
//
// Nothing changed means the original bytes are returned untouched, so a body
// the earlier savers already finalized keeps its byte identity.

// SafeCleanupDedupKeyRunes is the length of the normalized prefix two system
// messages are compared on, matching OmniRoute's `content.trim().slice(0, 200)`
// key. Two messages agreeing on their first 200 runes are treated as the same
// prompt; frameworks that re-prepend a global system prompt always agree there.
const SafeCleanupDedupKeyRunes = 200

// ApplySafeCleanup folds whitespace and drops duplicate system messages on a
// chat request body and returns (cleaned body, true) when anything changed.
// It walks messages[] (OpenAI Chat and Claude Messages) and input[] (OpenAI
// Responses) — the shapes the other savers walk.
func ApplySafeCleanup(body []byte) ([]byte, bool) {
	var rawMap map[string]jsontext.Value
	if err := json.Unmarshal(body, &rawMap); err != nil || rawMap == nil {
		return body, false
	}
	key := "messages"
	itemsBytes, ok := rawMap[key]
	if !ok {
		key = "input"
		itemsBytes, ok = rawMap[key]
	}
	if !ok || len(itemsBytes) == 0 {
		return body, false
	}
	var items []map[string]any
	if err := json.Unmarshal(itemsBytes, &items); err != nil || len(items) == 0 {
		return body, false
	}

	changed := false
	for _, msg := range items {
		if safeCleanupSkipsMessage(msg) {
			continue
		}
		if s, ok := msg["content"].(string); ok {
			if folded := foldMessageText(s); folded != s {
				msg["content"] = folded
				changed = true
			}
		}
	}
	var dedupChanged bool
	items, dedupChanged = dedupSystemMessages(items)
	if dedupChanged {
		changed = true
	}
	if !changed {
		return body, false
	}

	cleanBytes, err := json.Marshal(items, json.Deterministic(true))
	if err != nil {
		return body, false
	}
	rawMap[key] = jsontext.Value(cleanBytes)

	out, err := json.Marshal(rawMap, json.Deterministic(true))
	if err != nil {
		return body, false
	}
	return out, true
}

// safeCleanupSkipsMessage reports whether a message is out of the pass's
// reach: tool results (and the legacy function role, and the Responses
// function_call_output item) carry output the model was asked for, and a fold
// or drop there is a semantic change, not cleanup.
func safeCleanupSkipsMessage(msg map[string]any) bool {
	switch role, _ := msg["role"].(string); role {
	case "tool", "function":
		return true
	}
	return msg["type"] == "function_call_output"
}

// foldMessageText merges blank-line runs and strips trailing spaces/tabs
// outside fenced code blocks. Inside a fence every line passes verbatim, so
// the block — delimiters included — is byte-identical to the input.
func foldMessageText(s string) string {
	if s == "" {
		return s
	}
	endsNewline := strings.HasSuffix(s, "\n")
	// The final newline is not a line: set it aside so the loop below works
	// purely in whole lines, and append it back at the end. A blank run at the
	// very end collapses like any other run; the final newline itself survives.
	s = strings.TrimSuffix(s, "\n")

	var b strings.Builder
	b.Grow(len(s))
	inFence := false
	lastBlank := false
	first := true
	writeLine := func(line string) {
		if !first {
			b.WriteByte('\n')
		}
		first = false
		b.WriteString(line)
	}
	for _, line := range strings.Split(s, "\n") {
		if inFence {
			writeLine(line)
			if isFenceDelimiter(line) {
				inFence = false
				lastBlank = false
			}
			continue
		}
		if isFenceDelimiter(line) {
			writeLine(line)
			inFence = true
			lastBlank = false
			continue
		}
		trimmed := stripTrailingSpaceTabs(line)
		if trimmed == "" || trimmed == "\r" {
			// A blank line: outside a fence a run of them collapses to one.
			if !lastBlank {
				writeLine("")
				lastBlank = true
			}
			continue
		}
		writeLine(trimmed)
		lastBlank = false
	}
	if endsNewline {
		b.WriteByte('\n')
	}
	return b.String()
}

// isFenceDelimiter reports whether a line opens or closes a fenced code
// block: up to three leading spaces (CommonMark's fence indent), then ```
// or ~~~. A line indented deeper is code content, so a ``` buried past three
// spaces never closes a fence — the fold then skips to the real close, which
// under-folds rather than rewrites code.
func isFenceDelimiter(line string) bool {
	line = strings.TrimRight(line, "\r")
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	rest := line[i:]
	return strings.HasPrefix(rest, "```") || strings.HasPrefix(rest, "~~~")
}

// stripTrailingSpaceTabs removes the trailing run of spaces and tabs from one
// line, keeping a trailing \r (CRLF content keeps its carriage return).
func stripTrailingSpaceTabs(line string) string {
	cut := len(line)
	hadCR := cut > 0 && line[cut-1] == '\r'
	if hadCR {
		cut--
	}
	for cut > 0 && (line[cut-1] == ' ' || line[cut-1] == '\t') {
		cut--
	}
	if hadCR {
		return line[:cut] + "\r"
	}
	return line[:cut]
}

// dedupSystemMessages drops every later system/developer message whose
// normalized text repeats an earlier one's key and returns the surviving
// items. Non-string content and other roles pass untouched; the walk is in
// conversation order, so the same body always loses the same messages.
func dedupSystemMessages(items []map[string]any) ([]map[string]any, bool) {
	seen := make(map[string]struct{})
	kept := items[:0]
	changed := false
	for _, msg := range items {
		role, _ := msg["role"].(string)
		if s, ok := msg["content"].(string); ok && (role == "system" || role == "developer") {
			k := dedupKey(s)
			if _, dup := seen[k]; dup {
				changed = true
				continue
			}
			seen[k] = struct{}{}
		}
		kept = append(kept, msg)
	}
	return kept, changed
}

// dedupKey normalizes a message's text for the seen-set: trimmed, then cut to
// the first SafeCleanupDedupKeyRunes runes (rune-safe, so a multibyte prompt
// is never split mid-sequence).
func dedupKey(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > SafeCleanupDedupKeyRunes {
		return string(runes[:SafeCleanupDedupKeyRunes])
	}
	return s
}
