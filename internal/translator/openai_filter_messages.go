package translator

import "strings"

// filterMessages normalises a message list to the OpenAI shape: the developer
// role becomes system, the thinking blocks are dropped, and the messages that
// carry nothing are pruned. Port of the message pass in upstream's
// filterToOpenAIFormat (open-sse/translator/formats/openai.js:19-73).
//
// The bool reports whether the list changed; the original slice is returned
// unchanged when it did not, so the caller can keep the bytes it received.
func filterMessages(msgs []any, opts FilterOptions) ([]any, bool) {
	out := make([]any, 0, len(msgs))
	changed := false
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			out = append(out, m)
			continue
		}
		role, _ := msg["role"].(string)
		// Some OpenAI-compatible providers deserialize `reasoning` and
		// `reasoning_content` as aliases of one field. When an assistant
		// message carries both, keep the explicit canonical `reasoning_content`
		// and drop only the colliding string `reasoning`. Structured reasoning
		// (map/array) is preserved, and a standalone `reasoning` is untouched.
		if role == "assistant" {
			if _, isStr := msg["reasoning"].(string); isStr {
				if _, hasRC := msg["reasoning_content"]; hasRC {
					msg = shallowCopy(msg)
					delete(msg, "reasoning")
					changed = true
				}
			}
		}
		if opts.StrictReasoningRemoving && role == "assistant" {
			copied := false
			for _, key := range []string{"reasoning_content", "reasoning", "reasoning_details"} {
				if _, has := msg[key]; has {
					if !copied {
						msg = shallowCopy(msg)
						copied = true
					}
					delete(msg, key)
					changed = true
				}
			}
		}
		if role == "developer" {
			msg = shallowCopy(msg)
			msg["role"] = "system"
			role = "system"
			changed = true
		}
		// A tool turn keeps its own shape, and an assistant turn with tool
		// calls keeps its tool_calls — both are the OpenAI contract, and
		// upstream keeps them as-is for the same reason.
		if role == "tool" {
			if opts.FlattenContent {
				if parts, ok := msg["content"].([]any); ok {
					msg = shallowCopy(msg)
					msg["content"] = flattenContentParts(parts)
					changed = true
				}
			}
			out = append(out, msg)
			continue
		}
		if role == "assistant" {
			if _, has := msg["tool_calls"]; has {
				// The shortcut keeps the turn's tool_calls, not the blocks an
				// OpenAI provider cannot read. A Claude thinking block on the
				// same turn is still not a content part of the OpenAI wire: an
				// upstream that serves text parts only answers
				// 400 "only text content parts are supported" (opencode free
				// lane, litellm Custom_openaiException) and the whole turn —
				// tool calls included — is lost. Upstream's JS filter returns
				// such a turn untouched, so this is a deliberate divergence.
				if opts.FlattenContent {
					if parts, ok := msg["content"].([]any); ok {
						msg = shallowCopy(msg)
						msg["content"] = flattenContentParts(parts)
						changed = true
					}
					out = append(out, msg)
					continue
				}
				if parts, ok := msg["content"].([]any); ok {
					filtered, blocksChanged := filterContentBlocks(parts, opts)
					if blocksChanged {
						msg = shallowCopy(msg)
						msg["content"] = filtered
						changed = true
					}
				}
				out = append(out, msg)
				continue
			}
		}
		if _, ok := msg["content"].(string); ok {
			out = append(out, msg)
			continue
		}
		if parts, ok := msg["content"].([]any); ok {
			if opts.FlattenContent {
				msg = shallowCopy(msg)
				msg["content"] = flattenContentParts(parts)
				changed = true
				out = append(out, msg)
				continue
			}
			filtered, blocksChanged := filterContentBlocks(parts, opts)
			if blocksChanged {
				msg = shallowCopy(msg)
				msg["content"] = filtered
				changed = true
			}
			out = append(out, msg)
			continue
		}
		out = append(out, msg)
	}
	pruned, prunedChanged := pruneEmptyMessages(out)
	if prunedChanged {
		changed = true
	}
	if !changed {
		return msgs, false
	}
	return pruned, true
}

// filterContentBlocks keeps the blocks an OpenAI provider accepts and drops
// the thinking ones. A message whose content was emptied carries an empty
// text block instead, so the turn stays valid. The bool reports whether any
// block was dropped or rewritten.
func filterContentBlocks(parts []any, opts FilterOptions) ([]any, bool) {
	filtered := make([]any, 0, len(parts))
	changed := false
	for _, p := range parts {
		block, ok := p.(map[string]any)
		if !ok {
			changed = true
			continue
		}
		typ, _ := block["type"].(string)
		switch {
		case typ == claudeBlockThinking || typ == claudeBlockRedactedThinking:
			changed = true
			continue
		case validOpenAIContentTypes[typ]:
			stripped, strippedChanged := stripBlock(block, opts)
			if strippedChanged {
				changed = true
			}
			filtered = append(filtered, stripped)
		case typ == claudeBlockToolUse:
			changed = true
			continue
		case typ == claudeBlockToolResult:
			stripped, strippedChanged := stripBlock(block, opts)
			if strippedChanged {
				changed = true
			}
			filtered = append(filtered, stripped)
		default:
			changed = true
			continue
		}
	}
	if len(filtered) == 0 {
		filtered = append(filtered, map[string]any{"type": openaiBlockText, "text": ""})
		changed = true
	}
	return filtered, changed
}

// flattenContentParts joins the text blocks of an array content into a single
// string, matching upstream open-sse/translator/concerns/paramSupport.js
// STRIP_RULES for cloudflare-ai:
//
//	msg.content.map(b => (b && b.type === 'text' && typeof b.text === 'string') ? b.text : '').join('')
//
// Only blocks with type == "text" and a string text field contribute; others contribute nothing.
func flattenContentParts(parts []any) string {
	var sb strings.Builder
	for _, p := range parts {
		if block, ok := p.(map[string]any); ok {
			if typ, _ := block["type"].(string); typ == openaiBlockText {
				if text, ok := block["text"].(string); ok {
					sb.WriteString(text)
				}
			}
		}
	}
	return sb.String()
}

// pruneEmptyMessages drops the turns that carry no content, but never a tool
// turn or an assistant turn with tool_calls. The bool reports whether a turn
// was dropped.
//
// A body whose every turn carried nothing ends up with an empty message list;
// the JSON entry point reports that as ErrNoMessages, so the gateway can
// answer the client itself instead of forwarding an empty messages array the
// upstream answers with a 400.
func pruneEmptyMessages(msgs []any) ([]any, bool) {
	kept := msgs[:0]
	changed := false
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			kept = append(kept, m)
			continue
		}
		role, _ := msg["role"].(string)
		if role == "tool" {
			kept = append(kept, m)
			continue
		}
		if role == "assistant" {
			if _, has := msg["tool_calls"]; has {
				kept = append(kept, m)
				continue
			}
		}
		switch content := msg["content"].(type) {
		case string:
			if strings.TrimSpace(content) != "" {
				kept = append(kept, m)
			} else {
				changed = true
			}
		case []any:
			keep := false
			for _, p := range content {
				block, ok := p.(map[string]any)
				if !ok {
					continue
				}
				typ, _ := block["type"].(string)
				if typ == openaiBlockText {
					if s, _ := block["text"].(string); strings.TrimSpace(s) != "" {
						keep = true
						break
					}
				} else {
					keep = true
					break
				}
			}
			if keep {
				kept = append(kept, m)
			} else {
				changed = true
			}
		default:
			// A non-tool turn (and an assistant turn without tool_calls) with nil or
			// missing content fails strict validators such as Command Code's Provider
			// API; drop it like an empty string.
			if content == nil {
				changed = true
			} else {
				kept = append(kept, m)
			}
		}
	}
	return kept, changed
}

// normalizeTools converts the tool declarations to the OpenAI shape and drops
// an empty tool list, which some providers reject. The bool reports whether
// the tool list changed.
func normalizeTools(body map[string]any, opts FilterOptions) bool {
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) == 0 {
		if ok {
			delete(body, "tools")
			return true
		}
		return false
	}
	norm := make([]any, 0, len(tools))
	changed := false
	for _, t := range tools {
		tool, ok := t.(map[string]any)
		if !ok {
			norm = append(norm, t)
			continue
		}
		if tool["type"] == openaiBlockFunction {
			if _, has := tool["function"]; has {
				if !opts.PreserveCacheControl {
					if _, had := tool["cache_control"]; had {
						delete(tool, "cache_control")
						changed = true
					}
				}
				norm = append(norm, tool)
				continue
			}
		}
		if name, _ := tool["name"].(string); name != "" {
			// A Claude tool carries its cache_control marker beside the
			// function; the normalized shape has to keep it there or a marker
			// the provider preserves is lost before it reaches the wire
			// (upstream OmniRoute #19755 parity).
			cc := tool["cache_control"]
			if !opts.PreserveCacheControl {
				cc = nil
			}
			if _, has := tool["input_schema"]; has {
				fn := openAIToolFunction(name, stringField(tool, "description"), parametersField(tool, "input_schema"))
				if cc != nil {
					fn["cache_control"] = cc
				}
				norm = append(norm, fn)
				changed = true
				continue
			}
			if _, has := tool["description"]; has {
				fn := openAIToolFunction(name, stringField(tool, "description"),
					map[string]any{"type": "object", "properties": map[string]any{}})
				if cc != nil {
					fn["cache_control"] = cc
				}
				norm = append(norm, fn)
				changed = true
				continue
			}
		}
		if decls, ok := tool["functionDeclarations"].([]any); ok {
			for _, d := range decls {
				fn, ok := d.(map[string]any)
				if !ok {
					continue
				}
				name, _ := fn["name"].(string)
				norm = append(norm, openAIToolFunction(name, stringField(fn, "description"), parametersField(fn, "parameters")))
			}
			changed = true
			continue
		}
		norm = append(norm, tool)
	}
	if !changed {
		return false
	}
	body["tools"] = norm
	return true
}

// normalizeToolChoice converts the Claude tool_choice shape to the OpenAI one.
// The bool reports whether the choice changed.
func normalizeToolChoice(body map[string]any) bool {
	choice, ok := body["tool_choice"].(map[string]any)
	if !ok {
		return false
	}
	typ, _ := choice["type"].(string)
	switch typ {
	case "auto":
		body["tool_choice"] = "auto"
		return true
	case "any":
		body["tool_choice"] = "required"
		return true
	case "none":
		body["tool_choice"] = "none"
		return true
	case "tool", openaiBlockFunction:
		// Flat Responses API shape: {"type": "function", "name": "search"}
		// (or Claude-shaped {"type": "tool", "name": ...}). OpenAI Chat wants
		// the nested {"type": "function", "function": {"name": ...}}. A choice
		// that already carries a "function" map is left untouched.
		if _, ok := choice["function"].(map[string]any); ok {
			return false
		}
		if name, _ := choice["name"].(string); name != "" {
			body["tool_choice"] = map[string]any{
				"type":     openaiBlockFunction,
				"function": map[string]any{"name": name},
			}
			return true
		}
	}
	return false
}
