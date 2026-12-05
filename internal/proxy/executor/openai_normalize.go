package executor

import (
	"strings"

	"9router/proxy/internal/providers"
	"encoding/json/jsontext"
	json "encoding/json/v2"
)

// renameMaxTokensBody moves max_tokens onto max_completion_tokens and drops
// the old key, keeping an explicit client-sent target value. A body without
// max_tokens, or one that does not parse as an object, returns unchanged.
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

// volcengineArkGLM5OutputCeiling is Volcengine Ark's output-token ceiling for
// GLM-5 models. Ark answers HTTP 400 for a GLM-5 request that asks for more
// than this, so a client budget above it is folded down before dispatch.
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

// clampVolcengineArkOutputTokens folds an output budget above the Ark endpoint
// ceiling down to it, for the two model families Ark caps below their
// advertised maxOutput: GLM-5 (4096) and Kimi (32768). A budget at or below the
// ceiling, a request that sets no budget, and every other model are left
// byte-identical. All three output-budget spellings are clamped: max_tokens,
// max_completion_tokens and max_output_tokens.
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

// volcengineArkOutputCeilingFor returns the Ark endpoint output ceiling for a
// model, and whether the model has one at all.
//
// Matching is by family substring, which is what makes a new variant land
// without an edit here: "Kimi-K2.6", "kimi-k2.7-code" and a Doubao id carrying
// the qualifier all match. A model in neither capped family is left alone,
// because Ark's other models accept their advertised maxOutput.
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

// normalizeGroqGPTOSSRequest patches a Groq gpt-oss request so strict JSON
// validation survives the model's Harmony reasoning channel. Groq answers
// 400 json_validate_failed ("Failed to validate JSON") when a structured
// response_format rides next to a raw/unparsed reasoning stream that leaks
// analysis-channel text into the content. Pinning reasoning_format to
// "parsed" moves the chain-of-thought into message.reasoning and leaves the
// JSON payload clean. A client-supplied reasoning_format is respected.
// Non-gpt-oss Groq models and non-JSON requests are left byte-identical.
//
// It also clamps reasoning_effort to Groq's enum for gpt-oss
// (low|medium|high, probed live 2026-11-07: minimal/xhigh/auto/none/max all
// answer 400). Out-of-range levels coming from the unified thinking pass
// (the capability table advertises minimal..xhigh for gpt-oss) are folded to
// the nearest valid level by rank; a valid level or an absent effort is
// left untouched. This clamp runs on every gpt-oss request, not only JSON
// ones, because the 400 is unrelated to response_format.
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

// clampGroqReasoningEffort folds a reasoning_effort outside Groq's
// gpt-oss enum (low|medium|high) to the nearest valid level by rank.
// Ranking follows the unified effort vocabulary (none < minimal < low <
// medium < high < xhigh < max): anything at or below low becomes low,
// anything at or above high becomes high, anything else (auto, unknown,
// non-string) becomes medium. (clamped, true) when the wire value must
// change; a valid level or an absent effort returns ("", false).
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

// isGroqGPTOSSModel reports whether a Groq wire model id is a gpt-oss
// Harmony model (openai/gpt-oss-120b, openai/gpt-oss-20b) whose reasoning
// stream must be parsed for structured outputs to validate.
func isGroqGPTOSSModel(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lower, "gpt-oss")
}
