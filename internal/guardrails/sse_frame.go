package guardrails

import (
	"bytes"
	json "encoding/json/v2"
	"strconv"
	"strings"
)

const sseEventSeparator = "\n\n"

func nextSSEEvent(buf []byte) (event, rest []byte, ok bool) {
	normalized := bytes.ReplaceAll(buf, []byte("\r\n"), []byte("\n"))
	idx := bytes.Index(normalized, []byte(sseEventSeparator))
	if idx < 0 {
		return nil, buf, false
	}
	end := idx + len(sseEventSeparator)
	return normalized[:end], normalized[end:], true
}

func sseDataFields(event []byte) (fields [][]byte, ok bool) {
	for _, line := range bytes.Split(bytes.TrimRight(event, "\n"), []byte("\n")) {
		if bytes.HasPrefix(line, []byte(":")) {
			continue // comment / keep-alive
		}
		field, value, found := bytes.Cut(line, []byte(":"))
		if !found || string(field) != "data" {
			continue
		}
		// Per the SSE spec, strip a single optional leading space.
		fields = append(fields, bytes.TrimPrefix(value, []byte(" ")))
	}
	return fields, len(fields) > 0
}

func ssePayload(event []byte) ([]byte, bool) {
	fields, ok := sseDataFields(event)
	if !ok {
		return nil, false
	}
	return bytes.Join(fields, []byte("\n")), true
}

func splitEvent(event []byte) (prefix []byte, fields [][]byte) {
	for _, line := range bytes.Split(bytes.TrimRight(event, "\n"), []byte("\n")) {
		if bytes.HasPrefix(line, []byte(":")) {
			prefix = append(prefix, line...)
			prefix = append(prefix, '\n')
			continue
		}
		field, _, found := bytes.Cut(line, []byte(":"))
		if found && string(field) == "data" {
			fields = append(fields, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" ")))
			continue
		}
		prefix = append(prefix, line...)
		prefix = append(prefix, '\n')
	}
	return prefix, fields
}

func rebuildEvent(prefix []byte, payload []byte) []byte {
	out := bytes.NewBuffer(make([]byte, 0, int64(len(prefix))+int64(len(payload))+16))
	out.Write(prefix)
	out.WriteString("data: ")
	out.Write(payload)
	out.WriteString("\n\n")
	return out.Bytes()
}

func decodePayload(payload []byte) (map[string]any, bool) {
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return nil, false
	}
	return decoded, true
}

var anthropicDeltaKeys = [...]string{"text", "thinking", "partial_json"}

// textSlot is one scannable string field of a frame. key names the lane the
// field belongs to, so a rewrite can put each lane's text back in its own
// field instead of merging every field of a frame into one.
type textSlot struct {
	key  string
	text string
}

func payloadSlots(payload map[string]any) []textSlot {
	var out []textSlot
	for ci, choice := range sliceOf(payload["choices"]) {
		choiceMap, ok := choice.(map[string]any)
		if !ok {
			continue
		}
		delta, ok := choiceMap["delta"].(map[string]any)
		if !ok {
			continue
		}
		prefix := "choices." + strconv.Itoa(ci)
		if text, ok := delta["content"].(string); ok {
			out = append(out, textSlot{prefix + ".content", text})
		}
		for ti, tc := range sliceOf(delta["tool_calls"]) {
			tcMap, ok := tc.(map[string]any)
			if !ok {
				continue
			}
			fn, ok := tcMap["function"].(map[string]any)
			if !ok {
				continue
			}
			if args, ok := fn["arguments"].(string); ok {
				out = append(out, textSlot{prefix + ".tool." + toolCallLane(tcMap, ti) + ".arguments", args})
			}
		}
	}
	if block, ok := payload["content_block"].(map[string]any); ok {
		if text, ok := block["text"].(string); ok {
			out = append(out, textSlot{"content_block.text", text})
		}
	}
	switch d := payload["delta"].(type) {
	case string:
		out = append(out, textSlot{"delta", d})
	case map[string]any:
		for _, k := range anthropicDeltaKeys {
			if text, ok := d[k].(string); ok {
				out = append(out, textSlot{"delta." + k, text})
			}
		}
	}
	if item, ok := payload["item"].(map[string]any); ok {
		if args, ok := item["arguments"].(string); ok {
			out = append(out, textSlot{"item.arguments", args})
		}
	}
	return out
}

func toolCallLane(tc map[string]any, pos int) string {
	if idx, ok := tc["index"].(float64); ok {
		return strconv.Itoa(int(idx))
	}
	return strconv.Itoa(pos)
}

func payloadText(payload map[string]any) []string {
	slots := payloadSlots(payload)
	out := make([]string, len(slots))
	for i, s := range slots {
		out[i] = s.text
	}
	return out
}

func sliceOf(v any) []any {
	s, _ := v.([]any)
	return s
}

func setPayloadText(payload map[string]any, values []string) {
	i := 0
	next := func() string {
		v := ""
		if i < len(values) {
			v = values[i]
		}
		i++
		return v
	}
	for _, choice := range sliceOf(payload["choices"]) {
		choiceMap, ok := choice.(map[string]any)
		if !ok {
			continue
		}
		delta, ok := choiceMap["delta"].(map[string]any)
		if !ok {
			continue
		}
		if _, ok := delta["content"].(string); ok {
			delta["content"] = next()
		}
		for _, tc := range sliceOf(delta["tool_calls"]) {
			tcMap, ok := tc.(map[string]any)
			if !ok {
				continue
			}
			fn, ok := tcMap["function"].(map[string]any)
			if !ok {
				continue
			}
			if _, ok := fn["arguments"].(string); ok {
				fn["arguments"] = next()
			}
		}
	}
	if block, ok := payload["content_block"].(map[string]any); ok {
		if _, ok := block["text"].(string); ok {
			block["text"] = next()
		}
	}
	switch d := payload["delta"].(type) {
	case string:
		payload["delta"] = next()
	case map[string]any:
		for _, k := range anthropicDeltaKeys {
			if _, ok := d[k].(string); ok {
				d[k] = next()
			}
		}
	}
	if item, ok := payload["item"].(map[string]any); ok {
		if _, ok := item["arguments"].(string); ok {
			item["arguments"] = next()
		}
	}
}

func joinText(parts []string) string { return strings.Join(parts, "") }

func decodeOrNil(payload []byte) (map[string]any, bool) {
	decoded, ok := decodePayload(payload)
	return decoded, ok
}

func remap(original, masked string, spans []int) []string {
	prefix := commonPrefixLen(original, masked)
	suffix := commonSuffixLen(original, masked, prefix)
	replacement := masked[prefix : len(masked)-suffix]
	// Everything after the change is identical in both strings, so it maps one
	// to one; only the replaced region has to be redistributed.
	tail := original[len(original)-suffix:]

	out := make([]string, len(spans))
	// The replacement belongs to one frame. A boundary is not a frame: an
	// adjacent pair would both satisfy `pos <= prefix <= end` and emit it twice.
	replacementFrame := -1
	pos := 0
	for i, size := range spans {
		// Clamp: a frame whose text is empty must not advance the cursor past
		// the text, or the slice below runs off the end of the string.
		end := min(pos+max(size, 0), len(original))
		if replacementFrame == -1 && end > prefix {
			replacementFrame = i
		}
		if end < pos {
			end = pos
		}
		var b strings.Builder
		// Text before the change keeps its original place.
		b.WriteString(original[pos:clamp(prefix, pos, end)])
		// The replacement lands whole in the frame the change begins in, so a
		// redacted value is never split across two deltas.
		if i == replacementFrame {
			b.WriteString(replacement)
		}
		// Text after the change is unchanged in both strings, so it maps one
		// to one.
		tailStart := len(original) - suffix
		if end > tailStart {
			from := clamp(pos-tailStart, 0, len(tail))
			b.WriteString(tail[from:clamp(end-tailStart, 0, len(tail))])
		}
		out[i] = b.String()
		pos = end
	}
	// An insertion at the very end starts in no frame; the last frame owns it.
	if replacementFrame == -1 && len(spans) > 0 {
		out[len(spans)-1] += replacement
	}
	return out
}

func clamp(n, lo, hi int) int {
	return min(max(n, lo), hi)
}

func commonPrefixLen(a, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

func commonSuffixLen(a, b string, prefix int) int {
	n := 0
	for prefix+n < min(len(a), len(b)) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return n
}
