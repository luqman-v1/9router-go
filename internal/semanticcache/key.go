package semanticcache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"

	"9router/proxy/internal/fastjson"
	"9router/proxy/internal/translator"
)

// BuildCacheKey generates a deterministic, collision-resistant cache key
// incorporating tenant/session isolation, model, prompt text, tools, and temperature.
// steer is the request-level provider-routing steer: two requests that differ
// only in it may be served by different providers, so one key would answer a
// client from the provider it excluded. An empty steer adds nothing, keeping
// every pre-steer key byte-identical. namespace segments the key per caller
// (the X-9Router-Cache-Namespace control, #2687); an empty namespace adds
// nothing either, so session scoping is never replaced — only layered on top.
func BuildCacheKey(sessionID string, req *translator.OpenAIRequest, steer []byte, namespace string) string {
	if req == nil {
		return ""
	}

	h := sha256.New()

	// Tenant / session isolation
	if sessionID != "" {
		writeFramed(h, "session", []byte(sessionID))
	}

	// Per-caller namespace: segments the key on top of session scoping.
	if namespace != "" {
		writeFramed(h, "namespace", []byte(namespace))
	}

	// Model
	writeFramed(h, "model", []byte(req.Model))

	// Messages
	for _, m := range req.Messages {
		writeFramed(h, "role", []byte(m.Role))
		// Message-level metadata is part of the conversation: an assistant
		// turn with different reasoning, tool calls, or tool-result id is a
		// different request, and must not be answered with the cached body of
		// its twin.
		if m.ReasoningContent != "" {
			writeFramed(h, "reasoning", []byte(m.ReasoningContent))
		}
		if m.ToolCallID != "" {
			writeFramed(h, "tool_call_id", []byte(m.ToolCallID))
		}
		if len(m.ToolCalls) > 0 {
			if tcb, err := fastjson.Marshal(m.ToolCalls); err == nil {
				writeFramed(h, "tool_calls", tcb)
			}
		}
		switch v := m.Content.(type) {
		case string:
			writeFramed(h, "content", []byte(v))
		case []translator.OpenAIContentBlock:
			for _, block := range v {
				writeContentBlock(h, block.Type, block.Text, imageURLOf(block), fileDataOf(block))
			}
		case []any:
			for _, el := range v {
				bm, ok := el.(map[string]any)
				if !ok {
					continue
				}
				blockType, _ := bm["type"].(string)
				text, _ := bm["text"].(string)
				// Any other payload (image_url, file, input_audio, …) must reach
				// the hash too: two requests that differ only in their image bytes
				// would otherwise share a key and serve each other's responses.
				writeContentBlock(h, blockType, text, nestedString(bm, "image_url", "url"), nestedString(bm, "file", "file_data"))
			}
		}
	}

	// Tools
	if len(req.Tools) > 0 {
		if tb, err := fastjson.Marshal(req.Tools); err == nil {
			h.Write([]byte("tools:"))
			h.Write(tb)
			h.Write([]byte("\n"))
		}
	}
	if req.ToolChoice != nil {
		if tcb, err := fastjson.Marshal(req.ToolChoice); err == nil {
			h.Write([]byte("tool_choice:"))
			h.Write(tcb)
			h.Write([]byte("\n"))
		}
	}

	// Temperature
	if req.Temperature != nil {
		h.Write([]byte(fmt.Sprintf("temp:%.4f\n", *req.Temperature)))
	}
	if req.TopP != nil {
		_, _ = fmt.Fprintf(h, "top_p:%.4f\n", *req.TopP)
	}
	// Stop is the string-or-list OpenAI stop field. Fold its canonical JSON
	// so `stop:"END"` and `stop:["END","STOP"]` are different keys, the same
	// way tools and tool_choice already are.
	if req.Stop != nil {
		if sb, err := fastjson.Marshal(req.Stop); err == nil {
			h.Write([]byte("stop:"))
			h.Write(sb)
			h.Write([]byte("\n"))
		}
	}

	// response_format and n shape the completion like the parameters below do,
	// so a key that omits them serves a stale body: a json_object request must
	// not be answered with the plain-text body cached for its field-less twin.
	// response_format is already raw JSON — write the client's exact bytes so
	// any vendor shape discriminates.
	if len(req.ResponseFormat) > 0 {
		h.Write([]byte("response_format:"))
		h.Write(req.ResponseFormat)
		h.Write([]byte("\n"))
	}
	writeIntParam(h, "n", req.N)

	// Parameters that shape the completion. Any of these can change the answer
	// while leaving the prompt byte-identical, so a key that omits them serves
	// a stale body: a request asking for max_tokens 16 must not be answered with
	// the body produced for max_tokens 4096.
	writeIntParam(h, "max_tokens", req.MaxTokens)
	writeIntParam(h, "max_completion_tokens", req.MaxCompletionTokens)
	if req.ParallelToolCalls != nil {
		h.Write([]byte(fmt.Sprintf("parallel_tool_calls:%t\n", *req.ParallelToolCalls)))
	}
	if req.ReasoningEffort != "" {
		h.Write([]byte("reasoning_effort:"))
		h.Write([]byte(req.ReasoningEffort))
		h.Write([]byte("\n"))
	}

	// Provider-routing steer (see the doc comment): folded in last, only
	// when present, so a steer-less request keeps its historical key.
	if len(steer) > 0 {
		writeFramed(h, "steer", steer)
	}

	return hex.EncodeToString(h.Sum(nil))
}

// writeFramed folds one variable-length segment as label:len:bytes\n. The
// length prefix makes the segment self-delimiting: with bare separators a
// content string containing "\nuser:" hashed to the same stream as a second
// message carrying that role, and one conversation was served another's body.
func writeFramed(h io.Writer, label string, b []byte) {
	// sha256 never errors; the discarded returns are for errcheck.
	_, _ = fmt.Fprintf(h, "%s:%d:", label, len(b))
	_, _ = h.Write(b)
	_, _ = h.Write([]byte("\n"))
}

// writeIntParam folds an optional integer request parameter into the hash. An
// absent parameter is not written at all, so a request that omits the field
// keeps a different key from one that pins it to the same number.
func writeIntParam(h io.Writer, label string, v *int) {
	if v == nil {
		return
	}
	h.Write([]byte(label))
	h.Write([]byte(":"))
	h.Write([]byte(fmt.Sprintf("%d\n", *v)))
}

// writeContentBlock folds one content block into the cache-key hash. Every
// payload the block carries reaches the hash under a type-tagged label, so an
// image or file block is as discriminating as its text — hashing text alone
// makes two multimodal requests that differ only in their image bytes collide.
func writeContentBlock(h io.Writer, blockType, text, imageURL, fileData string) {
	writeFramed(h, "block", []byte(blockType))
	writeFramed(h, "text", []byte(text))
	if blockType != "text" && blockType != "" {
		writeFramed(h, "img", []byte(imageURL))
		writeFramed(h, "file", []byte(fileData))
	}
}

// imageURLOf returns the inline image URL carried by a typed content block, or
// "" when it carries none.
func imageURLOf(block translator.OpenAIContentBlock) string {
	if block.ImageUrl == nil {
		return ""
	}
	return block.ImageUrl.URL
}

// fileDataOf returns the inline file payload carried by a typed content block,
// or "" when it carries none.
func fileDataOf(block translator.OpenAIContentBlock) string {
	if block.File == nil {
		return ""
	}
	return block.File.FileData
}

// nestedString reads obj[key][subkey] as a string, returning "" when either
// level is absent or not a string.
func nestedString(obj map[string]any, key, subkey string) string {
	inner, ok := obj[key].(map[string]any)
	if !ok {
		return ""
	}
	s, _ := inner[subkey].(string)
	return s
}

// ExtractPromptText extracts a normalized text representation of the prompt.
func ExtractPromptText(req *translator.OpenAIRequest) string {
	if req == nil {
		return ""
	}
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Role)
		b.WriteByte(':')
		switch v := m.Content.(type) {
		case string:
			b.WriteString(v)
		case []translator.OpenAIContentBlock:
			for _, block := range v {
				if block.Type == "text" {
					b.WriteString(block.Text)
				}
			}
		case []any:
			for _, el := range v {
				if bm, ok := el.(map[string]any); ok {
					if bm["type"] == "text" {
						if t, ok := bm["text"].(string); ok {
							b.WriteString(t)
						}
					}
				}
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}
