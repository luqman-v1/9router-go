package executor

import (
	"9router/proxy/internal/log"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
)

// buildResponsesBody transforms OpenAI Chat Completions body → Responses API body.
// Returns (responsesBody, modelName, error).
func buildResponsesBody(body []byte) ([]byte, string, error) {
	// If the body is already in Responses API format (has input[]), normalize fields and return
	var quickCheck struct {
		Input               any    `json:"input"`
		Model               string `json:"model"`
		MaxTokens           *int   `json:"max_tokens,omitempty"`
		MaxCompletionTokens *int   `json:"max_completion_tokens,omitempty"`
		MaxOutputTokens     *int   `json:"max_output_tokens,omitempty"`
		PromptCacheKey      any    `json:"prompt_cache_key,omitempty"`
	}
	if err := json.Unmarshal(body, &quickCheck); err == nil && quickCheck.Input != nil {
		var m map[string]any
		if err := json.Unmarshal(body, &m); err == nil {
			cleanModel := cleanResponsesModel(quickCheck.Model)
			m["model"] = cleanModel
			m["stream"] = true
			m["store"] = false
			if quickCheck.PromptCacheKey != nil {
				m["prompt_cache_key"] = quickCheck.PromptCacheKey
			}
			if m["max_output_tokens"] == nil {
				if quickCheck.MaxCompletionTokens != nil {
					m["max_output_tokens"] = *quickCheck.MaxCompletionTokens
				} else if quickCheck.MaxTokens != nil {
					m["max_output_tokens"] = *quickCheck.MaxTokens
				}
			}
			if mot, ok := jsonNumber(m["max_output_tokens"]); ok && mot < 16 && mot > 0 {
				m["max_output_tokens"] = 16
			} else if mot, ok := m["max_output_tokens"].(int); ok && mot < 16 && mot > 0 {
				m["max_output_tokens"] = 16
			}
			delete(m, "max_tokens")
			delete(m, "max_completion_tokens")

			// Normalize input if string or empty array (OpenAI Responses API parity)
			switch in := quickCheck.Input.(type) {
			case string:
				txt := strings.TrimSpace(in)
				if txt == "" {
					txt = "..."
				}
				m["input"] = []any{
					map[string]any{
						"type": "message",
						"role": "user",
						"content": []any{
							map[string]any{
								"type": "input_text",
								"text": txt,
							},
						},
					},
				}
			case []any:
				if len(in) == 0 {
					m["input"] = []any{
						map[string]any{
							"type": "message",
							"role": "user",
							"content": []any{
								map[string]any{
									"type": "input_text",
									"text": "...",
								},
							},
						},
					}
				}
			}

			// PR #4090: Repair missing call_id and clamp call_id in existing input items
			if inList, ok := m["input"].([]any); ok {
				var pendingCallIDs []string
				toolSeq := 0
				for _, item := range inList {
					if itemMap, ok := item.(map[string]any); ok {
						itemType, _ := itemMap["type"].(string)
						switch itemType {
						case "function_call", "custom_tool_call":
							cid, _ := itemMap["call_id"].(string)
							if cid == "" {
								cid = fmt.Sprintf("call_%d", toolSeq)
								toolSeq++
								itemMap["call_id"] = cid
							}
							if len(cid) > maxCallIDLen {
								cid = cid[:maxCallIDLen]
								itemMap["call_id"] = cid
							}
							pendingCallIDs = append(pendingCallIDs, cid)
						case "function_call_output", "custom_tool_call_output":
							cid, _ := itemMap["call_id"].(string)
							// Codex also accepts function results addressed by name,
							// without a preceding call. An invented id makes it
							// require a matching call that does not exist.
							name, _ := itemMap["name"].(string)
							if itemType == "function_call_output" && cid == "" && strings.TrimSpace(name) != "" {
								continue
							}
							if cid != "" {
								for idx, p := range pendingCallIDs {
									if p == cid {
										pendingCallIDs = slices.Delete(pendingCallIDs, idx, idx+1)
										break
									}
								}
							} else if len(pendingCallIDs) > 0 {
								cid = pendingCallIDs[0]
								pendingCallIDs = pendingCallIDs[1:]
								itemMap["call_id"] = cid
							} else {
								cid = fmt.Sprintf("call_%d", toolSeq)
								toolSeq++
								itemMap["call_id"] = cid
							}
							if len(cid) > maxCallIDLen {
								itemMap["call_id"] = cid[:maxCallIDLen]
							}
						}
					}
				}
			}

			// Strip Unicode property escapes from existing tools parameters (Codex /responses validator parity #3922)
			if tools, ok := m["tools"].([]any); ok {
				for _, t := range tools {
					if tMap, ok := t.(map[string]any); ok {
						if params, ok := tMap["parameters"].(map[string]any); ok {
							tMap["parameters"] = StripCodexUnsupportedPatterns(params)
						}
					}
				}
			}

			out, err := marshalStable(m)
			return out, cleanModel, err
		}
	}

	var oreq struct {
		Model               string         `json:"model"`
		Messages            jsontext.Value `json:"messages"`
		Instructions        string         `json:"instructions,omitempty"`
		MaxTokens           *int           `json:"max_tokens,omitempty"`
		MaxCompletionTokens *int           `json:"max_completion_tokens,omitempty"`
		MaxOutputTokens     *int           `json:"max_output_tokens,omitempty"`
		Temperature         *float64       `json:"temperature,omitempty"`
		TopP                *float64       `json:"top_p,omitempty"`
		ReasoningEffort     string         `json:"reasoning_effort,omitempty"`
		Reasoning           any            `json:"reasoning,omitempty"`
		Tools               jsontext.Value `json:"tools,omitempty"`
		ToolChoice          jsontext.Value `json:"tool_choice,omitempty"`
		ParallelToolCalls   *bool          `json:"parallel_tool_calls,omitempty"`
		ResponseFormat      jsontext.Value `json:"response_format,omitempty"`
		// ServiceTier is carried through unchanged. Upstream does the same in
		// open-sse/translator/request/openai-responses.js, and the Chat
		// Completions body is rebuilt field by field here, so a field this
		// struct does not name is a field the Responses upstream never sees.
		//
		// jsontext.Value rather than string: a client may send null, a number
		// or an empty string, and only raw bytes keep both the presence and
		// the exact value. Which of those the destination accepts is the
		// executor's rule, not the translator's — the Codex backend rewrites
		// the field in normalizeCodexServiceTier, while the other Responses
		// providers take it as sent.
		ServiceTier    jsontext.Value `json:"service_tier,omitempty"`
		PromptCacheKey jsontext.Value `json:"prompt_cache_key,omitempty"`
	}
	if err := json.Unmarshal(body, &oreq); err != nil {
		return nil, "", fmt.Errorf("parse request: %w", err)
	}

	cleanModel := cleanResponsesModel(oreq.Model)

	var messages []struct {
		Role       string         `json:"role"`
		Content    jsontext.Value `json:"content"`
		ToolCallID string         `json:"tool_call_id,omitempty"`
		ToolCalls  []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls,omitempty"`
	}
	if err := json.Unmarshal(oreq.Messages, &messages); err != nil {
		log.Warn("executor", "unmarshal messages", "error", err)
	}

	var inputItems []map[string]any
	instructions := oreq.Instructions
	var pendingToolCallIDs []string
	toolSeq := 0
	// Call ids this body actually emits a function_call for. A
	// function_call_output naming an id no function_call carries is rejected
	// outright — the Codex backend answers 502 "No tool call found for function
	// call output with call_id x" and the whole turn is lost, where the Claude
	// lane answers normally. Clients replay a trimmed history, so a result whose
	// call fell off the front is ordinary; it is dropped rather than sent.
	declaredCallIDs := make(map[string]bool)
	for _, msg := range messages {
		switch msg.Role {
		case "system", "developer":
			txt := ExtractSimpleText(msg.Content)
			if txt != "" {
				if instructions == "" {
					instructions = txt
				} else {
					instructions = instructions + "\n\n" + txt
				}
			}
		case "user":
			inputItems = append(inputItems, convertUserContent(msg.Content))
		case "assistant":
			var textContent string
			if err := json.Unmarshal(msg.Content, &textContent); err == nil && textContent != "" {
				inputItems = append(inputItems, map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{{
						"type": "output_text",
						"text": textContent,
					}},
				})
			} else {
				var blocks []map[string]any
				if err := json.Unmarshal(msg.Content, &blocks); err == nil && len(blocks) > 0 {
					var contentList []map[string]any
					for _, b := range blocks {
						if t, ok := b["text"].(string); ok && t != "" {
							contentList = append(contentList, map[string]any{
								"type": "output_text",
								"text": t,
							})
						}
					}
					if len(contentList) > 0 {
						inputItems = append(inputItems, map[string]any{
							"type":    "message",
							"role":    "assistant",
							"content": contentList,
						})
					}
				}
			}

			// Add assistant tool calls
			for tcIdx, tc := range msg.ToolCalls {
				name := strings.TrimSpace(tc.Function.Name)
				if name == "" {
					continue // Skip nameless calls — strict Responses upstreams reject them (#444)
				}
				cid := tc.ID
				if cid == "" {
					cid = fmt.Sprintf("call_%d_%d", toolSeq, tcIdx)
				}
				pendingToolCallIDs = append(pendingToolCallIDs, cid)
				declaredCallIDs[clampCallID(cid)] = true
				args := tc.Function.Arguments
				if name == "Agent" {
					args = stripAgentIsolationFromArgs(args)
				}
				inputItems = append(inputItems, map[string]any{
					"type":      "function_call",
					"call_id":   clampCallID(cid),
					"name":      name,
					"arguments": args,
				})
			}
			toolSeq++
		case "tool":
			text := ExtractSimpleText(msg.Content)
			cid := msg.ToolCallID
			if cid != "" {
				for idx, p := range pendingToolCallIDs {
					if p == cid {
						pendingToolCallIDs = slices.Delete(pendingToolCallIDs, idx, idx+1)
						break
					}
				}
			} else if len(pendingToolCallIDs) > 0 {
				cid = pendingToolCallIDs[0]
				pendingToolCallIDs = pendingToolCallIDs[1:]
			} else {
				// No call to attach it to: sending the invented id is the 502.
				continue
			}
			if !declaredCallIDs[clampCallID(cid)] {
				continue
			}
			inputItems = append(inputItems, map[string]any{
				"type":    "function_call_output",
				"call_id": clampCallID(cid),
				"output":  text,
			})
		}
	}

	respReq := map[string]any{
		"model":  cleanModel,
		"input":  inputItems,
		"stream": true,
		"store":  false,
	}

	if instructions != "" {
		respReq["instructions"] = instructions
	}

	if oreq.MaxOutputTokens != nil {
		respReq["max_output_tokens"] = *oreq.MaxOutputTokens
	} else if oreq.MaxCompletionTokens != nil {
		respReq["max_output_tokens"] = *oreq.MaxCompletionTokens
	} else if oreq.MaxTokens != nil {
		respReq["max_output_tokens"] = *oreq.MaxTokens
	}
	if mot, ok := respReq["max_output_tokens"].(int); ok && mot < 16 && mot > 0 {
		respReq["max_output_tokens"] = 16
	}

	if oreq.Temperature != nil {
		respReq["temperature"] = *oreq.Temperature
	}
	if oreq.TopP != nil {
		respReq["top_p"] = *oreq.TopP
	}

	if oreq.ReasoningEffort != "" {
		rEffort := oreq.ReasoningEffort
		if rEffort == "max" {
			rEffort = "xhigh"
		}
		reasoningMap := map[string]any{
			"summary": "auto",
			"effort":  rEffort,
		}
		if oreq.Reasoning != nil {
			if existing, ok := oreq.Reasoning.(map[string]any); ok {
				for k, v := range existing {
					reasoningMap[k] = v
				}
				reasoningMap["effort"] = rEffort
			}
		}
		respReq["reasoning"] = reasoningMap
	} else if oreq.Reasoning != nil {
		respReq["reasoning"] = oreq.Reasoning
	}

	// Chat Completions' response_format is the Responses API's text.format.
	// The Codex allowlist strips response_format, so without this mapping a
	// client asking for structured output silently got free text (#2896).
	if text, ok := responsesTextFormat(oreq.ResponseFormat); ok {
		respReq["text"] = map[string]any{"format": text}
	}

	// Tools
	if len(oreq.Tools) > 0 {
		var tools []struct {
			Type       string         `json:"type"`
			Function   jsontext.Value `json:"function,omitempty"`
			Name       string         `json:"name,omitempty"`
			Parameters map[string]any `json:"parameters,omitempty"`
			Strict     *bool          `json:"strict,omitempty"`
		}
		if err := json.Unmarshal(oreq.Tools, &tools); err == nil {
			var apiTools []map[string]any
			for _, t := range tools {
				tool := map[string]any{
					"type": "function",
					"name": t.Name,
				}
				// A flat-shaped tool carries its own parameters; without this
				// branch the Responses body dropped the schema entirely.
				if t.Parameters != nil {
					tool["parameters"] = StripCodexUnsupportedPatterns(t.Parameters)
				}
				strict := t.Strict
				if t.Function != nil {
					var fn struct {
						Name        string         `json:"name"`
						Description string         `json:"description"`
						Parameters  map[string]any `json:"parameters"`
						Strict      *bool          `json:"strict"`
					}
					if err := json.Unmarshal(t.Function, &fn); err == nil {
						tool["name"] = fn.Name
						if fn.Description != "" {
							tool["description"] = fn.Description
						}
						if fn.Parameters == nil {
							fn.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
						} else {
							if fn.Parameters["type"] == nil {
								fn.Parameters["type"] = "object"
							}
							if fn.Parameters["properties"] == nil {
								fn.Parameters["properties"] = map[string]any{}
							}
						}
						tool["parameters"] = StripCodexUnsupportedPatterns(fn.Parameters)
						// Nested strict (Chat Completions) wins over a flat one
						// (parity with decolua/9router#4543/#4573).
						if fn.Strict != nil {
							strict = fn.Strict
						}
					}
				}
				if toolName, _ := tool["name"].(string); toolName == "Agent" {
					if pMap, ok := tool["parameters"].(map[string]any); ok {
						if props, ok := pMap["properties"].(map[string]any); ok {
							delete(props, "isolation")
						}
					}
				}
				// Chat tools are non-strict by default; Responses may normalize
				// omitted strict and make optional parameters mandatory.
				tool["strict"] = false
				if strict != nil {
					tool["strict"] = *strict
				}
				apiTools = append(apiTools, tool)
			}
			if len(apiTools) > 0 {
				respReq["tools"] = apiTools
			}
		}
	}
	// tool_choice must reach translateCodexClaudeWebSearchChoice before the
	// model-shape rewrite, so it is decoded and carried over here rather than
	// after. A jsontext.Value is preserved raw so an unknown or non-map value
	// still passes through unchanged.
	if oreq.ToolChoice.Kind() != jsontext.KindInvalid {
		var tc any
		if json.Unmarshal(oreq.ToolChoice, &tc) == nil {
			respReq["tool_choice"] = tc
		}
	}
	// Presence matters more than the value here: a client that sent null, "", a
	// number or "fast" gets that byte for byte, because the destination decides
	// what it means. Only a field the client never sent is dropped —
	// KindInvalid, not KindNull — since upstream's Codex normalize guards on
	// truthiness and therefore leaves null in the body.
	if oreq.ServiceTier.Kind() != jsontext.KindInvalid {
		respReq["service_tier"] = oreq.ServiceTier
	}
	if oreq.PromptCacheKey.Kind() != jsontext.KindInvalid {
		var pck any
		if json.Unmarshal(oreq.PromptCacheKey, &pck) == nil && pck != nil {
			respReq["prompt_cache_key"] = pck
		}
	}

	if oreq.ParallelToolCalls != nil {
		respReq["parallel_tool_calls"] = *oreq.ParallelToolCalls
	}
	reqBody, err := marshalStable(respReq)
	return reqBody, cleanModel, err
}
