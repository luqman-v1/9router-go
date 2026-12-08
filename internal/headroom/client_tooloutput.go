package headroom

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"strconv"
	"strings"
)

// toolOutputMaxDepth bounds native tool-output traversal
// (HEADROOM_TOOL_OUTPUT_MAX_DEPTH upstream).
const toolOutputMaxDepth = 8

// toolOutputTarget is one projected leaf: the container that receives the
// shorter text back, and the original text the compressor was given.
type toolOutputTarget struct {
	container any
	key       string
	text      string
}

// toolOutputProjection pairs the temporary OpenAI tool messages projected out
// of a native body with the leaves they came from.
type toolOutputProjection struct {
	messages []any
	targets  []toolOutputTarget
}

// compressNativeToolOutputs handles bodies that keep tool results outside
// OpenAI messages. Upstream a440ef43 covers the Responses envelope plus the
// Gemini/Gemini CLI/Vertex/Antigravity ones; in this port only Responses-native
// client bodies reach the compressor, so only that branch exists here. Only
// plain-text leaves are projected into temporary OpenAI tool messages,
// compressed, and written back: JSON payloads, images, reasoning items,
// thought signatures, call ids/arguments and instructions keep their native
// format.
func (c *HeadroomClient) compressNativeToolOutputs(ctx context.Context, reqMap map[string]any, model string, timeoutMs int, body []byte) ([]byte, bool, error) {
	proj := collectNativeToolOutputText(reqMap)
	if proj == nil || len(proj.messages) == 0 {
		return body, false, nil
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if model == "" {
		if m, ok := reqMap["model"].(string); ok {
			model = m
		}
	}

	// The native path compresses its projected leaves the same way the message
	// path does: the built-in engine when it is the selected one, the external
	// proxy otherwise. Without this branch a body whose tool output lives
	// outside the messages array silently skips compression entirely whenever
	// the built-in engine is active, which is the default.
	if c.useBuiltin {
		next, did := c.compressNativeBuiltin(proj, reqMap, body)
		return next, did, nil
	}
	respMsgs, _, ok := c.callCompress(ctx, proj.messages, model, timeoutMs)
	if !ok {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return body, false, nil
	}
	updates := applyToolOutputText(proj, respMsgs)
	if updates == 0 {
		return body, false, nil
	}

	newBody, err := json.Marshal(reqMap)
	if err != nil {
		return body, false, nil
	}
	// Every write-back is strictly shorter than its source, so the committed
	// body can only shrink.
	if len(newBody) >= len(body) {
		return body, false, nil
	}
	return newBody, true, nil
}

// collectNativeToolOutputText projects a native body's eligible tool-output
// leaves. Like upstream, Responses bodies are only projected when they carry
// non-message items — the case the message round-trip refuses — and only
// function_call_output outputs are eligible.
func collectNativeToolOutputText(reqMap map[string]any) *toolOutputProjection {
	input, ok := reqMap["input"].([]any)
	if !ok {
		return nil
	}
	hasNativeItem := false
	for _, item := range input {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		if t, isStr := m["type"].(string); isStr && t != "message" {
			hasNativeItem = true
			break
		}
	}
	if !hasNativeItem {
		return nil
	}

	proj := &toolOutputProjection{}
	for _, item := range input {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		if t, _ := m["type"].(string); t == "function_call_output" {
			visitToolOutputText(proj, m, "output", 0)
		}
	}
	return proj
}

// visitToolOutputText walks one container slot. Strings become projection
// leaves unless they parse as JSON; arrays are walked element-wise; objects
// are entered only through their known text fields and only while they are
// plain text containers ("text", "input_text").
func visitToolOutputText(proj *toolOutputProjection, container any, key string, depth int) {
	if depth > toolOutputMaxDepth {
		return
	}
	switch c := container.(type) {
	case map[string]any:
		value, present := c[key]
		if !present || value == nil {
			return
		}
		visitToolOutputValue(proj, c, key, value, depth)
	case []any:
		idx, err := strconv.Atoi(key)
		if err != nil || idx < 0 || idx >= len(c) {
			return
		}
		visitToolOutputValue(proj, c, key, c[idx], depth)
	}
}

func visitToolOutputValue(proj *toolOutputProjection, container any, key string, value any, depth int) {
	switch v := value.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return
		}
		var probe any
		if json.Unmarshal([]byte(v), &probe) == nil {
			return
		}
		proj.messages = append(proj.messages, map[string]any{
			"role":         "tool",
			"tool_call_id": fmt.Sprintf("headroom-tool-%d", len(proj.messages)),
			"content":      v,
		})
		proj.targets = append(proj.targets, toolOutputTarget{container: container, key: key, text: v})
	case []any:
		for i := range v {
			visitToolOutputText(proj, v, strconv.Itoa(i), depth+1)
		}
	case map[string]any:
		if t, isStr := v["type"].(string); isStr && t != "text" && t != "input_text" {
			return
		}
		for _, field := range []string{"result", "output", "content", "text"} {
			if _, has := v[field]; has {
				visitToolOutputText(proj, v, field, depth+1)
			}
		}
	}
}

// applyToolOutputText validates the compressor's response against the
// projection: count, roles, tool_call_ids and string contents must line up,
// and a leaf that comes back empty or longer is not written. It returns the
// number of leaves updated, or -1 when the response does not match at all.
func applyToolOutputText(proj *toolOutputProjection, respMessages []any) int {
	if len(respMessages) != len(proj.messages) {
		return -1
	}
	type writeBack struct {
		target toolOutputTarget
		text   string
	}
	var updates []writeBack
	for i, raw := range respMessages {
		m, isMap := raw.(map[string]any)
		if !isMap {
			return -1
		}
		if role, _ := m["role"].(string); role != "tool" {
			return -1
		}
		projMsg := proj.messages[i].(map[string]any)
		if fmt.Sprintf("%v", m["tool_call_id"]) != fmt.Sprintf("%v", projMsg["tool_call_id"]) {
			return -1
		}
		content, isStr := m["content"].(string)
		if !isStr {
			return -1
		}
		if strings.TrimSpace(content) != "" && len(content) < len(proj.targets[i].text) {
			updates = append(updates, writeBack{target: proj.targets[i], text: content})
		}
	}
	for _, u := range updates {
		switch c := u.target.container.(type) {
		case map[string]any:
			c[u.target.key] = u.text
		case []any:
			if idx, err := strconv.Atoi(u.target.key); err == nil && idx >= 0 && idx < len(c) {
				c[idx] = u.text
			}
		}
	}
	return len(updates)
}
