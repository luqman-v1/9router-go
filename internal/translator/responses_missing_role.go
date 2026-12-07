package translator

import (
	"errors"
	"fmt"
)

// ErrMissingMessageRole reports a Responses input item that carries no role.
// Bridging it to Chat Completions forwards an empty role upstream and the
// request is rejected there, so the gateway refuses it locally instead.
var ErrMissingMessageRole = errors.New("missing message role")

// rejectResponsesMissingRole fails a Responses request whose input holds a
// message item with no role. Only the array form is walked: a string input
// becomes a user message and any other shape is left unconverted.
func rejectResponsesMissingRole(rawInput any) error {
	items, ok := rawInput.([]any)
	if !ok {
		return nil
	}
	for i, item := range items {
		if responsesItemLacksRole(item) {
			return fmt.Errorf("%w: Missing required parameter: 'input[%d].role'", ErrMissingMessageRole, i)
		}
	}
	return nil
}

// responsesItemLacksRole mirrors LiteLLM's _is_message_without_role (merged
// commit 0b1cab258843958ba93fe62a28bde2894b8fec8f): an item is malformed when
// its role is missing, null or empty and it is either a typed message, or a
// typeless item carrying content. Typed tool calls, tool results, reasoning
// items and Droid's role-only items all keep their existing handling.
func responsesItemLacksRole(item any) bool {
	fields, ok := item.(map[string]any)
	if !ok {
		return false
	}
	if role, present := fields["role"]; present && role != nil {
		if text, isText := role.(string); !isText || text != "" {
			return false
		}
	}
	itemType, hasType := fields["type"]
	if hasType && itemType != nil {
		text, isText := itemType.(string)
		return isText && text == responsesItemMessage
	}
	_, hasContent := fields["content"]
	return hasContent
}
