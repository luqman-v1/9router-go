package executor

import (
	json "encoding/json/v2"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// ForwardNvidia sanitizes the body NVIDIA NIM accepts before forwarding: the
// client params NIM rejects with 400, the minimax `thinking` object it answers
// 422 for, tool schemas whose numeric constraints arrived as strings, and the
// assistant reasoning alias that makes its deserializer report a duplicate
// field.
// Port of upstream open-sse/translator/concerns/paramSupport.js nvidia rules
// (PR #5247, hardened in decolua@2275bc0d; schema coercion and minimax
// thinking in decolua@4bdec1c8).
func ForwardNvidia(w http.ResponseWriter, req *Request) error {
	if len(req.Body) > 0 {
		req.Body = sanitizeNIMBody(req.Body)
	}
	return ForwardOpenAI(w, req)
}

// nimForceNonEmptyContentModels lists the NIM models that reject an assistant
// message whose content is empty unless the template is told to substitute
// one. Port of upstream transport.quirks.forceNonEmptyContentModels on the
// nvidia registry entry (decolua@1e690018, v0.6.5).
var nimForceNonEmptyContentModels = map[string]struct{}{
	"nvidia/nemotron-3.5-lightning-30b-a3b": {},
}

var nimRejectedParams = []string{
	"client_metadata",
	"prompt_cache_key",
	"service_tier",
	"anthropic_beta",
	"thinking_budget",
	"user_id",
	"custom_field",
}

func sanitizeNIMBody(raw []byte) []byte {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return raw
	}

	modified := false
	for _, key := range nimRejectedParams {
		if _, has := body[key]; has {
			delete(body, key)
			modified = true
		}
	}
	if normalizeNIMReasoning(body) {
		modified = true
	}
	if applyNIMForceNonEmptyContent(body) {
		modified = true
	}
	if dropNIMMinimaxThinking(body) {
		modified = true
	}
	if tools, has := body["tools"]; has && coerceNIMSchemaNumbers(tools) {
		modified = true
	}

	if !modified {
		return raw
	}
	out, err := marshalStable(body)
	if err != nil {
		return raw
	}
	return out
}

func applyNIMForceNonEmptyContent(body map[string]any) bool {
	model, _ := body["model"].(string)
	if _, ok := nimForceNonEmptyContentModels[model]; !ok {
		return false
	}
	kwargs, ok := body["chat_template_kwargs"].(map[string]any)
	if !ok {
		kwargs = map[string]any{}
	}
	kwargs["force_nonempty_content"] = true
	body["chat_template_kwargs"] = kwargs
	return true
}

func normalizeNIMReasoning(body map[string]any) bool {
	msgs, ok := body["messages"].([]any)
	if !ok {
		return false
	}
	modified := false
	for _, item := range msgs {
		msg, ok := item.(map[string]any)
		if !ok || msg == nil {
			continue
		}
		if role, _ := msg["role"].(string); role != "assistant" {
			continue
		}
		aliasVal, hasAlias := msg["reasoning"]
		if !hasAlias {
			continue
		}
		if canonicalVal, hasCanonical := msg["reasoning_content"]; !hasCanonical || canonicalVal == nil || isWhitespaceString(canonicalVal) {
			msg["reasoning_content"] = aliasVal
		}
		delete(msg, "reasoning")
		modified = true
	}
	return modified
}

func isWhitespaceString(val any) bool {
	s, ok := val.(string)
	return ok && strings.TrimSpace(s) == ""
}

func dropNIMMinimaxThinking(body map[string]any) bool {
	model, _ := body["model"].(string)
	if !strings.Contains(strings.ToLower(model), "minimax") {
		return false
	}
	if _, has := body["thinking"]; !has {
		return false
	}
	delete(body, "thinking")
	return true
}

var nimNumericSchemaKeywords = map[string]bool{
	"minimum":       true,
	"maximum":       true,
	"minLength":     true,
	"maxLength":     true,
	"minItems":      true,
	"maxItems":      true,
	"minProperties": true,
	"maxProperties": true,
	"multipleOf":    true,
}

func coerceNIMSchemaNumbers(node any) bool {
	switch v := node.(type) {
	case []any:
		changed := false
		for _, item := range v {
			if coerceNIMSchemaNumbers(item) {
				changed = true
			}
		}
		return changed
	case map[string]any:
		changed := false
		for key, val := range v {
			if s, ok := val.(string); ok && nimNumericSchemaKeywords[key] {
				if n, ok := parseNIMConstraintNumber(s); ok {
					v[key] = n
					changed = true
					continue
				}
			}
			if coerceNIMSchemaNumbers(val) {
				changed = true
			}
		}
		return changed
	}
	return false
}

func parseNIMConstraintNumber(s string) (any, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i, true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return nil, false
	}
	return f, true
}
