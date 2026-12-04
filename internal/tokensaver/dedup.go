package tokensaver

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// Cross-turn tool-output deduplication.
//
// Design source: the content-addressed cross-turn dedup engine OmniRoute
// documents first in its compression stack ("Session-Dedup — drops content
// repeated across turns"); sqz and lean-ctx ship the same shape. An agent
// re-sends its whole history every turn, so a tool result that repeated — a
// re-run build, a polled status, the same file listed twice — is billed again
// on every turn even though the model already has it.
//
// The divergence from OmniRoute is deliberate and recorded here: this pass
// replaces a repeat with a reference instead of dropping it. Message count and
// block shapes must survive the pass (the client, the translator and the
// provider all validate them), and the original stays in the conversation, so
// the reference loses nothing the model cannot reach. No CCR/retrieve endpoint
// is added — the built-in headroom engine refuses CCR for the same reason.
//
// The fold is deterministic: the walk is in conversation order and the history
// is append-only, so the same conversation folds to the same bytes on every
// turn (first occurrence full, later ones the same stub) and a provider prompt
// cache still hits.

const (
	// DedupMinSize is the smallest payload worth replacing with a reference.
	// Below it the reference is not meaningfully smaller than the payload it
	// stands for — the same threshold reasoning as MinCompressSize.
	DedupMinSize = 500

	// DedupMaxPayloadBytes caps the payload this pass will hash. A larger
	// output is neither recorded nor folded: hashing unbounded tool output on
	// every request is real CPU on the 1-vCPU box this gateway targets
	// (AGENTS.md §4.G), and an output that large has already been truncated
	// by RTK before this stage runs.
	DedupMaxPayloadBytes = 1 << 20

	// DedupPreviewChars caps the first-line preview the reference carries, so
	// the stub stays a fraction of the payload it replaces.
	DedupPreviewChars = 60
)

// dedupOrigin records where a payload first appeared, so later repeats can
// point back at it and the stub can say how far back to look.
type dedupOrigin struct {
	index   int
	preview string
}

// dedupPartTypes are the content-block types whose text is eligible. The set
// is the union the other passes accept (compress.go, headroom's
// collectTextLeaves): Chat text parts and Responses input_text parts.
var dedupPartTypes = []string{"text", "input_text"}

// DedupToolOutputs replaces every repeat of an identical tool result with a
// short reference to its first occurrence, in place on the request body.
//
// It walks messages[] (OpenAI Chat), input[] (Responses) and Claude
// tool_result blocks — the three shapes CompressMessagesWithConfig walks —
// and returns (body, false) untouched when nothing repeated. Error results and
// protected-tool results (Read/Grep/Edit/…) are never touched, the same skips
// the RTK path applies.
func DedupToolOutputs(body []byte) ([]byte, bool) {
	var rawMap map[string]jsontext.Value
	if err := json.Unmarshal(body, &rawMap); err != nil || rawMap == nil {
		return body, false
	}
	key := "messages"
	itemsBytes, ok := rawMap["messages"]
	if !ok {
		key = "input"
		itemsBytes, ok = rawMap["input"]
	}
	if !ok || len(itemsBytes) == 0 {
		return body, false
	}
	var items []map[string]any
	if err := json.Unmarshal(itemsBytes, &items); err != nil || len(items) == 0 {
		return body, false
	}

	toolMap, _ := buildToolCallMap(items)
	first := make(map[string]dedupOrigin)
	changed := false
	for i, msg := range items {
		// OpenAI Responses: function_call_output
		if msg["type"] == "function_call_output" {
			name := dedupToolName(msg["name"], msg["call_id"], toolMap)
			if dedupField(msg, "output", name, i, first) {
				changed = true
			}
			continue
		}
		// OpenAI Chat Completions: role == "tool"
		if role, _ := msg["role"].(string); role == "tool" {
			name := dedupToolName(msg["name"], msg["tool_call_id"], toolMap)
			if dedupField(msg, "content", name, i, first) {
				changed = true
			}
			continue
		}
		// Claude tool_result in content array
		contentArr, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, part := range contentArr {
			block, ok := part.(map[string]any)
			if !ok || block["type"] != "tool_result" {
				continue
			}
			name := dedupToolName(block["name"], block["tool_use_id"], toolMap)
			if dedupField(block, "text", name, i, first) {
				changed = true
			}
			if dedupField(block, "content", name, i, first) {
				changed = true
			}
		}
	}
	if !changed {
		return body, false
	}

	dedupedBytes, err := json.Marshal(items, json.Deterministic(true))
	if err != nil {
		return body, false
	}
	rawMap[key] = jsontext.Value(dedupedBytes)

	out, err := json.Marshal(rawMap, json.Deterministic(true))
	if err != nil {
		return body, false
	}
	return out, true
}

// dedupField deduplicates one text-bearing field of a tool-result container:
// the field is either the payload string itself or an array of text blocks.
// The error and protected-tool guards run here, once per container, so every
// shape gets the same skips the RTK path applies.
func dedupField(container map[string]any, field, name string, idx int, first map[string]dedupOrigin) bool {
	if isErrorToolResult(container) || isProtectedTool(name) {
		return false
	}
	if s, ok := container[field].(string); ok {
		return dedupString(container, field, s, idx, first)
	}
	if arr, ok := container[field].([]any); ok {
		return dedupParts(arr, idx, first)
	}
	return false
}

// dedupParts walks the text blocks of an array-shaped payload.
func dedupParts(parts []any, idx int, first map[string]dedupOrigin) bool {
	changed := false
	for _, part := range parts {
		partMap, ok := part.(map[string]any)
		if !ok {
			continue
		}
		t, _ := partMap["type"].(string)
		if !slices.Contains(dedupPartTypes, t) {
			continue
		}
		if s, ok := partMap["text"].(string); ok {
			if dedupString(partMap, "text", s, idx, first) {
				changed = true
			}
		}
	}
	return changed
}

// dedupString folds one payload: the first occurrence of a hash is recorded,
// every later one is replaced when the reference is meaningfully smaller.
func dedupString(container map[string]any, field, s string, idx int, first map[string]dedupOrigin) bool {
	if len(s) < DedupMinSize || len(s) > DedupMaxPayloadBytes {
		return false
	}
	sum := sha256.Sum256([]byte(s))
	h := hex.EncodeToString(sum[:])
	origin, seen := first[h]
	if !seen {
		first[h] = dedupOrigin{index: idx, preview: dedupPreview(s)}
		return false
	}
	stub := dedupStub(len(s), h, idx-origin.index, origin.preview)
	if len(stub) >= len(s)/2 {
		// The reference would cost more than half the payload — a gain too
		// thin to be worth rewriting the body for (the byte-gain discipline
		// the headroom client applies to whole responses).
		return false
	}
	container[field] = stub
	return true
}

// dedupToolName resolves a result's tool name: the name on the result itself,
// or the one recorded for the call id it answers.
func dedupToolName(name, callID any, toolMap map[string]string) string {
	if s, ok := name.(string); ok && s != "" {
		return s
	}
	if s, ok := callID.(string); ok {
		return toolMap[s]
	}
	return ""
}

// dedupPreview keeps the first line of the payload, rune-safe, so a multibyte
// payload is never cut mid-sequence.
func dedupPreview(s string) string {
	line := strings.TrimSpace(s)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	runes := []rune(line)
	if len(runes) > DedupPreviewChars {
		return string(runes[:DedupPreviewChars]) + "…"
	}
	return line
}

// dedupStub builds the reference that replaces a repeated payload.
func dedupStub(size int, hash string, messagesBack int, preview string) string {
	return fmt.Sprintf("[duplicate tool output — identical to the result %d message(s) earlier in this conversation; size %d bytes, sha256 %s; first copy began: %q]",
		messagesBack, size, hash[:12], preview)
}
