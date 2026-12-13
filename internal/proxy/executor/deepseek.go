package executor

import (
	"bytes"
	"encoding/json"
)

// unsupportedToolChoiceMarkers identify an upstream refusal caused solely by
// a forced/hosted tool_choice pin. The check is deliberately narrow and
// status-gated by callers: a temporary model can enter service without a
// capability declaration, answer this once, and be served by one rewritten
// replay instead of failing every combo attempt.
var unsupportedToolChoiceMarkers = [][]byte{
	[]byte("unsupported_tool_choice"),
	[]byte("Supports only tool_choice"),
	[]byte("supports only tool_choice"),
	[]byte("This model supports only tool_choice"),
}

// DowngradeRejectedToolChoice rewrites a rejected forced pin only when the
// upstream error explicitly identifies tool_choice as unsupported. Other
// 400s return false so unrelated validation failures keep their original
// status and body.
func DowngradeRejectedToolChoice(body []byte, status int, detail []byte) ([]byte, bool) {
	if status != 400 && status != 422 {
		return body, false
	}
	rejected := false
	for _, marker := range unsupportedToolChoiceMarkers {
		if bytes.Contains(detail, marker) {
			rejected = true
			break
		}
	}
	if !rejected {
		return body, false
	}
	rewritten := DowngradeForcedToolChoice(body)
	if bytes.Equal(rewritten, body) {
		return body, false
	}
	return rewritten, true
}

// deepSeekThinkingDisabled reports whether the request explicitly turns
// DeepSeek's thinking mode off. V4 models think by default, so on the Chat
// Completions wire the only ways to disable it are a top-level `thinking.type`
// of "disabled" or a reasoning_effort of "none".

func deepSeekThinkingDisabled(reqMap map[string]any) bool {
	if t, ok := reqMap["thinking"].(map[string]any); ok {
		if typ, _ := t["type"].(string); typ == "disabled" {
			return true
		}
	}
	if effort, _ := reqMap["reasoning_effort"].(string); effort == "none" {
		return true
	}
	return false
}

// NormalizeDeepSeekThinkingToolChoice relaxes a forced tool_choice on requests
// where DeepSeek's thinking mode stays active. The Chat Completions API rejects
// every choice but "auto"/"none" while thinking is on: required and named
// choices answer 400 "Thinking mode does not support this tool_choice"
// (api-docs.deepseek.com). V4 models think by default, so a client that pins a
// tool gets a hard failure unless the gateway downgrades the pin to "auto" —
// the relaxation the official client applies (Pydantic AI sends
// tool_choice="auto" on V4 requests for the same reason).
//
// A request that explicitly disabled thinking keeps its forced choice.
func NormalizeDeepSeekThinkingToolChoice(body []byte) []byte {
	var reqMap map[string]any
	if err := json.Unmarshal(body, &reqMap); err != nil {
		return body
	}
	tc, ok := reqMap["tool_choice"]
	if !ok || tc == nil {
		return body
	}
	if s, isStr := tc.(string); isStr && (s == "auto" || s == "none") {
		return body
	}
	if _, hasTools := reqMap["tools"]; !hasTools {
		// A forced choice with no tools declared cannot be pinned to anything,
		// and upstream accepts it (it reads as "use whatever exists", which is
		// nothing) — leave the body untouched.
		return body
	}
	if deepSeekThinkingDisabled(reqMap) {
		return body
	}
	reqMap["tool_choice"] = "auto"
	out, err := marshalStable(reqMap)
	if err != nil {
		return body
	}
	return out
}

// DowngradeForcedToolChoice rewrites any tool_choice other than
// "auto"/"required"/"none" to "auto", leaving every other field untouched.
// It is the relaxation for upstreams that answer a forced pin (a named tool
// or a hosted object choice such as {"type":"web_search"}) with a hard 400
// while serving the same turn fine with "auto": downgrading loses only the
// forcing, never the tool declarations beside it. The three string values
// pass through because the rejecting upstreams accept them by name.
// Callers use it when the target capability declares forcedToolChoice:false
// or after DowngradeRejectedToolChoice identifies this exact refusal; no
// provider or model name participates in either decision.
func DowngradeForcedToolChoice(body []byte) []byte {
	var reqMap map[string]any
	if err := json.Unmarshal(body, &reqMap); err != nil {
		return body
	}
	tc, ok := reqMap["tool_choice"]
	if !ok || tc == nil {
		return body
	}
	if s, isStr := tc.(string); isStr && (s == "auto" || s == "required" || s == "none") {
		return body
	}
	reqMap["tool_choice"] = "auto"
	out, err := marshalStable(reqMap)
	if err != nil {
		return body
	}
	return out
}
