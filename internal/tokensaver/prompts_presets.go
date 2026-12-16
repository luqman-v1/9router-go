package tokensaver

import json "encoding/json/v2"

// PromptPair is one example user/assistant turn a custom-prompt preset
// prepends to the conversation, ahead of the original messages.
type PromptPair struct {
	User      string
	Assistant string
}

// InjectPromptPairs prepends a preset's example turns to the conversation:
// the Claude messages[], the Responses input[] items and the OpenAI Chat
// messages[] lanes, in that dispatch order. It returns the body unchanged
// and false when there is no pair to prepend, no message lane, a continued
// session whose first turn must stay its own, or pairs already in place.
func InjectPromptPairs(body []byte, pairs []PromptPair, claudeNative bool) ([]byte, bool) {
	if len(pairs) == 0 {
		return body, false
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		return body, false
	}
	if req["previous_response_id"] != nil || req["conversation"] != nil {
		return body, false
	}
	switch {
	case claudeNative || req["system"] != nil:
		return prependPairTurns(body, req, "messages", pairs, chatPairTurn)
	case toMessageArray(req["input"]) != nil:
		return prependPairTurns(body, req, "input", pairs, responsesPairTurn)
	case toMessageArray(req["messages"]) != nil:
		return prependPairTurns(body, req, "messages", pairs, chatPairTurn)
	}
	return body, false
}

// pairTurn builds one example turn in the shape its lane speaks.
type pairTurn func(role, text string) map[string]any

func chatPairTurn(role, text string) map[string]any {
	return map[string]any{"role": role, "content": text}
}

func responsesPairTurn(role, text string) map[string]any {
	block := "input_text"
	if role == "assistant" {
		block = "output_text"
	}
	return map[string]any{"type": "message", "role": role, "content": []any{map[string]any{"type": block, "text": text}}}
}

// prependPairTurns writes the example turns after the lane's leading
// system/developer turns and ahead of its original turns. Every refusal
// hands the original body back untouched: the saver fails open, so a lane
// that cannot take the pairs dispatches exactly as it arrived.
func prependPairTurns(body []byte, req map[string]any, key string, pairs []PromptPair, turn pairTurn) ([]byte, bool) {
	arr := toMessageArray(req[key])
	if arr == nil {
		return body, false
	}
	start := 0
	for start < len(arr) {
		m, ok := arr[start].(map[string]any)
		if !ok || !isSystemRole(m["role"]) {
			break
		}
		start++
	}
	if start >= len(arr) || turnIsToolResult(arr[start]) {
		return body, false
	}
	var prefix []any
	for _, p := range pairs {
		prefix = append(prefix, turn("user", p.User), turn("assistant", p.Assistant))
	}
	if pairsAlreadyPresent(arr[start:], prefix) {
		return body, false
	}
	out := make([]any, 0, len(arr)+len(prefix))
	out = append(out, arr[:start]...)
	out = append(out, prefix...)
	out = append(out, arr[start:]...)
	req[key] = out
	next, err := json.Marshal(req, json.Deterministic(true))
	if err != nil {
		return body, false
	}
	return next, true
}

// pairsAlreadyPresent reports whether the original turns already open with
// the example turns. They are shared by fallback attempts, so a second pass
// must add nothing.
func pairsAlreadyPresent(arr, prefix []any) bool {
	if len(arr) < len(prefix) {
		return false
	}
	for i, want := range prefix {
		em, ok := arr[i].(map[string]any)
		if !ok {
			return false
		}
		wm := want.(map[string]any)
		role, _ := em["role"].(string)
		wantRole, _ := wm["role"].(string)
		if role != wantRole || pairTurnText(em) != pairTurnText(wm) {
			return false
		}
	}
	return true
}

// pairTurnText flattens a turn's text: a lane carries it either as a string
// content or as one content block.
func pairTurnText(m map[string]any) string {
	if s, ok := m["content"].(string); ok {
		return s
	}
	blocks := toMessageArray(m["content"])
	if len(blocks) == 1 {
		if bm, ok := blocks[0].(map[string]any); ok {
			if s, ok := bm["text"].(string); ok {
				return s
			}
		}
	}
	return ""
}

// turnIsToolResult reports whether a turn leads with a tool result, which
// cannot follow the example turns in any of the three formats.
func turnIsToolResult(turn any) bool {
	m, _ := turn.(map[string]any)
	if role, _ := m["role"].(string); role == "tool" {
		return true
	}
	if typ, _ := m["type"].(string); typ == "function_call_output" || typ == "custom_tool_call_output" {
		return true
	}
	blocks := toMessageArray(m["content"])
	if len(blocks) == 0 {
		return false
	}
	bm, ok := blocks[0].(map[string]any)
	if !ok {
		return false
	}
	typ, _ := bm["type"].(string)
	return typ == "tool_result"
}
