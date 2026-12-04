package translator

import (
	json "encoding/json/v2"
	"strings"
)

// emptyToolInput reports whether a tool_use block carries no arguments. A call
// with none cannot be answered: Claude clients validate the call against the
// tool schema and reject a missing required field.
func emptyToolInput(input any) bool {
	switch v := input.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case string:
		switch strings.TrimSpace(v) {
		case "", "{}", "null":
			return true
		}
	}
	return false
}

// dropArgumentlessToolUses removes tool_use blocks that carry no arguments when
// another call to the same tool in this conversation does carry them, recording
// each removed id in droppedIDs so the paired tool_result goes with it.
//
// A tool that is only ever called bare — TodoWrite with an empty list, a
// list-everything helper — never matches, so its calls survive untouched.
func dropArgumentlessToolUses(messages []any, droppedIDs map[string]bool, changed *bool, drops *sanitizeDrops) {
	withArgs := make(map[string]bool)
	for _, mRaw := range messages {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				continue
			}
			if bType, _ := block["type"].(string); bType != "tool_use" {
				continue
			}
			name, _ := block["name"].(string)
			if name != "" && !emptyToolInput(block["input"]) {
				withArgs[name] = true
			}
		}
	}
	if len(withArgs) == 0 {
		return
	}

	for _, mRaw := range messages {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(blocks))
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				kept = append(kept, bRaw)
				continue
			}
			if bType, _ := block["type"].(string); bType == "tool_use" {
				name, _ := block["name"].(string)
				if withArgs[name] && emptyToolInput(block["input"]) {
					if id, _ := block["id"].(string); id != "" {
						droppedIDs[id] = true
					}
					drops.add("block:tool_use")
					*changed = true
					continue
				}
			}
			kept = append(kept, bRaw)
		}
		if len(kept) != len(blocks) {
			msgMap["content"] = kept
		}
	}
}

// dropToolResultsForIDs removes tool_result blocks whose tool_use_id names a
// call that is no longer in the conversation. Returns whether anything changed.
func dropToolResultsForIDs(messages []any, droppedIDs map[string]bool, drops *sanitizeDrops) bool {
	if len(droppedIDs) == 0 {
		return false
	}
	changed := false
	for _, mRaw := range messages {
		msgMap, ok := mRaw.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}
		kept := make([]any, 0, len(blocks))
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				kept = append(kept, bRaw)
				continue
			}
			if bType, _ := block["type"].(string); bType == "tool_result" || bType == "web_search_tool_result" {
				toolUseID, _ := block["tool_use_id"].(string)
				if droppedIDs[toolUseID] {
					drops.add("block:" + bType)
					changed = true
					continue
				}
			}
			kept = append(kept, bRaw)
		}
		if len(kept) != len(blocks) {
			msgMap["content"] = kept
		}
	}
	return changed
}

// DropArgumentlessToolCalls applies the argumentless-call rule to a Claude body
// headed for a non-Claude lane, where SanitizeClaudePassthrough does not run.
func DropArgumentlessToolCalls(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	messagesRaw, ok := req["messages"].([]any)
	if !ok || len(messagesRaw) == 0 {
		return body
	}
	droppedIDs := make(map[string]bool)
	changed := false
	dropArgumentlessToolUses(messagesRaw, droppedIDs, &changed, nil)
	if dropToolResultsForIDs(messagesRaw, droppedIDs, nil) {
		changed = true
	}
	if !changed {
		return body
	}
	if filtered, dropped := DropNonContentfulClaudeMessages(messagesRaw, ClaudeIntentionalPrefill(body)); dropped {
		messagesRaw = filtered
		req["messages"] = messagesRaw
	}
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// applyInlineToolEdits replays a client's mid-conversation tool changes
// (inline-tools: tool_addition / tool_removal blocks) into the outgoing tool
// list, then removes those blocks from the history.
//
// A Chat-format upstream reads tools only from the `tools` field. Without this
// replay a tool the client loaded later reaches the model as a bare name: it
// answers with an empty call — {"command"} missing — and the client rejects the
// turn ("The required parameter command is missing") and retries the same
// request, so the loop costs a full prompt each round.
func applyInlineToolEdits(body []byte) []byte {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body
	}
	msgs, ok := req["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return body
	}
	tools, _ := req["tools"].([]any)
	added := make(map[string]map[string]any)
	var addedOrder []string
	removed := make(map[string]bool)
	changed := false
	kept := make([]any, 0, len(msgs))
	for _, mRaw := range msgs {
		msg, ok := mRaw.(map[string]any)
		if !ok {
			kept = append(kept, mRaw)
			continue
		}
		blocks, ok := msg["content"].([]any)
		if !ok {
			kept = append(kept, mRaw)
			continue
		}
		keptBlocks := make([]any, 0, len(blocks))
		for _, bRaw := range blocks {
			block, ok := bRaw.(map[string]any)
			if !ok {
				keptBlocks = append(keptBlocks, bRaw)
				continue
			}
			switch bType, _ := block["type"].(string); bType {
			case "tool_addition":
				changed = true
				def, _ := block["tool"].(map[string]any)
				name, _ := def["name"].(string)
				if name == "" {
					continue
				}
				// Claude shape: the typed conversion that follows wraps these
				// into the Chat `{type:"function",function:{…}}` form.
				claudeTool := map[string]any{"name": name}
				if desc, _ := def["description"].(string); desc != "" {
					claudeTool["description"] = desc
				}
				params := def["input_schema"]
				if params == nil {
					params = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				claudeTool["input_schema"] = params
				if _, seen := added[name]; !seen {
					addedOrder = append(addedOrder, name)
				}
				added[name] = claudeTool
			case "tool_removal":
				changed = true
				if name, _ := block["name"].(string); name != "" {
					removed[name] = true
				}
			default:
				keptBlocks = append(keptBlocks, bRaw)
			}
		}
		if len(keptBlocks) == 0 {
			continue
		}
		msg["content"] = keptBlocks
		kept = append(kept, msg)
	}
	if !changed {
		return body
	}
	out := make([]any, 0, len(tools)+len(added))
	for _, tRaw := range tools {
		tool, ok := tRaw.(map[string]any)
		if !ok {
			out = append(out, tRaw)
			continue
		}
		name, _ := tool["name"].(string)
		if removed[name] {
			continue
		}
		if repl, ok := added[name]; ok {
			out = append(out, repl)
			delete(added, name)
			continue
		}
		out = append(out, tRaw)
	}
	for _, name := range addedOrder {
		if repl, ok := added[name]; ok {
			out = append(out, repl)
		}
	}
	req["messages"] = kept
	if len(out) > 0 {
		req["tools"] = out
	} else {
		delete(req, "tools")
	}
	updated, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return updated
}
