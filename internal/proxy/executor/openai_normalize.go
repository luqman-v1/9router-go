package executor

import (
	"strings"

	"9router/proxy/internal/providers"
	"encoding/json/jsontext"
	json "encoding/json/v2"
)

func renameMaxTokensBody(body []byte) []byte {
	var m map[string]jsontext.Value
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	raw, ok := m["max_tokens"]
	if !ok {
		return body
	}
	if _, exists := m["max_completion_tokens"]; !exists {
		m["max_completion_tokens"] = raw
	}
	delete(m, "max_tokens")
	out, err := marshalStable(m)
	if err != nil {
		return body
	}
	return out
}

const volcengineArkGLM5OutputCeiling = 4096

// volcengineArkKimiOutputCeiling is Volcengine Ark's output-token ceiling for
// the Kimi family. Mirrors upstream paramSupport.js: the Kimi-K2.7-Code
// catalogue advertises maxOutput 262144, but Ark caps the family at 32768 and
// answers 400 "integer above maximum value, expected <= 32768" for a larger
// budget. clampToModelMaxOutput alone leaves it uncapped precisely because the
// advertised ceiling is far above the endpoint's, so the endpoint cap is
// pinned here and min() with the model ceiling still applies when a variant
// declares something lower.
const volcengineArkKimiOutputCeiling = 32768

func clampVolcengineArkOutputTokens(provider string, body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	model, _ := m["model"].(string)
	ceiling, ok := volcengineArkOutputCeilingFor(model)
	if !ok {
		return body
	}
	// The endpoint ceiling, further bounded by the model's declared maxOutput
	// from the capability registry when that is lower.
	maxOutputCap := ceiling
	if maxOutput := providers.GetCapabilitiesForModel(provider, model).MaxOutput; maxOutput > 0 && maxOutput < maxOutputCap {
		maxOutputCap = maxOutput
	}
	changed := false
	for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		v, ok := m[field]
		if !ok {
			continue
		}
		n, ok := outputBudgetOf(v)
		if !ok || n <= int64(maxOutputCap) {
			continue
		}
		m[field] = maxOutputCap
		changed = true
	}
	if !changed {
		return body
	}
	out, err := marshalStable(m)
	if err != nil {
		return body
	}
	return out
}

func volcengineArkOutputCeilingFor(model string) (int, bool) {
	lower := strings.ToLower(model)
	switch {
	case strings.Contains(lower, "glm-5"):
		return volcengineArkGLM5OutputCeiling, true
	case strings.Contains(lower, "kimi"):
		return volcengineArkKimiOutputCeiling, true
	default:
		return 0, false
	}
}

// DowngradeJsonSchemaToJSONObject downgrades response_format from "json_schema"
// to {"type":"json_object"} for providers like DeepSeek or openai-compatible nodes
// that do not support OpenAI Structured Outputs (upstream decolua/9router PR #5304).
func DowngradeJsonSchemaToJSONObject(body []byte) []byte {
	var m map[string]jsontext.Value
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	rawRF, ok := m["response_format"]
	if !ok || len(rawRF) == 0 {
		return body
	}
	var rf struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(rawRF, &rf); err != nil {
		return body
	}
	if rf.Type != "json_schema" {
		return body
	}
	m["response_format"] = jsontext.Value(`{"type":"json_object"}`)
	if out, err := json.Marshal(m); err == nil {
		return out
	}
	return body
}

func normalizeGroqGPTOSSRequest(body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	model, _ := m["model"].(string)
	if !isGroqGPTOSSModel(model) {
		return body
	}
	changed := false
	if clamped, ok := clampGroqReasoningEffort(m["reasoning_effort"]); ok {
		m["reasoning_effort"] = clamped
		changed = true
	}
	if rf, ok := m["response_format"]; ok {
		if rfMap, ok := rf.(map[string]any); ok {
			if rfType, _ := rfMap["type"].(string); rfType == "json_object" || rfType == "json_schema" {
				if _, exists := m["reasoning_format"]; !exists {
					m["reasoning_format"] = "parsed"
					changed = true
				}
			}
		}
	}
	if !changed {
		return body
	}
	if out, err := marshalStable(m); err == nil {
		return out
	}
	return body
}

func clampGroqReasoningEffort(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		if v == nil {
			return "", false
		}
		return "medium", true
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "low", "medium", "high":
		return "", false
	case "", "none", "minimal", "default":
		return "low", true
	case "xhigh", "max", "ultra":
		return "high", true
	}
	return "medium", true
}

func isGroqGPTOSSModel(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lower, "gpt-oss")
}
