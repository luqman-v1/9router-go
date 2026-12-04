package translator

import (
	json "encoding/json/v2"
)

// decloakContentBlockStart is the shared implementation that restores the
// original tool name on a parsed Claude content_block_start event with
// content_block.type == "tool_use". It never mutates the input map. The
// boolean reports whether a tool name was actually rewritten.
func decloakContentBlockStart(event map[string]any, toolNameMap map[string]string) (map[string]any, bool) {
	if len(toolNameMap) == 0 || event == nil {
		return event, false
	}
	if event["type"] != "content_block_start" {
		return event, false
	}
	block, ok := event["content_block"].(map[string]any)
	if !ok || block == nil || block["type"] != "tool_use" {
		return event, false
	}
	name, ok := block["name"].(string)
	if !ok || name == "" {
		return event, false
	}
	original, found := toolNameMap[name]
	if !found {
		return event, false
	}
	blockCopy := make(map[string]any, len(block))
	for k, v := range block {
		blockCopy[k] = v
	}
	blockCopy["name"] = original
	eventCopy := make(map[string]any, len(event))
	for k, v := range event {
		eventCopy[k] = v
	}
	eventCopy["content_block"] = blockCopy
	return eventCopy, true
}

// DecloakStreamChunk restores original tool names in streamed Claude SSE event chunks.
// Specifically handles "content_block_start" events with content_block.type == "tool_use".
func DecloakStreamChunk(chunkBytes []byte, toolNameMap map[string]string) []byte {
	if len(toolNameMap) == 0 || len(chunkBytes) == 0 {
		return chunkBytes
	}

	var raw map[string]any
	if err := json.Unmarshal(chunkBytes, &raw); err != nil {
		return chunkBytes
	}

	out, changed := decloakContentBlockStart(raw, toolNameMap)
	if !changed {
		return chunkBytes
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return chunkBytes
	}
	return encoded
}

// DecloakClaudeStreamEvent restores the original tool name on parsed Claude content_block_start event.
func DecloakClaudeStreamEvent(event map[string]any, toolNameMap map[string]string) map[string]any {
	out, _ := decloakContentBlockStart(event, toolNameMap)
	return out
}
