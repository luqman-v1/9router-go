package executor

import (
	json "encoding/json/v2"
	"strings"
)

func isComposerModel(model string) bool {
	parts := strings.Split(model, "/")
	id := strings.ToLower(parts[len(parts)-1])
	return strings.HasPrefix(id, "composer")
}

const composerThinkClose = "</think>"

func thinkClosePrefixTail(s string) string {
	tag := composerThinkClose
	for n := len(tag) - 1; n >= 1; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return s[len(s)-n:]
		}
	}
	return ""
}

// visibleComposerContentFromThinking extracts visible response content appearing
// after the last  closing tag in a single thinking block (upstream #1310 parity).
func visibleComposerContentFromThinking(thinking string) string {
	if thinking == "" {
		return ""
	}
	idx := strings.LastIndex(thinking, composerThinkClose)
	if idx < 0 {
		return ""
	}
	return strings.TrimLeft(thinking[idx+len(composerThinkClose):], " \t\r\n")
}

type composerThinkingDecoder struct {
	pending string // carried tail: either a partial  tag (<=7 chars) or, once visible, trailing partial-tag bytes
	seenTag bool   // whether a  closing tag has been observed
}

func (d *composerThinkingDecoder) extractVisible(thinking string) string {
	s := d.pending + thinking
	d.pending = ""
	tag := composerThinkClose
	idx := strings.LastIndex(s, tag)
	if idx < 0 {
		if d.seenTag {
			// already visible: everything is visible, but a trailing partial
			// closing tag must be carried to the next chunk, not emitted.
			d.pending = thinkClosePrefixTail(s)
			return s[:len(s)-len(d.pending)]
		}
		// still in private reasoning: carry only a possible partial tag tail.
		d.pending = thinkClosePrefixTail(s)
		return ""
	}
	d.seenTag = true
	after := s[idx+len(tag):]
	d.pending = thinkClosePrefixTail(after)
	return after[:len(after)-len(d.pending)]
}

func (d *composerThinkingDecoder) Process(payload []byte) []byte {
	var chunk map[string]any
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return payload
	}
	model, _ := chunk["model"].(string)
	if !isComposerModel(model) {
		return payload
	}
	choices, _ := chunk["choices"].([]any)
	changed := false
	for _, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}
		delta, ok := choice["delta"].(map[string]any)
		if !ok {
			continue
		}
		rawThinking, _ := delta["thinking"].(string)
		if rawThinking == "" {
			if rc, ok := delta["reasoning_content"].(string); ok {
				rawThinking = rc
			}
		}
		if rawThinking == "" && !d.seenTag && d.pending == "" {
			continue
		}
		visible := d.extractVisible(rawThinking)
		if visible == "" {
			continue
		}
		existingContent, _ := delta["content"].(string)
		delta["content"] = existingContent + visible
		changed = true
	}
	if !changed {
		return payload
	}
	out, err := json.Marshal(chunk)
	if err != nil {
		return payload
	}
	return out
}
