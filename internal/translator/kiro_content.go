package translator

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// and tool-result blocks.
func kiroUserContent(msg map[string]any) (string, []any, []any) {
	var textParts []string
	var images, toolResults []any

	appendToolResult := func(id string, isErr bool, content string) {
		if id == "" {
			return
		}
		status := "success"
		if isErr {
			status = "error"
		}
		toolResults = append(toolResults, map[string]any{
			"toolUseId": id,
			"status":    status,
			"content":   []any{map[string]any{"text": content}},
		})
	}

	switch content := msg["content"].(type) {
	case string:
		if msg["tool_call_id"] != nil {
			isErr, _ := msg["is_error"].(bool)
			appendToolResult(fmt.Sprint(msg["tool_call_id"]), isErr, content)
			return "", images, toolResults
		}
		return content, images, toolResults
	case []any:
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch blockType, _ := block["type"].(string); blockType {
			case "text":
				if s, ok := block["text"].(string); ok {
					textParts = append(textParts, s)
				}
			case "image_url":
				url := ""
				if iu, ok := block["image_url"].(map[string]any); ok {
					url, _ = iu["url"].(string)
				}
				if img := kiroImageFromDataURI(url); img != nil {
					images = append(images, img)
				} else if url != "" {
					textParts = append(textParts, "[Image: "+url+"]")
				}
			case "image":
				// Claude shape: source.type=base64, source.media_type, source.data
				src, ok := block["source"].(map[string]any)
				if !ok {
					continue
				}
				if t, _ := src["type"].(string); t != "base64" {
					continue
				}
				data, _ := src["data"].(string)
				media := "image/png"
				if mt, ok := src["media_type"].(string); ok && mt != "" {
					media = mt
				}
				if data != "" {
					images = append(images, kiroImageBlock(media, data))
				}
			case "tool_result":
				text := ""
				switch inner := block["content"].(type) {
				case string:
					text = inner
				case []any:
					var b strings.Builder
					for _, ir := range inner {
						if m, ok := ir.(map[string]any); ok {
							if s, ok := m["text"].(string); ok {
								b.WriteString(s)
							}
						}
					}
					text = b.String()
				}
				isErr, _ := block["is_error"].(bool)
				id, _ := block["tool_use_id"].(string)
				appendToolResult(id, isErr, text)
			}
		}
	}
	return strings.Join(textParts, "\n"), images, toolResults
}

func kiroAssistantText(msg map[string]any) string {
	switch content := msg["content"].(type) {
	case string:
		return strings.TrimSpace(content)
	case []any:
		var parts []string
		for _, raw := range content {
			if block, ok := raw.(map[string]any); ok {
				if t, _ := block["type"].(string); t == "text" {
					if s, ok := block["text"].(string); ok {
						parts = append(parts, s)
					}
				}
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	}
	return ""
}

// kiroAssistantToolUses normalizes OpenAI tool_calls (and Claude tool_use
// blocks) into Kiro toolUses.
func kiroAssistantToolUses(msg map[string]any) []any {
	var out []any
	add := func(id, name string, input any) {
		if name == "" {
			return
		}
		if id == "" {
			id = newKiroUUID()
		}
		if input == nil {
			input = map[string]any{}
		}
		out = append(out, map[string]any{
			"toolUseId": id,
			"name":      name,
			"input":     input,
		})
	}

	if raw, ok := msg["tool_calls"].([]any); ok {
		for _, item := range raw {
			tc, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := tc["id"].(string)
			fn, ok := tc["function"].(map[string]any)
			if !ok {
				continue
			}
			name, _ := fn["name"].(string)
			add(id, name, kiroParseToolInput(fn["arguments"]))
		}
	}
	if raw, ok := msg["content"].([]any); ok {
		for _, item := range raw {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := block["type"].(string); t != "tool_use" {
				continue
			}
			id, _ := block["id"].(string)
			name, _ := block["name"].(string)
			add(id, name, block["input"])
		}
	}
	return out
}

// kiroParseToolInput decodes a JSON-encoded arguments string, tolerating the
// malformed payloads real clients emit.
func kiroParseToolInput(raw any) any {
	s, ok := raw.(string)
	if !ok {
		if raw == nil {
			return map[string]any{}
		}
		return raw
	}
	var parsed any
	if err := json.Unmarshal([]byte(s), &parsed); err != nil {
		return map[string]any{}
	}
	return parsed
}

func kiroImageFromDataURI(uri string) any {
	if !strings.HasPrefix(uri, "data:") {
		return nil
	}
	rest := strings.TrimPrefix(uri, "data:")
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return nil
	}
	media := rest[:comma]
	if i := strings.IndexByte(media, ';'); i >= 0 {
		media = media[:i]
	}
	if media == "" {
		media = "image/png"
	}
	return kiroImageBlock(media, rest[comma+1:])
}

func kiroImageBlock(mediaType, base64Data string) map[string]any {
	format := mediaType
	if i := strings.IndexByte(format, '/'); i >= 0 {
		format = format[i+1:]
	}
	return map[string]any{
		"format": format,
		"source": map[string]any{"bytes": base64Data},
	}
}

// kiroStampModelIDs backfills modelId on history user turns (Kiro rejects
// turns without it) and drops empty tool contexts.
func kiroStampModelIDs(history []map[string]any, model string) {
	for _, turn := range history {
		uim, ok := turn["userInputMessage"].(map[string]any)
		if !ok {
			continue
		}
		if s, _ := uim["modelId"].(string); s == "" {
			uim["modelId"] = model
		}
		if ctx, ok := uim["userInputMessageContext"].(map[string]any); ok && len(ctx) == 0 {
			delete(uim, "userInputMessageContext")
		}
	}
}

// kiroApplyContentPrefix prepends the system/time context to the current user
// turn, because a top-level systemPrompt is rejected by the gateway.
func kiroApplyContentPrefix(current map[string]any, prefix string) string {
	if prefix == "" {
		if s, ok := current["content"].(string); ok {
			return s
		}
		return ""
	}
	existing, _ := current["content"].(string)
	return prefix + "\n\n" + existing
}

// mergeKiroConsecutiveUsers folds adjacent user turns into one; Kiro requires
// strict user/assistant alternation. Tool results and images are carried over
// so nothing is silently dropped.
func mergeKiroConsecutiveUsers(history []map[string]any) []map[string]any {
	var merged []map[string]any
	for _, turn := range history {
		cur, isUser := turn["userInputMessage"].(map[string]any)
		if !isUser || len(merged) == 0 {
			merged = append(merged, turn)
			continue
		}
		prevUser, prevIsUser := merged[len(merged)-1]["userInputMessage"].(map[string]any)
		if !prevIsUser {
			merged = append(merged, turn)
			continue
		}
		a, _ := prevUser["content"].(string)
		b, _ := cur["content"].(string)
		prevUser["content"] = a + "\n\n" + b

		prevCtx, _ := prevUser["userInputMessageContext"].(map[string]any)
		curCtx, _ := cur["userInputMessageContext"].(map[string]any)
		if curCtx != nil {
			if prevCtx == nil {
				prevUser["userInputMessageContext"] = curCtx
			} else {
				for _, key := range []string{"toolResults", "tools"} {
					extra, _ := curCtx[key].([]any)
					if len(extra) == 0 {
						continue
					}
					existing, _ := prevCtx[key].([]any)
					prevCtx[key] = append(existing, extra...)
				}
			}
		}
		curImgs, _ := cur["images"].([]any)
		if len(curImgs) > 0 {
			prevImgs, _ := prevUser["images"].([]any)
			prevUser["images"] = append(prevImgs, curImgs...)
		}
	}
	return merged
}

func newKiroUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[0:4]) + "-" + hex.EncodeToString(b[4:6]) + "-" +
		hex.EncodeToString(b[6:8]) + "-" + hex.EncodeToString(b[8:10]) + "-" +
		hex.EncodeToString(b[10:16])
}

func newKiroConversationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}
