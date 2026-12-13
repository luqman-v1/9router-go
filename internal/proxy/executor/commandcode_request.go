package executor

import (
	json "encoding/json/v2"
	"fmt"
	"strings"
)

// commandcodeFlattenText mirrors upstream flattenText
// (open-sse/translator/request/openai-to-commandcode.js:19): OpenAI content
// arrays collapse into one string, blank parts are dropped, and any other
// non-string value is stringified rather than dropped.
func commandcodeFlattenText(content any) string {
	switch c := content.(type) {
	case nil:
		return ""
	case string:
		return c
	case []any:
		parts := make([]string, 0, len(c))
		for _, p := range c {
			switch v := p.(type) {
			case string:
				parts = append(parts, v)
			case map[string]any:
				if txt, ok := v["text"].(string); ok {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return fmt.Sprintf("%v", content)
	}
}

// commandcodeUserContentBlocks mirrors upstream toContentBlocks
// (open-sse/translator/request/openai-to-commandcode.js:75): CommandCode never
// accepts a raw string as content, so a user turn is always a block array and
// nil/empty/unusable content becomes one empty text block.
func commandcodeUserContentBlocks(content any) []any {
	switch c := content.(type) {
	case nil:
		return []any{map[string]any{"type": "text", "text": ""}}
	case string:
		return []any{map[string]any{"type": "text", "text": c}}
	case []any:
		blocks := make([]any, 0, len(c))
		for _, part := range c {
			switch p := part.(type) {
			case string:
				blocks = append(blocks, map[string]any{"type": "text", "text": p})
			case map[string]any:
				if pType, _ := p["type"].(string); pType == "text" {
					if txt, ok := p["text"].(string); ok {
						blocks = append(blocks, map[string]any{"type": "text", "text": txt})
						continue
					}
				}
				if img := toCommandcodeImageBlock(p); img != nil {
					blocks = append(blocks, img)
					continue
				}
				if txt, ok := p["text"].(string); ok {
					blocks = append(blocks, map[string]any{"type": "text", "text": txt})
				}
			}
		}
		if len(blocks) > 0 {
			return blocks
		}
		return []any{map[string]any{"type": "text", "text": ""}}
	default:
		return []any{map[string]any{"type": "text", "text": fmt.Sprintf("%v", content)}}
	}
}

// commandcodeParseToolArguments mirrors upstream safeParseJson
// (open-sse/translator/request/openai-to-commandcode.js:100, aligned with
// CLI v1.88.5 in decolua/9router@b114fa9f): a JSON string becomes the parsed
// value, a non-string value passes through, and a nil or blank string becomes
// {} so input never serialises as null. A string that parses to a scalar is
// rescued as {value: parsed} and an unparseable string as {raw: s} — the CLI
// v1.88.5 data bridge crashes on an empty {} input, and the rescue keeps the
// payload inspectable instead of silently dropping the agent's arguments.
func commandcodeParseToolArguments(v any) any {
	if v == nil {
		return map[string]any{}
	}
	s, ok := v.(string)
	if !ok {
		return v
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return map[string]any{}
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return map[string]any{"raw": s}
	}
	if parsed == nil {
		return map[string]any{}
	}
	switch parsed.(type) {
	case map[string]any, []any:
		return parsed
	default:
		return map[string]any{"value": parsed}
	}
}

// commandcodeToolResultMessage converts an OpenAI role:"tool" turn into the
// tool-result block the provider accepts, on a role:"tool" message.
//
// Upstream parity: openai-to-commandcode.js:120-129 emits role ROLE.TOOL with
// this exact block, aligned with CLI v1.88.5 in decolua/9router@b114fa9f.
//
// toolName: standard OpenAI SDK and Claude Code tool turns omit the name on
// the response message, so the id is resolved through the assistant-turn
// tool_calls pass (toolCallNames) and falls back to "unknown" — an empty
// toolName crashes the provider's /alpha/generate validation.
//
// output type: a failed execution (is_error, or status "error") is carried as
// {type:"error-text"} per the CLI wire protocol; everything else stays text.
//
// The provider validates params.messages[*] against a union of
//
//	{role: "user"|"assistant", content: string | <anthropic-style blocks>}
//	{role: "tool",              content: [{type:"tool-result", toolCallId, toolName, output}]}
//
// so a tool-result block is only valid under role "tool". Verified live
// 2026-10-12 against provider commandcode: with role "user" the request answered
// 400 with, per tool turn,
//
//	Invalid input: expected string, received array at "params.messages[N].content"
//
// and, on the tool branch, the only remaining complaint
//
//	Invalid input: expected "tool" at "params.messages[N].role"
//
// while the tool-result fields themselves validated.
//
// Superseded (2026-05-07): this used to emit role "user" on the strength of a
// curl probe that read the schema header's "tool_result blocks (role=user)"
// note as proof that "tool" is rejected. That read one union branch as the whole
// schema; every tool turn was rejected as a result.
func commandcodeToolResultMessage(msg map[string]any, toolCallNames map[string]string) map[string]any {
	toolCallID, _ := msg["tool_call_id"].(string)
	toolName, _ := msg["name"].(string)
	if toolName == "" && toolCallID != "" {
		toolName = toolCallNames[toolCallID]
	}
	if toolName == "" {
		toolName = "unknown"
	}
	outputType := "text"
	if commandcodeIsFailedToolResult(msg) {
		outputType = "error-text"
	}
	return map[string]any{
		"role": "tool",
		"content": []any{map[string]any{
			"type":       "tool-result",
			"toolCallId": toolCallID,
			"toolName":   toolName,
			"output": map[string]any{
				"type":  outputType,
				"value": commandcodeFlattenText(msg["content"]),
			},
		}},
	}
}

// commandcodeIsFailedToolResult reads the two spellings a failed tool
// execution carries: the boolean is_error flag (Claude Code) and the
// status:"error" marker (OpenAI-agents style). Both are written by clients
// this gateway fronts; a truthy string spelling is accepted alongside the
// bool because the field rides arbitrary client JSON.
func commandcodeIsFailedToolResult(msg map[string]any) bool {
	if v, ok := msg["is_error"]; ok {
		switch t := v.(type) {
		case bool:
			if t {
				return true
			}
		case string:
			if strings.EqualFold(strings.TrimSpace(t), "true") {
				return true
			}
		}
	}
	if status, _ := msg["status"].(string); strings.EqualFold(strings.TrimSpace(status), "error") {
		return true
	}
	return false
}

// commandcodeAssistantBlocks mirrors upstream convertMessages' assistant branch
// (open-sse/translator/request/openai-to-commandcode.js:130-155), aligned with
// CLI v1.88.5 in decolua/9router@b114fa9f: empty content with no tool calls
// falls back to one empty text block; a reasoning block is emitted only when
// there is non-blank reasoning text (the old dummy " " placeholder — and the
// tool-calls-only emission — are dropped in 1.88.5); then text, then one
// tool-call block per OpenAI tool_call with parsed arguments. The tool name
// reads function.name first and falls back to the top-level name, and the
// input reads function.arguments first and falls back to the top-level input
// (the OpenAI Responses shape writes the arguments at the top level).
func commandcodeAssistantBlocks(msg map[string]any) []any {
	reasoning, _ := msg["reasoning_content"].(string)
	if reasoning == "" {
		reasoning, _ = msg["thought"].(string)
	}
	if reasoning == "" {
		reasoning, _ = msg["reasoning"].(string)
	}
	toolCalls, _ := msg["tool_calls"].([]any)

	blocks := make([]any, 0, len(toolCalls)+2)
	if strings.TrimSpace(reasoning) != "" {
		blocks = append(blocks, map[string]any{"type": "reasoning", "text": reasoning})
	}
	if text := commandcodeFlattenText(msg["content"]); text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, raw := range toolCalls {
		call, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		toolCallID, _ := call["id"].(string)
		fn, _ := call["function"].(map[string]any)
		toolName := ""
		if fn != nil {
			toolName, _ = fn["name"].(string)
		}
		if toolName == "" {
			toolName, _ = call["name"].(string)
		}
		if fn != nil && toolCallID == "" {
			toolCallID, _ = fn["id"].(string)
		}
		inputArgs := any(nil)
		if fn != nil {
			inputArgs = fn["arguments"]
		}
		if inputArgs == nil {
			inputArgs = call["input"]
		}
		blocks = append(blocks, map[string]any{
			"type":       "tool-call",
			"toolCallId": toolCallID,
			"toolName":   toolName,
			"input":      commandcodeParseToolArguments(inputArgs),
		})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}
	return blocks
}

// commandcodeEffortLevels maps a client's reasoning-effort spelling onto the
// level set the provider's schema accepts (upstream
// decolua/9router@b114fa9f, thinkingUnified applyFormat for the commandcode
// format, CLI v1.88.5). The two aliased spellings fold onto the set
// (auto → high, minimal → low); a level outside the set is absent from the
// map, so it is dropped rather than forwarded to a schema that rejects it.
var commandcodeEffortLevels = map[string]string{
	"off":     "off",
	"low":     "low",
	"medium":  "medium",
	"high":    "high",
	"xhigh":   "xhigh",
	"max":     "max",
	"auto":    "high",
	"minimal": "low",
}

// commandcodeEffort reads the client's reasoning effort in the three
// spellings this gateway fronts — the OpenAI reasoning_effort, the Claude
// output_config.effort, and the nested reasoning.effort — in that precedence
// (upstream openai-to-commandcode.js:228-236 in decolua/9router@b114fa9f) and
// returns the clamped provider level. Only a string is read, matching
// upstream's typeof check; the second spelling is consulted when the first is
// absent, as upstream's nullish chain does.
func commandcodeEffort(m map[string]any) (string, bool) {
	raw, _ := m["reasoning_effort"].(string)
	if raw == "" {
		if cfg, ok := m["output_config"].(map[string]any); ok {
			raw, _ = cfg["effort"].(string)
		}
	}
	if raw == "" {
		if r, ok := m["reasoning"].(map[string]any); ok {
			raw, _ = r["effort"].(string)
		}
	}
	level, ok := commandcodeEffortLevels[strings.ToLower(strings.TrimSpace(raw))]
	return level, ok
}

// commandcodeConvertMessages mirrors upstream convertMessages
// (open-sse/translator/request/openai-to-commandcode.js:106), aligned with
// CLI v1.88.5 in decolua/9router@b114fa9f. Returns the converted messages
// plus the joined system prompt ("" when there is none).
// Deliberate local divergence from upstream: a developer role feeds the system
// prompt instead of being downgraded to a user turn.
//
// The assistant-turn tool_calls pass runs first, exactly as upstream does:
// role:"tool" responses from the standard OpenAI SDK and Claude Code omit the
// tool name, so every assistant turn's tool_calls id → name is collected
// before the conversion loop and consulted when a tool turn carries no name
// of its own. Upstream falls back to the literal "unknown" after that, which
// keeps the provider's toolName non-empty on every tool-result block.
func commandcodeConvertMessages(rawMsgs []any) (messages []any, system string) {
	toolCallNames := make(map[string]string, len(rawMsgs))
	for _, raw := range rawMsgs {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "assistant" {
			continue
		}
		toolCalls, _ := msg["tool_calls"].([]any)
		for _, rawCall := range toolCalls {
			call, ok := rawCall.(map[string]any)
			if !ok {
				continue
			}
			id, _ := call["id"].(string)
			if id == "" {
				continue
			}
			name, _ := call["name"].(string)
			if name == "" {
				if fn, ok := call["function"].(map[string]any); ok {
					name, _ = fn["name"].(string)
				}
			}
			if name != "" {
				toolCallNames[id] = name
			}
		}
	}
	converted := make([]any, 0, len(rawMsgs))
	systemTexts := make([]string, 0, 2)
	for _, raw := range rawMsgs {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		switch role {
		case "system", "developer":
			if text := commandcodeFlattenText(msg["content"]); text != "" {
				systemTexts = append(systemTexts, text)
			}
		case "tool":
			converted = append(converted, commandcodeToolResultMessage(msg, toolCallNames))
		case "assistant":
			converted = append(converted, map[string]any{
				"role":    "assistant",
				"content": commandcodeAssistantBlocks(msg),
			})
		default:
			converted = append(converted, map[string]any{
				"role":    "user",
				"content": commandcodeUserContentBlocks(msg["content"]),
			})
		}
	}
	return converted, strings.Join(systemTexts, "\n\n")
}

// commandCodeMaxTokensLimit is the ceiling the live /alpha/generate endpoint
// enforces on params.max_tokens. A larger budget is rejected with a 400, so
// an over-limit client budget is clamped down to it rather than forwarded.
const commandCodeMaxTokensLimit = 200000

// commandcodeMaxTokens mirrors upstream `body.max_tokens ?? body.max_output_tokens
// ?? DEFAULT_MAX_TOKENS`, with one spelling appended: max_completion_tokens.
// The fallback stays 1024 (upstream 64000): the free tier the provider bills
// against rejects a larger budget. A null value is an absent value, the way
// upstream's nullish coalescing reads it.
//
// max_completion_tokens is last, not first, so every body that resolved a
// budget before this branch existed still resolves the same one. It is here
// because normalizeChatTokenFields drops max_tokens from a body that carries
// both, and this provider reads only max_tokens: without this branch the
// client's budget was discarded and the 1024 default was billed in its place.
//
// The resolved budget is clamped to commandCodeMaxTokensLimit (upstream
// decolua/9router#5268): /v1/models advertises 384000 maxOutput for cmc/*,
// but the endpoint rejects max_tokens above 200000, so an unclamped value
// turns a working client (pi etc.) into a 400.
func commandcodeMaxTokens(body map[string]any) any {
	var v any
	if x, ok := body["max_tokens"]; ok && x != nil {
		v = x
	} else if x, ok := body["max_output_tokens"]; ok && x != nil {
		v = x
	} else if x, ok := body["max_completion_tokens"]; ok && x != nil {
		v = x
	} else {
		return 1024
	}
	if n, ok := jsonNumber(v); ok && n > commandCodeMaxTokensLimit {
		return float64(commandCodeMaxTokensLimit)
	}
	if n, ok := v.(int); ok && n > commandCodeMaxTokensLimit {
		return commandCodeMaxTokensLimit
	}
	if n, ok := v.(int64); ok && n > commandCodeMaxTokensLimit {
		return int64(commandCodeMaxTokensLimit)
	}
	return v
}

// commandcodeTools projects the tool declarations onto the three keys the
// CommandCode schema takes. Upstream's convertTools emits exactly
// {name, description, input_schema}, and a Claude-shaped tool carries
// cache_control markers and a strict flag the schema does not define.
func commandcodeTools(tools []any) []any {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		m, ok := t.(map[string]any)
		if !ok {
			out = append(out, t)
			continue
		}
		name, hasName := m["name"]
		if !hasName {
			out = append(out, t)
			continue
		}
		projected := map[string]any{"name": name}
		if desc, ok := m["description"]; ok {
			projected["description"] = desc
		}
		if schema, ok := m["input_schema"]; ok {
			projected["input_schema"] = schema
		}
		out = append(out, projected)
	}
	return out
}
