package executor

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"io"
	"strings"
	"time"
)

// codebuddySSEPatchReader normalizes empty string finish_reason fields (`""`)
// to `null` line-by-line before downstream SSE relays inspect terminal tokens.
// Without this, CodeBuddy's per-chunk `finish_reason: ""` disarms sseCopier's
// terminal injection and leaks non-standard empty finish reasons to clients.
type codebuddySSEPatchReader struct {
	src io.Reader
	buf []byte
	out []byte
	eof bool
	err error
}

func newCodebuddySSEPatchReader(r io.Reader) io.Reader {
	return &codebuddySSEPatchReader{src: r}
}

func (r *codebuddySSEPatchReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.out) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if r.eof {
			return 0, io.EOF
		}
		tmp := make([]byte, 4096)
		n, err := r.src.Read(tmp)
		if n > 0 {
			r.buf = append(r.buf, tmp[:n]...)
			for {
				nl := bytes.IndexByte(r.buf, '\n')
				if nl < 0 {
					break
				}
				line := r.buf[:nl+1]
				r.out = append(r.out, patchCodebuddySSELine(line)...)
				r.buf = r.buf[nl+1:]
			}
		}
		if err != nil {
			if len(r.buf) > 0 {
				r.out = append(r.out, patchCodebuddySSELine(r.buf)...)
				r.buf = nil
			}
			if err == io.EOF {
				r.eof = true
			} else {
				r.err = err
			}
		}
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

func patchCodebuddySSELine(line []byte) []byte {
	trimmed := bytes.TrimLeft(line, " \t")
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return line
	}
	payload := bytes.TrimSpace(trimmed[len("data:"):])
	if len(payload) == 0 || !bytes.Contains(payload, []byte(`"finish_reason"`)) {
		return line
	}
	var chunk map[string]any
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return line
	}
	choices, ok := chunk["choices"].([]any)
	if !ok {
		return line
	}
	modified := false
	for _, cAny := range choices {
		c, ok := cAny.(map[string]any)
		if !ok {
			continue
		}
		if fr, ok := c["finish_reason"].(string); ok && strings.TrimSpace(fr) == "" {
			c["finish_reason"] = nil
			modified = true
		}
	}
	if !modified {
		return line
	}
	marshaled, err := json.Marshal(chunk)
	if err != nil {
		return line
	}
	var term []byte
	switch {
	case bytes.HasSuffix(line, []byte("\r\n")):
		term = []byte("\r\n")
	case bytes.HasSuffix(line, []byte("\n")):
		term = []byte("\n")
	}
	out := make([]byte, 0, len("data: ")+len(marshaled)+len(term))
	out = append(out, []byte("data: ")...)
	out = append(out, marshaled...)
	out = append(out, term...)
	return out
}

// sseToOpenAIJSON re-aggregates OpenAI chat-completions SSE chunks into a
// single chat.completion JSON object. Returns (nil, false) when raw is not
// SSE-shaped (e.g. an upstream error JSON that should pass through).
func sseToOpenAIJSON(raw []byte) ([]byte, bool) {
	var chunks []map[string]any
	var streamErr map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(trimmed[5:])
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if e, ok := chunk["error"]; ok {
			streamErr, _ = e.(map[string]any)
			continue
		}
		chunks = append(chunks, chunk)
	}
	if streamErr != nil {
		b, _ := json.Marshal(map[string]any{"error": streamErr})
		return b, true
	}
	if len(chunks) == 0 {
		return nil, false
	}

	var contentParts, reasoningParts []string
	toolCallIdx := map[int]map[string]any{}
	var toolCalls []map[string]any
	finishReason := "stop"
	var usage any
	var first map[string]any

	for _, chunk := range chunks {
		if first == nil {
			first = chunk
		}
		// usage is read before the choices guard on purpose. An upstream told
		// stream_options.include_usage sends a FINAL chunk carrying usage and an
		// empty choices array; reading usage after the guard skipped exactly
		// that chunk and threw the counts away, so a caller that asked for them
		// still got none. Reading it first also keeps the last write winning,
		// which is the trailing summary chunk when there is one.
		if u, ok := chunk["usage"]; ok {
			usage = u
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		if c, ok := delta["content"].(string); ok && c != "" {
			contentParts = append(contentParts, c)
		}
		// Vendor aliases (`reasoning`, `reasoning_details[]`) count as
		// reasoning too: without this an alias lane's thinking is silently
		// dropped before the empty-content rescue below could keep it.
		if r := reasoningTextFromDeltaMap(delta); r != "" {
			reasoningParts = append(reasoningParts, r)
		}
		// Only a nonempty reason latches: a trailing blank/null frame must not
		// mask the terminal reason an earlier chunk reported (prior art
		// CLIProxyAPI 0b29bf1).
		if fr, ok := choice["finish_reason"].(string); ok && strings.TrimSpace(fr) != "" {
			finishReason = fr
		}
		if tcs, ok := delta["tool_calls"].([]any); ok {
			for _, tcAny := range tcs {
				tc, _ := tcAny.(map[string]any)
				idx, _ := tc["index"].(float64)
				entry, ok := toolCallIdx[int(idx)]
				if !ok {
					entry = map[string]any{
						"id":       "",
						"type":     "function",
						"function": map[string]any{"name": "", "arguments": ""},
					}
					toolCallIdx[int(idx)] = entry
					toolCalls = append(toolCalls, entry)
				}
				if id, ok := tc["id"].(string); ok && id != "" {
					entry["id"] = id
				}
				if fn, ok := tc["function"].(map[string]any); ok {
					fEntry, _ := entry["function"].(map[string]any)
					if n, ok := fn["name"].(string); ok && n != "" {
						if existing, _ := fEntry["name"].(string); existing == "" {
							fEntry["name"] = n
						} else {
							fEntry["name"] = existing + n
						}
					}
					if a, ok := fn["arguments"].(string); ok && a != "" {
						existing, _ := fEntry["arguments"].(string)
						fEntry["arguments"] = existing + a
					}
				}
			}
		}
	}

	msg := map[string]any{"role": "assistant"}
	content := strings.Join(contentParts, "")
	if content == "" {
		if len(toolCalls) > 0 {
			msg["content"] = nil
		} else {
			msg["content"] = ""
		}
	} else {
		msg["content"] = content
	}
	var validToolCalls []map[string]any
	for _, tc := range toolCalls {
		if fn, ok := tc["function"].(map[string]any); ok {
			if n, ok := fn["name"].(string); ok && strings.TrimSpace(n) != "" {
				validToolCalls = append(validToolCalls, tc)
			}
		}
	}
	if len(validToolCalls) > 0 {
		msg["tool_calls"] = validToolCalls
	}
	if len(reasoningParts) > 0 {
		msg["reasoning_content"] = strings.Join(reasoningParts, "")
	}

	result := map[string]any{
		"id":      first["id"],
		"object":  "chat.completion",
		"created": first["created"],
		"model":   first["model"],
		"choices": []map[string]any{{
			"index":         0,
			"message":       msg,
			"finish_reason": finishReason,
		}},
	}
	if usage != nil {
		result["usage"] = usage
	}
	if result["id"] == nil {
		result["id"] = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	if result["created"] == nil {
		result["created"] = time.Now().Unix()
	}
	if result["model"] == nil {
		result["model"] = ""
	}
	b, err := json.Marshal(result)
	if err != nil {
		return nil, false
	}
	return b, true
}
