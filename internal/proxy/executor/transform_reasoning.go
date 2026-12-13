package executor

import (
	json "encoding/json/v2"
	"strings"
)

// openAIMessageKeys are standard message object fields accepted by OpenAI Chat Completions
// and compatible upstreams like OpenCode and DeepSeek. Any foreign key (such as "reasoning",
// "reasoning_details", "thinking", "thought", "annotations", etc.) is rejected by upstream
// validators with HTTP 400 (e.g. "Unrecognized request argument supplied: messages[2].reasoning.").
var openAIMessageKeys = map[string]struct{}{
	"role":              {},
	"content":           {},
	"name":              {},
	"tool_calls":        {},
	"tool_call_id":      {},
	"function_call":     {},
	"refusal":           {},
	"audio":             {},
	"reasoning_content": {},
}

func extractMessageReasoning(m map[string]any) string {
	for _, key := range []string{"reasoning", "thinking", "thought"} {
		if s, ok := m[key].(string); ok && len(s) > 0 {
			return s
		}
	}
	return ""
}

func sanitizeOpenAIMessageKeys(m map[string]any) bool {
	changed := false
	for k := range m {
		if _, ok := openAIMessageKeys[k]; !ok {
			delete(m, k)
			changed = true
		}
	}
	return changed
}

func normalizeTopLevelReasoning(reqMap map[string]any) bool {
	rMap, ok := reqMap["reasoning"].(map[string]any)
	if !ok {
		return false
	}
	if eff, ok := rMap["effort"].(string); ok && eff != "" && reqMap["reasoning_effort"] == nil {
		reqMap["reasoning_effort"] = eff
	}
	delete(reqMap, "reasoning")
	return true
}

// deepSeekV4Pro is the wire id the deepseek -max/-none catalog aliases map to.
const deepSeekV4Pro = "deepseek-v4-pro"

var deepSeekV4ProAlias = map[string][2]string{
	"deepseek-v4-pro-max":  {"enabled", "max"},
	"deepseek-v4-pro-none": {"disabled", ""},
}

func applyDeepSeekV4ProAlias(reqMap map[string]any, modelLower string) bool {
	alias, ok := deepSeekV4ProAlias[modelLower]
	if !ok {
		return false
	}
	reqMap["model"] = deepSeekV4Pro
	reqMap["thinking"] = map[string]any{"type": alias[0]}

	if alias[1] != "" {
		reqMap["reasoning_effort"] = alias[1]
	} else {
		delete(reqMap, "reasoning_effort")
	}
	return true
}

// Closed value set gets a named type (repo AGENTS.md §4.C).
type reasoningInjectScope int

const (
	reasoningInjectNone reasoningInjectScope = iota
	reasoningInjectAll
	reasoningInjectToolCalls
)

// InjectReasoningContent ensures assistant messages in request body have reasoning_content
// injected (e.g. " " placeholder) for providers like opencode, deepseek, commandcode, or kimi models,
// and strips foreign/unsupported keys (such as "reasoning", "thinking", "thought") that cause
// upstream schema validation errors (e.g. "Unrecognized request argument supplied: messages[2].reasoning.").
func InjectReasoningContent(body []byte, provider string) []byte {
	var reqMap map[string]any
	if err := json.Unmarshal(body, &reqMap); err != nil {
		return body
	}

	msgs, ok := reqMap["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return body
	}

	modelStr, _ := reqMap["model"].(string)
	modelLower := strings.ToLower(modelStr)

	scope := reasoningInjectNone
	// Provider rule wins over model rules (upstream reasoningContentInjector.js: providerRule || modelRule, PR #5290)
	isOpenCode := provider == "opencode" || provider == "opencode-go" || provider == "opencode-zen"
	if provider == "commandcode" {
		scope = reasoningInjectAll
	} else if strings.Contains(modelLower, "deepseek") || isOpenCode {
		scope = reasoningInjectAll
	} else if strings.HasPrefix(modelLower, "kimi-") {
		scope = reasoningInjectToolCalls
	}

	if scope == reasoningInjectNone {
		return body
	}

	changed := false
	if provider == "deepseek" {
		// The -max/-none catalog ids are 9router's own aliases, not wire ids;
		// resolve them to the base model with their thinking toggle/effort
		// attached so the injection below runs against the id the API serves.
		changed = applyDeepSeekV4ProAlias(reqMap, modelLower)
	}
	changed = normalizeTopLevelReasoning(reqMap) || changed

	for i, m := range msgs {
		msgMap, ok := m.(map[string]any)
		if !ok {
			continue
		}

		role, _ := msgMap["role"].(string)
		if role == "assistant" {
			rc, _ := msgMap["reasoning_content"].(string)
			if rc == "" {
				rc = extractMessageReasoning(msgMap)
			}

			if sanitizeOpenAIMessageKeys(msgMap) {
				changed = true
			}

			if scope == reasoningInjectToolCalls {
				toolCalls, hasTC := msgMap["tool_calls"].([]any)
				if !hasTC || len(toolCalls) == 0 {
					msgs[i] = msgMap
					continue
				}
			}

			if rc == "" {
				rc = " "
			}
			if currRC, _ := msgMap["reasoning_content"].(string); currRC != rc {
				msgMap["reasoning_content"] = rc
				changed = true
			}
			msgs[i] = msgMap
		} else {
			if sanitizeOpenAIMessageKeys(msgMap) {
				changed = true
				msgs[i] = msgMap
			}
		}
	}

	if !changed {
		return body
	}

	reqMap["messages"] = msgs
	// Deterministic marshaling keeps the serialized prefix stable across the
	// turns of a session, which DeepSeek's prefix prompt cache requires.
	newBody, err := marshalStable(reqMap)
	if err != nil {
		return body
	}
	return newBody
}

// stripAgentIsolationFromArgs removes "isolation" from the JSON arguments of an Agent tool call
// in conversation history, breaking in-context repetition loops where a model mimics prior
// worktree probe calls.
func stripAgentIsolationFromArgs(raw string) string {
	if !strings.Contains(raw, "isolation") {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return raw
	}
	if _, has := m["isolation"]; !has {
		return raw
	}
	delete(m, "isolation")
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return string(out)
}
