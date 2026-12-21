package proxy

import (
	"bytes"
)

func ssePayloadIsDone(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		return true
	}
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return false
	}
	payload := bytes.TrimSpace(trimmed[len("data:"):])
	return bytes.Equal(payload, []byte("[DONE]"))
}

// sseHasTerminalToken reports whether bytes carry a non-null, non-empty
// terminal token: a real finish_reason, a Claude stop_reason, or message_stop.
// Explicit null and the empty string do not count: CodeBuddy streams pad every
// per-choice frame with `"finish_reason": ""`, and treating that as terminal
// disarmed the injector, leaving a strict client an out-of-schema "".
func sseHasTerminalToken(p []byte) bool {
	if bytes.Contains(p, []byte(`"message_stop"`)) {
		return true
	}
	if sseHasResponsesTerminal(p) {
		return true
	}
	return sseHasTerminalValue(p, `"stop_reason"`) || sseHasTerminalValue(p, `"finish_reason"`)
}

// SSEPayloadHasTerminalToken is sseHasTerminalToken for callers outside this
// package: the chat passthrough relay tracks the same per-payload terminal
// state sseCopier does (issue #2914).
func SSEPayloadHasTerminalToken(p []byte) bool {
	return sseHasTerminalToken(p)
}

// sseHasTerminalValue reports whether key appears with a value that is
// neither null nor the empty string.
func sseHasTerminalValue(p []byte, key string) bool {
	needle := []byte(key + ":")
	for len(p) > 0 {
		idx := bytes.Index(p, needle)
		if idx < 0 {
			return false
		}
		rest := p[idx+len(needle):]
		for len(rest) > 0 && (rest[0] == ' ' || rest[0] == '	') {
			rest = rest[1:]
		}
		// A value split across a read boundary reads as not-a-terminal here;
		// observe's joined tail window resolves it.
		if len(rest) >= 2 && rest[0] != 'n' && rest[1] != '"' {
			return true
		}
		p = rest
	}
	return false
}

// sseHasResponsesTerminal reports a Responses API turn-end event (#1073).
func sseHasResponsesTerminal(p []byte) bool {
	return bytes.Contains(p, []byte(`"type":"response.completed"`)) ||
		bytes.Contains(p, []byte(`"type":"response.done"`)) ||
		bytes.Contains(p, []byte(`"type":"response.incomplete"`))
}

// sseCarriesToolCall reports a delta with a tool_calls array that is not empty.
// The needle spans the key and its bracket so escaped content quoting the field
// back cannot match; an empty array keeps the turn a plain "stop".
func sseCarriesToolCall(p []byte) bool {
	needle := []byte(`"tool_calls":[`)
	for len(p) > 0 {
		idx := bytes.Index(p, needle)
		if idx < 0 {
			return false
		}
		open := idx + len(needle)
		for len(p) > open && (p[open] == ' ' || p[open] == '	') {
			open++
		}
		if open < len(p) && p[open] != ']' {
			return true
		}
		p = p[idx+len(needle):]
	}
	return false
}

// NormalizeEmptyFinishReason rewrites an empty-string finish_reason/stop_reason
// to null in one relayed data payload (decolua/9router #4640, CodeBuddy). null
// is the OpenAI spelling for "no terminal yet", so the client never sees the
// out-of-schema "" and the terminal injector stays armed.
func NormalizeEmptyFinishReason(p []byte) []byte {
	for _, f := range []string{"finish_reason", "stop_reason"} {
		// index is the next search start: past the key+colon, or past a match
		// already normalized, so "null" is never re-read as a half-empty value.
		index := 0
		for index >= 0 {
			at := bytes.Index(p[index:], []byte(`"`+f+`"`))
			if at < 0 {
				break
			}
			val := index + at + len(f) + 2
			if val >= len(p) || p[val] != ':' {
				index = val
				continue
			}
			val++
			val += skippedSpace(p[val:])
			if val+1 < len(p) && p[val] == '"' && p[val+1] == '"' {
				p = append(append(append([]byte{}, p[:val]...), "null"...), p[val+2:]...)
				index = val + len("null")
			} else {
				index = val
			}
		}
	}
	return p
}

// skippedSpace returns how many ' ' and '	' bytes prefix p.
func skippedSpace(p []byte) int {
	n := 0
	for n < len(p) && (p[n] == ' ' || p[n] == '	') {
		n++
	}
	return n
}
