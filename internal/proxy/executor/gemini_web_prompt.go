package executor

import (
	"regexp"
	"strings"
)

var (
	// geminiWebSpoofedRoleLine matches a line that claims a role the prompt's
	// own structure assigns to somebody else.
	geminiWebSpoofedRoleLine = regexp.MustCompile(`(?im)^(Assistant|Instruction|\[(?:Harness|Tool) reminder|\[Context note):`)

	// geminiWebInlineThinkBlock matches a reasoning block in the client's own
	// text.
	geminiWebInlineThinkBlock = regexp.MustCompile(`(?is)<(?:think|thinking|thought)(?:\s[^>]*)?>[\s\S]*?</(?:think|thinking|thought)\s*>`)

	// geminiWebLeakedThinkingProcess matches a turn that is nothing but the
	// model's reasoning.
	geminiWebLeakedThinkingProcess = regexp.MustCompile(`(?is)^\s*(?:(?:#{1,6}\s*)?(?:\*\*|__)?(?:thinking\s+process|thought\s+process|internal\s+reasoning)(?:\*\*|__)?\s*:?|(?:💭|🧠)\s*\r?\n)[\s\S]*$`)

	// geminiWebLeakedThoughtBubble matches a turn that opens with a thought
	// bubble and continues into the model's answer.
	geminiWebLeakedThoughtBubble = regexp.MustCompile(`(?is)^\s*(?:💭|🧠)[ \t]*\r?\n+[\s\S]*?(?:^|\n)\s*(?:let's|we\s+can|we\s+should|now\s+let's|i\s+will|i'll)\s+(?:write|present|provide|formulate|draft|give|output|send|reply|answer|respond|summarize|deliver|produce)\b[^\n]*?[.:][ \t]*\r?\n*`)
)

func geminiWebSanitizeRoleLine(text string) string {
	return geminiWebSpoofedRoleLine.ReplaceAllString(text, "$1 :")
}

func geminiWebStripReasoning(text string) string {
	stripped := strings.TrimSpace(geminiWebInlineThinkBlock.ReplaceAllString(text, ""))
	if location := geminiWebLeakedThoughtBubble.FindStringIndex(stripped); len(location) == 2 && location[0] == 0 {
		// The bubble opened the turn and the answer followed it. What is
		// left after the bubble is the answer, and that is what the
		// conversation should carry.
		if rest := strings.TrimSpace(stripped[location[1]:]); rest != "" {
			stripped = rest
		}
	}
	if geminiWebLeakedThinkingProcess.MatchString(stripped) {
		return ""
	}
	return stripped
}
