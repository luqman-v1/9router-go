package executor

import (
	json "encoding/json/v2"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/proxy"
)

// ForwardNvidia sanitizes the body NVIDIA NIM accepts before forwarding: the
// client params NIM rejects with 400, the minimax `thinking` object it answers
// 422 for, tool schemas whose numeric constraints arrived as strings, and the
// assistant reasoning alias that makes its deserializer report a duplicate
// field.
// Port of upstream open-sse/translator/concerns/paramSupport.js nvidia rules
// (PR #5247, hardened in decolua@2275bc0d; schema coercion and minimax
// thinking in decolua@4bdec1c8).
// nvidiaHeaderClientCache memoizes one derived client per (base client,
// timeout), like minimaxCodeClientCache: a derivation clones the transport
// chain and a clone starts with an empty connection pool, so a per-request
// derivation would throw keep-alive away on every turn. The map is bounded by
// the base clients the chat handler owns.
var nvidiaHeaderClientCache sync.Map

// nvidiaHeaderClient applies the NVIDIA lane's response-header wait to
// req.Client. NIM screens request media before emitting response headers, for
// streaming and buffered requests alike, so the lane's time-to-first-header
// legitimately runs minutes and outlives the shared bound: every vision
// request slower than that died as the router's own 502 while upstream still
// waited on undici's 300s headersTimeout default (#3019). The base client —
// with its proxy, relay and strict-proxy wiring — is never mutated.
func nvidiaHeaderClient(req *Request) *http.Client {
	timeout := constants.ResolveNVIDIAResponseHeaderTimeout()
	key := struct {
		client  *http.Client
		timeout time.Duration
	}{req.Client, timeout}
	if cached, ok := nvidiaHeaderClientCache.Load(key); ok {
		return cached.(*http.Client)
	}
	derived := proxy.WithResponseHeaderTimeout(req.Client, timeout)
	actual, _ := nvidiaHeaderClientCache.LoadOrStore(key, derived)
	return actual.(*http.Client)
}

func ForwardNvidia(w http.ResponseWriter, req *Request) error {
	if len(req.Body) > 0 {
		req.Body = sanitizeNIMBody(req.Body)
	}
	req.Client = nvidiaHeaderClient(req)
	return ForwardOpenAI(w, req)
}

// nimRejectedParams are the top-level params NVIDIA NIM answers 400 for. NIM
// is OpenAI-compatible but not OpenAI: a client (Claude Code, the Codex CLI)
// sends its own metadata, cache key and tier alongside the prompt, and NIM's
// validator rejects every one of them instead of ignoring them.
var nimRejectedParams = []string{
	"client_metadata",
	"prompt_cache_key",
	"service_tier",
	"anthropic_beta",
	"thinking_budget",
	"user_id",
	"custom_field",
}

// sanitizeNIMBody drops the params NIM rejects and normalizes assistant
// reasoning aliases to reasoning_content. A body with nothing to change is
// returned byte for byte, so a clean request pays no re-serialisation.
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

// normalizeNIMReasoning renames an assistant turn's `reasoning` to
// `reasoning_content`, keeping an explicit canonical value when one is set.
// NIM treats the two as aliases of one field, so replaying both makes its
// deserializer fail on a duplicate field.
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

// dropNIMMinimaxThinking removes the `thinking` object from a minimax request.
// NIM answers it with 422 "input rejected by content safety screening" — the
// message blames the content, the cause is the param — while glm and step on
// the same endpoint accept it. This is a param rule scoped to the nvidia
// executor; it never changes which provider a request is routed to.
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

// nimNumericSchemaKeywords are the JSON Schema numeric keywords NIM silently
// rejects when they arrive as strings. It answers 200 with a completely empty
// completion — no content, no tool_calls — rather than a validation error, so
// the client sees a successful turn that said nothing. exclusiveMinimum and
// exclusiveMaximum are deliberately absent: they are booleans in draft-04 and
// numbers in draft-06+, so coercing the boolean would turn it into 0/1.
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

// coerceNIMSchemaNumbers walks a decoded JSON node and restores numeric schema
// constraints that arrived as strings ("maxItems": "12"). Returns true when it
// changed a value, so a body that needs no coercion keeps its original bytes.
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

// parseNIMConstraintNumber parses a numeric constraint that arrived as a
// string. An integral value stays an int64 so the re-encoded body reads "12"
// and not "12.0".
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
