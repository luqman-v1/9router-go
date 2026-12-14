package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/log"
)

// UnwrapAntigravityResponse extracts the inner Gemini response from antigravity envelope.
func UnwrapAntigravityResponse(raw []byte) []byte {
	var envelope struct {
		Response jsontext.Value `json:"response"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		log.Warn("translator", "unmarshal envelope failed", "error", err)
		return raw // passthrough on failure
	}
	if len(envelope.Response) == 0 {
		log.Warn("translator", "empty envelope response")
		return raw // passthrough on failure
	}
	return []byte(envelope.Response)
}

// MoveSystemInstructionToContents folds the systemInstruction of a Gemini
// request body into contents[0] as a user-role turn and clears
// systemInstruction. Returns the rewritten body and true when the change
// was applied; the input bytes are never mutated. When the body carries no
// systemInstruction, or it is already empty, the original bytes and false
// are returned unchanged.
//
// Used by ForwardGemini as a 1-hop fallback retry: the Antigravity backend
// answers a bare 429 RESOURCE_EXHAUSTED (no QUOTA_EXHAUSTED details) when
// it rejects the systemInstruction shape itself, and moving it to
// contents[0] is the upstream fix.
func MoveSystemInstructionToContents(body []byte) ([]byte, bool) {
	// jsontext.Value, not map[string]any: every member the rewrite does not
	// touch keeps its original bytes, so a tool call's thought signature is
	// never re-encoded. The member is looked up under both spellings —
	// systemInstruction, the tag GeminiRequest marshals today, and
	// system_instruction, the spelling the field carried before the rename
	// that older clients and the retry's own tests still send — and whichever
	// the body used is the key the rewrite removes.
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return body, false
	}

	rawSystem := fields["systemInstruction"]
	if snake, ok := fields["system_instruction"]; ok {
		rawSystem = snake
	}
	if !geminiSystemInstructionWorthMoving(rawSystem) {
		return body, false
	}
	var sys GeminiContent
	if err := json.Unmarshal(rawSystem, &sys); err != nil {
		return body, false
	}

	contents := decodeGeminiContents(fields["contents"])
	if encoded, err := json.Marshal(foldGeminiSystemInstruction(sys.Parts, contents), json.Deterministic(true)); err == nil {
		fields["contents"] = jsontext.Value(encoded)
	}
	delete(fields, "systemInstruction")
	delete(fields, "system_instruction")

	out, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return body, false
	}
	return out, true
}

// geminiSystemInstructionWorthMoving reports whether a raw system-instruction
// member carries at least one part, so an absent, null or empty member leaves
// the request alone.
func geminiSystemInstructionWorthMoving(raw jsontext.Value) bool {
	if len(raw) == 0 || raw.Kind() == jsontext.KindNull {
		return false
	}
	var sys GeminiContent
	if err := json.Unmarshal(raw, &sys); err != nil {
		return false
	}
	return len(sys.Parts) > 0
}

// decodeGeminiContents decodes a raw contents member, treating an absent or
// non-array member as no contents.
func decodeGeminiContents(raw jsontext.Value) []GeminiContent {
	if len(raw) == 0 || raw.Kind() != '[' {
		return nil
	}
	var contents []GeminiContent
	if err := json.Unmarshal(raw, &contents); err != nil {
		return nil
	}
	return contents
}

// foldGeminiSystemInstruction prepends sysParts to contents[0] as a user-role
// turn, or creates that turn when contents is empty.
func foldGeminiSystemInstruction(sysParts []GeminiPart, contents []GeminiContent) []GeminiContent {
	if len(contents) == 0 {
		return []GeminiContent{{Role: "user", Parts: sysParts}}
	}
	contents[0] = GeminiContent{
		Role:  "user",
		Parts: append(append([]GeminiPart{}, sysParts...), contents[0].Parts...),
	}
	return contents
}

// IsAntigravityImageModel checks if the model name is an image generation model.
func IsAntigravityImageModel(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "image") || strings.Contains(m, "imagen")
}

// gcd computes greatest common divisor for resolution reduction.
func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// ParseImageConfig extracts the base model name and aspect ratio from model suffixes.
func ParseImageConfig(model string) (cleanModel, aspectRatio string) {
	aspectRatio = "1:1"
	cleanModel = model

	// Look for suffix like -16x9, -4x3, -1x1, -1024x768
	if before, suffix, ok := strings.CutLast(model, "-"); ok && suffix != "" {
		if xIdx := strings.Index(suffix, "x"); xIdx != -1 {
			var w, h int
			if _, err := fmt.Sscanf(suffix, "%dx%d", &w, &h); err == nil && w > 0 && h > 0 {
				cleanModel = before
				if w <= 16 && h <= 16 {
					aspectRatio = fmt.Sprintf("%d:%d", w, h)
				} else {
					d := gcd(w, h)
					aspectRatio = fmt.Sprintf("%d:%d", w/d, h/d)
				}
			}
		}
	}
	return cleanModel, aspectRatio
}

// WrapAntigravityImageRequest builds an Antigravity request envelope for image generation.
// sessionID scopes conversation and trajectory UUIDs per connection or client session.
func WrapAntigravityImageRequest(prompt, base64Input, projectID, cleanModel, aspectRatio string, sessionID ...string) ([]byte, error) {
	parts := []GeminiPart{}
	if base64Input != "" {
		parts = append(parts, GeminiPart{
			InlineData: &GeminiInlineData{
				MimeType: "image/png",
				Data:     base64Input,
			},
		})
	}
	if prompt != "" {
		parts = append(parts, GeminiPart{
			Text: prompt,
		})
	}

	contents := []GeminiContent{
		{
			Role:  "user",
			Parts: parts,
		},
	}

	sess := projectID
	if len(sessionID) > 0 && sessionID[0] != "" {
		sess = sessionID[0]
	}

	genConfig := map[string]any{
		"temperature":     1.0,
		"topP":            0.95,
		"topK":            40,
		"maxOutputTokens": 8192,
		"imageConfig": map[string]string{
			"aspectRatio": aspectRatio,
		},
	}
	// Gemini 4 models reject sampling parameters; the native client never
	// sends them (upstream stripGemini4SamplingParams).
	if isHydrogenModel(cleanModel) {
		for _, k := range antigravitySamplingParams {
			delete(genConfig, k)
		}
	}

	// Image identity: the same native requestId + labels pair the chat lane
	// builds (main's refactored helpers).
	requestID := antigravityBuildRequestID(sess, cleanModel, "image_gen", 1)
	labels, _ := antigravityIdentityForID(requestID, cleanModel)

	reqPayload := map[string]any{
		"contents":         contents,
		"generationConfig": genConfig,
		"sessionId":        sess,
		"labels":           labels,
	}

	reqJSON, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal image request: %w", err)
	}

	wrapper := AntigravityRequest{
		Project:     projectID,
		Model:       cleanModel,
		UserAgent:   "antigravity",
		RequestType: "image_gen",
		RequestID:   requestID,
		Request:     reqJSON,
	}

	return json.Marshal(wrapper)
}

// FormatAntigravityImageResponse converts a Gemini response containing inlineData to OpenAI images response format.
func FormatAntigravityImageResponse(rawGeminiResp []byte, prompt string) ([]byte, error) {
	unwrapped := UnwrapAntigravityResponse(rawGeminiResp)
	var resp GeminiResponse
	if err := json.Unmarshal(unwrapped, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal gemini image response: %w", err)
	}

	var images []map[string]string
	if len(resp.Candidates) > 0 && resp.Candidates[0].Content != nil {
		for _, part := range resp.Candidates[0].Content.Parts {
			if part.InlineData != nil && part.InlineData.Data != "" {
				images = append(images, map[string]string{
					"b64_json": part.InlineData.Data,
				})
			}
		}
	}

	if len(images) == 0 {
		images = append(images, map[string]string{
			"b64_json":       "",
			"revised_prompt": prompt,
		})
	}

	result := map[string]any{
		"created": time.Now().Unix(),
		"data":    images,
	}

	return json.Marshal(result)
}
