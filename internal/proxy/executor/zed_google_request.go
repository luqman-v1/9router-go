package executor

// Zed's Gemini lane: the provider body nested in the envelope, and the
// aggregation of a Gemini event stream into the single document a
// non-streaming client expects.

import (
	"bytes"
	"fmt"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/translator"
)

// zedAggregateGeminiSSE folds a Gemini event stream into the single document
// a non-streaming client expects.
//
// The text is concatenated across the events, not taken from the last one:
// a thinking model emits the answer first and then a terminal event whose
// part carries no text, so keeping the last event would drop the answer.
func zedAggregateGeminiSSE(raw []byte) []byte {
	var (
		texts    []string
		usage    any
		finish   string
		role     = "model"
		hasParts bool
	)
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(payload) == 0 || string(payload) == "[DONE]" {
			continue
		}
		var chunk struct {
			Candidates []struct {
				Content struct {
					Role  string `json:"role"`
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			UsageMetadata any `json:"usageMetadata"`
		}
		if err := json.Unmarshal(payload, &chunk); err != nil {
			continue
		}
		if chunk.UsageMetadata != nil {
			usage = chunk.UsageMetadata
		}
		for _, c := range chunk.Candidates {
			if c.Content.Role != "" {
				role = c.Content.Role
			}
			if c.FinishReason != "" {
				finish = c.FinishReason
			}
			for _, p := range c.Content.Parts {
				if p.Thought || p.Text == "" {
					continue
				}
				texts = append(texts, p.Text)
				hasParts = true
			}
		}
	}
	if !hasParts {
		return nil
	}
	doc := map[string]any{
		"candidates": []any{
			map[string]any{
				"content": map[string]any{
					"role":  role,
					"parts": []any{map[string]any{"text": strings.Join(texts, "")}},
				},
				"finishReason": finish,
			},
		},
	}
	if usage != nil {
		doc["usageMetadata"] = usage
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil
	}
	return out
}

// zedGoogleProviderRequest builds the Google (Gemini) body nested in the
// envelope. Zed's google provider speaks the Gemini dialect — "contents" with
// "parts", and the generation settings under "generationConfig" — which the
// repository's own OpenAI→Gemini converter already produces. apiKeyID scopes
// the thought-signature lookup; Zed sends no session header of its own.
func zedGoogleProviderRequest(openAIBody []byte, model string, apiKeyID string) (map[string]any, error) {
	converted, err := translator.TranslateOpenAIToGeminiWithSession(openAIBody, "", apiKeyID)
	if err != nil {
		return nil, fmt.Errorf("zed: convert request to gemini: %w", err)
	}
	var body map[string]any
	if err := json.Unmarshal(converted, &body); err != nil {
		return nil, fmt.Errorf("zed: parse gemini provider request: %w", err)
	}
	body["model"] = model
	// Zed streams every completion; a non-streaming client is served from the
	// aggregated stream.
	body["stream"] = true

	// The output budget lives in the generation config, not at the top level.
	config, _ := body["generationConfig"].(map[string]any)
	if config == nil {
		config = map[string]any{}
	}
	if _, ok := config["maxOutputTokens"]; !ok {
		config["maxOutputTokens"] = zedDefaultMaxOutputTokens
	}
	body["generationConfig"] = config
	return body, nil
}
