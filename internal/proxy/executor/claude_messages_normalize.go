package executor

import (
	"crypto/sha256"
	"encoding/hex"

	"9router/proxy/internal/providers"
)

func enforceClaudeThinkingSampling(reqMap map[string]any) {
	thinking, _ := reqMap["thinking"].(map[string]any)
	if thinking == nil {
		return
	}
	tType, _ := thinking["type"].(string)
	if tType != "enabled" && tType != "adaptive" {
		return
	}

	_, hasTemp := reqMap["temperature"]
	_, hasTopP := reqMap["top_p"]

	if hasTemp || hasTopP {
		reqMap["temperature"] = 1.0
		delete(reqMap, "top_p")
	}
}

// applyClaudeThinkingOffAndToolChoice ports the Anthropic per-model rules that
// upstream applies in formats/claude.js prepareClaudeRequest (decolua/9router
// f3e1f716). Runs on every Claude-bound body so an OpenAI client, a native
// passthrough and the provider-level "off" override are all covered.
//
//   - thinkingCanDisable:false: a model that cannot switch thinking off
//     (Opus 5.5) must never see thinking.type "disabled" — upstream clamps the
//     request to minimal effort, drops the thinking block and sets
//     output_config.effort "low" (thinkingUnified.js applyFormat claude-adaptive).
//   - thinkingOffType: a model that rejects thinking "disabled" (Sonnet 5.5) takes
//     thinkingOffType ("between_tools") in its place, and between_tools only
//     accepts effort up to high.
//   - forcedToolChoice: a model that rejects forced tool_choice pinning
//     ("any" or a named tool) gets tool_choice downgraded to "auto". "required"
//     is left untouched, matching upstream, which only downgrades "any"/"tool".
func applyClaudeThinkingOffAndToolChoice(reqMap map[string]any, provider, model string) {
	caps := providers.GetCapabilitiesForModel(provider, model)
	thinking, _ := reqMap["thinking"].(map[string]any)
	disabled := thinking != nil && thinking["type"] == "disabled"

	if disabled && !caps.CanDisableThinking() {
		// thinking can't be switched off: clamp to minimal, drop the block,
		// and carry the effort on output_config (upstream claude-adaptive).
		delete(reqMap, "thinking")
		outCfg, _ := reqMap["output_config"].(map[string]any)
		if outCfg == nil {
			outCfg = map[string]any{}
			reqMap["output_config"] = outCfg
		}
		if _, set := outCfg["effort"]; !set {
			outCfg["effort"] = "low"
		}
		disabled = false
	}

	if disabled && caps.ThinkingOffType != "" {
		reqMap["thinking"] = map[string]any{"type": caps.ThinkingOffType}
		if oc, _ := reqMap["output_config"].(map[string]any); oc != nil {
			switch oc["effort"] {
			case "xhigh", "max":
				oc["effort"] = "high"
			}
		}
	}

	if !caps.CanForceToolChoice() {
		if tc, _ := reqMap["tool_choice"].(map[string]any); tc != nil {
			switch tc["type"] {
			case "any", "tool":
				graded := map[string]any{"type": "auto"}
				if v, ok := tc["disable_parallel_tool_use"]; ok {
					graded["disable_parallel_tool_use"] = v
				}
				reqMap["tool_choice"] = graded
			}
		}
	}
}

func convertOpenAIToolsToClaude(tools []any) []any {
	if len(tools) == 0 {
		return tools
	}
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		m, ok := t.(map[string]any)
		if !ok {
			out = append(out, t)
			continue
		}
		if _, hasName := m["name"]; hasName {
			if _, hasSchema := m["input_schema"]; hasSchema {
				out = append(out, t)
				continue
			}
		}
		if fn, ok := m["function"].(map[string]any); ok {
			cTool := make(map[string]any)
			if name, ok := fn["name"].(string); ok {
				cTool["name"] = name
			}
			if desc, ok := fn["description"].(string); ok && desc != "" {
				cTool["description"] = desc
			}
			if params, ok := fn["parameters"]; ok && params != nil {
				cTool["input_schema"] = params
			} else {
				cTool["input_schema"] = map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				}
			}
			if cc, ok := m["cache_control"]; ok {
				cTool["cache_control"] = cc
			}
			if strict, ok := toolStrict(m, fn); ok {
				cTool["strict"] = strict
			}
			out = append(out, cTool)
			continue
		}
		if params, ok := m["parameters"]; ok {
			cTool := make(map[string]any, len(m))
			for k, v := range m {
				if k != "type" && k != "parameters" {
					cTool[k] = v
				}
			}
			cTool["input_schema"] = params
			out = append(out, cTool)
			continue
		}
		out = append(out, t)
	}
	return out
}

// toolStrict resolves an explicit tool strict mode, preferring the flat
// Responses/Codex shape and falling back to the Chat-Completions `function`
// shape (parity with decolua/9router#4543/#4573). An absent or non-boolean
// strict stays absent — the flag must never be invented.
func toolStrict(tool, fn map[string]any) (bool, bool) {
	if strict, ok := tool["strict"].(bool); ok {
		return strict, true
	}
	if fn == nil {
		return false, false
	}
	strict, ok := fn["strict"].(bool)
	return strict, ok
}

func convertToolChoiceToClaude(tc any) any {
	if tc == nil {
		return nil
	}
	switch v := tc.(type) {
	case string:
		switch v {
		case "auto":
			return map[string]any{"type": "auto"}
		case "required":
			return map[string]any{"type": "any"}
		case "none":
			// Claude has a native "none"; dropping the key instead would hand
			// the model the tool permission the client withheld (#4577).
			return map[string]any{"type": "none"}
		default:
			return map[string]any{"type": "auto"}
		}
	case map[string]any:
		if tType, _ := v["type"].(string); tType == "function" {
			if fn, ok := v["function"].(map[string]any); ok {
				if name, ok := fn["name"].(string); ok {
					return map[string]any{"type": "tool", "name": name}
				}
			}
		}
		return v
	default:
		return tc
	}
}

// hasClaudeTools reports whether the body still declares at least one tool.
// A policy about calling tools is meaningless without any.
func hasClaudeTools(reqMap map[string]any) bool {
	tools, ok := reqMap["tools"].([]any)
	return ok && len(tools) > 0
}

// withDisabledParallelToolUse returns the Claude tool_choice carrying
// disable_parallel_tool_use. An explicit choice keeps its type and name — the
// restriction is added, never substituted — and only a missing choice is
// filled in with Claude's own default, "auto" (parity #4581).
func withDisabledParallelToolUse(tc any) map[string]any {
	choice, ok := tc.(map[string]any)
	if !ok {
		choice = map[string]any{"type": "auto"}
	}
	choice["disable_parallel_tool_use"] = true
	return choice
}

// sanitizeToolUseID returns a tool id valid for the Anthropic Messages API
// (must match ^[a-zA-Z0-9_-]+$). Ids from other upstreams (e.g. Gemini
// function-call history translated to OpenAI format) may contain other
// characters; those are rewritten deterministically as "toolu_<sha256>" so
// the same id always maps to the same replacement, keeping tool_use and
// tool_result blocks paired. mapping must be shared across the whole request.
func sanitizeToolUseID(id string, mapping map[string]string) string {
	if id == "" {
		return id
	}
	if mapped, ok := mapping[id]; ok {
		return mapped
	}
	valid := true
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		valid = false
		break
	}
	if valid {
		mapping[id] = id
		return id
	}
	sum := sha256.Sum256([]byte(id))
	newID := "toolu_" + hex.EncodeToString(sum[:])[:24]
	mapping[id] = newID
	return newID
}
