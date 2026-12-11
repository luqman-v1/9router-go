package acp

import (
	"encoding/json"
	"strings"
)

// SessionUpdate is the ACP notification payload relevant to streaming.
type SessionUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	Content       struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StopReason string `json:"stopReason"`
	ToolCallID string `json:"toolCallId"`
	Title      string `json:"title"`
	RawInput   any    `json:"rawInput"`
}

// UpdateKind classifies an ACP update for the executor.
type UpdateKind int

const (
	UpdateIgnore UpdateKind = iota
	UpdateText
	UpdateThinking
	UpdateToolCall
	UpdateDone
	UpdateError
)

// ParseUpdate interprets a session/update notification. It tolerates both the
// flat and the nested (params.update.sessionUpdate) shapes seen across ACP
// implementations.
func ParseUpdate(raw json.RawMessage) (kind UpdateKind, text string, update SessionUpdate, err error) {
	var outer struct {
		Update  json.RawMessage `json:"update"`
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
		Message string          `json:"message"`
	}
	if err = json.Unmarshal(raw, &outer); err != nil {
		return UpdateIgnore, "", update, err
	}
	payload := raw
	if len(outer.Update) > 0 {
		payload = outer.Update
	}
	if err = json.Unmarshal(payload, &update); err != nil {
		return UpdateIgnore, "", update, err
	}
	typ := update.SessionUpdate
	if typ == "" {
		typ = outer.Type
	}
	switch typ {
	case "agent_message_chunk", "message_delta", "text_delta", "content_delta":
		return UpdateText, update.Content.Text, update, nil
	case "agent_thought_chunk", "thought_delta":
		return UpdateThinking, update.Content.Text, update, nil
	case "tool_call", "tool_call_update":
		return UpdateToolCall, "", update, nil
	case "message_stop", "stop", "done":
		return UpdateDone, "", update, nil
	case "error":
		return UpdateError, outer.Message, update, nil
	default:
		return UpdateIgnore, "", update, nil
	}
}

// FinalResult extracts text and stopReason from a session/prompt response.
func FinalResult(raw json.RawMessage) (text, stopReason string) {
	var result struct {
		StopReason string `json:"stopReason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return "", ""
	}
	var out strings.Builder
	for _, c := range result.Content {
		if c.Type == "text" {
			out.WriteString(c.Text)
		}
	}
	return out.String(), result.StopReason
}
