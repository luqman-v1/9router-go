package translator

import (
	"9router/proxy/internal/providers"
	"9router/proxy/internal/thinking"
	json "encoding/json/v2"
	"strings"
)

// ─── Helpers ───

// extractContentString extracts a string from OpenAI message content (string or array).
func extractContentString(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var parts []string
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if text, ok := m["text"].(string); ok && text != "" {
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, " ")
	default:
		return ""
	}
}

// convertContentToGeminiParts converts OpenAI message content to Gemini parts.
func convertContentToGeminiParts(content any) []GeminiPart {
	switch v := content.(type) {
	case string:
		if v == "" {
			return nil
		}
		return []GeminiPart{{Text: v}}
	case []any:
		var parts []GeminiPart
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if text, ok := m["text"].(string); ok && text != "" {
					parts = append(parts, GeminiPart{Text: text})
				}
				if img, ok := m["image_url"].(map[string]any); ok {
					if url, ok := img["url"].(string); ok {
						if strings.HasPrefix(url, "data:") {
							// Parse data URL: data:mimeType;base64,data
							if semi := strings.Index(url, ";"); semi > 5 {
								mimeType := url[5:semi]
								if comma := strings.Index(url, ","); comma > 0 {
									data := url[comma+1:]
									// Claude under Antigravity rejects images >5MB base64
									// (OMP max-image-payload-bytes 5242880 in google-antigravity.kdl).
									// Dropping over-budget frames keeps the turn alive.
									if len(data) <= 5242880 {
										parts = append(parts, GeminiPart{
											InlineData: &GeminiInlineData{MimeType: mimeType, Data: data},
										})
									}
								}
							}
						} else if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
							// Antigravity rejects the wildcard (400 "Unsupported
							// mime type: image/*"), so the fallback emits a
							// concrete type inferred from a fixed extension set.
							parts = append(parts, GeminiPart{
								FileData: &GeminiFileData{FileUri: url, MimeType: remoteImageMimeType(url)},
							})
						}
					}
				}
				if audio, ok := m["input_audio"].(map[string]any); ok {
					if data, ok := audio["data"].(string); ok && data != "" {
						format, _ := audio["format"].(string)
						var mimeType string
						switch format {
						case "mp3":
							mimeType = "audio/mpeg"
						case "":
							mimeType = "audio/wav"
						default:
							mimeType = "audio/" + format
						}
						parts = append(parts, GeminiPart{
							InlineData: &GeminiInlineData{MimeType: mimeType, Data: data},
						})
					}
				}
				if audio, ok := m["audio_url"].(map[string]any); ok {
					if url, ok := audio["url"].(string); ok && strings.HasPrefix(url, "data:") {
						if semi := strings.Index(url, ";"); semi > 5 {
							mimeType := url[5:semi]
							if comma := strings.Index(url, ","); comma > 0 {
								data := url[comma+1:]
								parts = append(parts, GeminiPart{
									InlineData: &GeminiInlineData{MimeType: mimeType, Data: data},
								})
							}
						}
					}
				}
				if file, ok := m["file"].(map[string]any); ok {
					if fileData, ok := file["file_data"].(string); ok && strings.HasPrefix(fileData, "data:") {
						if semi := strings.Index(fileData, ";"); semi > 5 {
							mimeType := fileData[5:semi]
							if comma := strings.Index(fileData, ","); comma > 0 {
								data := fileData[comma+1:]
								parts = append(parts, GeminiPart{
									InlineData: &GeminiInlineData{MimeType: mimeType, Data: data},
								})
							}
						}
					}
				}
			}
		}
		return parts
	}
	return nil
}

// geminiToolMediaParts picks the binary blocks out of a tool result so they can
// ride along with the functionResponse. A browser or screenshot tool returns
// binary, and Gemini only lets the model look at bytes that arrive as an
// inlineData part — stringifying the screenshot into the result payload hides
// the very pixels the model was called to read. Text is deliberately left out:
// it already travels inside functionResponse.response.result.
func geminiToolMediaParts(content any) []GeminiPart {
	all := convertContentToGeminiParts(content)
	var media []GeminiPart
	for _, p := range all {
		if p.InlineData != nil || p.FileData != nil {
			media = append(media, p)
		}
	}
	return media
}

// NormalizeGeminiContents merges adjacent same-role messages, strips empty
// parts, and brackets the conversation with user turns — parity with
// open-sse/translator/formats/gemini.js. Gemini rejects a contents array that
// does not start on a user turn, and equally one that ends on a model turn: a
// prefill, a truncated stream, or tool calls the client never answered all
// arrive that way and would 400 without the guards.
func NormalizeGeminiContents(contents []GeminiContent) []GeminiContent {
	return NormalizeGeminiContentsForModel(contents, "")
}

// NormalizeGeminiContentsForModel allows passing model name to conditionally apply Gemini 4 functionResponse ordering.
func NormalizeGeminiContentsForModel(contents []GeminiContent, model string) []GeminiContent {
	isGemini4 := isGemini4Model(model)
	out := make([]GeminiContent, 0, len(contents)+2)
	for _, c := range contents {
		if len(c.Parts) == 0 {
			continue
		}
		var validParts []GeminiPart
		for _, p := range c.Parts {
			if isGeminiPartEmpty(p) {
				continue
			}
			validParts = append(validParts, sanitizeGeminiFunctionResponsePart(p))
		}
		if len(validParts) == 0 {
			continue
		}
		// A roleless item carrying parts is still content: Responses/multi-agent
		// inputs arrive that way and Vertex rejects an empty role. Prior art:
		// maximhq/bifrost fb3d1c192e35eb217b4b97c2dfd5f3a5d7e02517 (#10258).
		role := c.Role
		if strings.TrimSpace(role) == "" {
			role = "user"
		}
		if len(out) > 0 && out[len(out)-1].Role == role {
			merged := append(out[len(out)-1].Parts, validParts...)
			if role == "user" && isGemini4 {
				merged = moveFunctionResponsesLast(merged)
			}
			out[len(out)-1].Parts = merged
		} else {
			parts := validParts
			if role == "user" && isGemini4 {
				parts = moveFunctionResponsesLast(parts)
			}
			out = append(out, GeminiContent{
				Role:  role,
				Parts: parts,
			})
		}
	}
	if len(out) == 0 {
		return out
	}

	if out[0].Role != "user" {
		out = append([]GeminiContent{{
			Role:  "user",
			Parts: []GeminiPart{{Text: "..."}},
		}}, out...)
	}
	if last := out[len(out)-1]; last.Role == "model" {
		out = append(out, GeminiContent{Role: "user", Parts: geminiTerminalUserParts(last.Parts)})
	}
	return out
}

// geminiTerminalUserParts answers a terminal model turn: one functionResponse
// per unanswered functionCall, carrying the call's id so Gemini can match it,
// or a plain nudge when the model was talking rather than calling a tool.
func geminiTerminalUserParts(modelParts []GeminiPart) []GeminiPart {
	var calls []*GeminiFunctionCall
	for _, p := range modelParts {
		if p.FunctionCall != nil {
			calls = append(calls, p.FunctionCall)
		}
	}
	if len(calls) == 0 {
		return []GeminiPart{{Text: "Continue."}}
	}

	responses := make([]GeminiPart, 0, len(calls))
	for _, call := range calls {
		name := call.Name
		if name == "" {
			name = "tool"
		}
		responses = append(responses, GeminiPart{
			FunctionResponse: &GeminiFunctionResp{
				Name:     name,
				ID:       call.ID,
				Response: &GeminiFuncResp{Result: "Continue."},
			},
		})
	}
	return responses
}

// geminiFinishToOpenAI maps a Gemini finishReason to the OpenAI finish_reason
// shared by the non-stream and streaming paths, so the two can never drift.
// The original mapping (MAX_TOKENS -> "length"; SAFETY, RECITATION, BLOCKLIST,
// PROHIBITED_CONTENT -> "content_filter") is parity with toOpenAIFinish(reason,
// "gemini") in open-sse/translator/concerns/finishReason.js. The additional
// reasons (LANGUAGE, SPII, IMAGE_SAFETY, IMAGE_PROHIBITED_CONTENT,
// IMAGE_RECITATION -> "content_filter") are a secondary extension ported from
// maximhq/bifrost geminiFinishReasonToBifrost
// (31c359d59527b2ea6ab20a32972251ba2ef482db); they are not decolua parity.
func geminiFinishToOpenAI(reason string) string {
	switch strings.ToUpper(reason) {
	case "MAX_TOKENS":
		return "length"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT",
		"LANGUAGE", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		return "content_filter"
	default:
		return "stop"
	}
}

// nextToolNameForID resolves the function name a tool result must carry: the
// name of the functionCall it actually answers. Names are queued per
// tool_call_id and consumed in document order, because that id is only unique
// within a single assistant turn — a replayed id would otherwise make an
// earlier turn's result carry a later tool's name. Returns "" when no call for
// the id is known, so the caller can fall back to the id-derived name.
// Parity with decolua/9router #4273 / #4589.
func nextToolNameForID(queued map[string][]string, fallback map[string]string, cursor map[string]int, id, cleanID string) string {
	queue, key := queued[id], id
	if len(queue) == 0 && cleanID != id {
		queue, key = queued[cleanID], cleanID
	}
	if len(queue) > cursor[key] {
		name := queue[cursor[key]]
		cursor[key]++
		return name
	}
	if name := fallback[id]; name != "" {
		return name
	}
	return fallback[cleanID]
}

func isGeminiPartEmpty(p GeminiPart) bool {
	return p.Text == "" &&
		p.Thought == nil &&
		p.ThoughtSignature == "" &&
		p.FunctionCall == nil &&
		p.FunctionResponse == nil &&
		p.InlineData == nil &&
		p.FileData == nil
}

// EnsureOpenAIHydrogenOutputFloor raises a small client max_tokens on the
// OpenAI-compat wire for Gemini 4 Hydrogen models to the per-level output
// floor the native lane already applies. The `gemini` provider is forwarded
// to /v1beta/openai/chat/completions with max_tokens passed through unchanged,
// and Hydrogen's always-on thinking burns a small budget before any output:
// the completion comes back empty with finish_reason=length (~0 TPS) while the
// antigravity lane (tiered backend id + lifted output cap) answers normally.
// Verified live: max_tokens 300 → 3 completion tokens, empty; 65535 → full
// answer. The floor mirrors the native path (thinking.GeminiLevelOutputFloor,
// capped by the model's maxOutput). Returns nil when nothing needs changing so
// untouched bodies keep their byte identity (the prompt cache keys on it).
func EnsureOpenAIHydrogenOutputFloor(body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil
	}
	model, _ := m["model"].(string)
	if !isHydrogenModel(model) {
		return nil
	}
	_, maxOut := providers.GetModelTokenLimits(model)
	level, _ := m["reasoning_effort"].(string)
	floor := thinking.GeminiLevelOutputFloor(level) // unknown/absent level falls back to high
	if maxOut > 0 && maxOut < floor {
		floor = maxOut
	}
	changed := false
	sawField := false
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		// encoding/json/v2 decodes integer JSON numbers as int64, fractional
		// ones as float64 — accept both spellings and emit int64.
		cur, ok := m[key].(float64)
		if !ok {
			if i, isInt := m[key].(int64); isInt {
				cur, ok = float64(i), true
			}
		}
		if ok {
			sawField = true
			if cur < float64(floor) {
				m[key] = int64(floor)
				changed = true
			}
		}
	}
	if !sawField {
		m["max_tokens"] = int64(floor)
		changed = true
	}
	if !changed {
		return nil
	}
	out, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return nil
	}
	return out
}
