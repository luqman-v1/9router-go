package headroom

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// validateMessagesPreserved verifies that candidate messages preserve all inviolable structural
// regions: message count, role ordering, tool call IDs, function signatures, thinking blocks, and images.
func validateMessagesPreserved(srcMsgs, candMsgs []any) bool {
	if len(candMsgs) != len(srcMsgs) {
		return false
	}

	for i := range srcMsgs {
		src, ok1 := srcMsgs[i].(map[string]any)
		cand, ok2 := candMsgs[i].(map[string]any)
		if !ok1 || !ok2 {
			return false
		}

		// 1. Role preservation
		if fmt.Sprintf("%v", src["role"]) != fmt.Sprintf("%v", cand["role"]) {
			return false
		}

		// 2. Tool call ID preservation
		if src["tool_call_id"] != nil || cand["tool_call_id"] != nil {
			if fmt.Sprintf("%v", src["tool_call_id"]) != fmt.Sprintf("%v", cand["tool_call_id"]) {
				return false
			}
		}

		// 3. Tool calls preservation
		srcTC, srcHasTC := src["tool_calls"].([]any)
		candTC, candHasTC := cand["tool_calls"].([]any)
		if srcHasTC != candHasTC {
			return false
		}
		if srcHasTC {
			if len(srcTC) != len(candTC) {
				return false
			}
			for j := range srcTC {
				sCall, sOk := srcTC[j].(map[string]any)
				cCall, cOk := candTC[j].(map[string]any)
				if !sOk || !cOk {
					return false
				}
				if fmt.Sprintf("%v", sCall["id"]) != fmt.Sprintf("%v", cCall["id"]) {
					return false
				}
				if fmt.Sprintf("%v", sCall["type"]) != fmt.Sprintf("%v", cCall["type"]) {
					return false
				}
				sFn, _ := sCall["function"].(map[string]any)
				cFn, _ := cCall["function"].(map[string]any)
				if sFn == nil || cFn == nil {
					return false
				}
				if fmt.Sprintf("%v", sFn["name"]) != fmt.Sprintf("%v", cFn["name"]) {
					return false
				}
				if fmt.Sprintf("%v", sFn["arguments"]) != fmt.Sprintf("%v", cFn["arguments"]) {
					return false
				}
			}
		}

		// 4. Reasoning & Thinking fields preservation
		for _, key := range []string{"reasoning_content", "thought", "thought_signature", "thoughtSignature"} {
			if src[key] != nil || cand[key] != nil {
				if fmt.Sprintf("%v", src[key]) != fmt.Sprintf("%v", cand[key]) {
					return false
				}
			}
		}

		// 5. Content structure and protected blocks preservation
		if !validateContentBlocks(src["content"], cand["content"]) {
			return false
		}
	}

	return true
}

// validateContentBlocks ensures non-text blocks (thinking, images, tools) are preserved verbatim.
func validateContentBlocks(srcContent, candContent any) bool {
	if srcContent == nil && candContent == nil {
		return true
	}
	if srcContent == nil {
		return candContent == "" || candContent == nil
	}

	// Case A: string content
	if _, ok := srcContent.(string); ok {
		_, cOk := candContent.(string)
		return cOk
	}

	// Case B: array of content blocks
	srcArr, ok := srcContent.([]any)
	if !ok {
		// Non-array and non-string: fallback to exact equality
		return reflect.DeepEqual(srcContent, candContent)
	}

	candArr, cOk := candContent.([]any)
	if !cOk || len(srcArr) != len(candArr) {
		return false
	}

	for k := range srcArr {
		sBlock, sOk := srcArr[k].(map[string]any)
		cBlock, cOk := candArr[k].(map[string]any)
		if !sOk || !cOk {
			if !reflect.DeepEqual(srcArr[k], candArr[k]) {
				return false
			}
			continue
		}

		sType := fmt.Sprintf("%v", sBlock["type"])
		cType := fmt.Sprintf("%v", cBlock["type"])
		if sType != cType {
			return false
		}

		switch sType {
		case "thinking", "redacted_thinking":
			if !reflect.DeepEqual(sBlock, cBlock) {
				return false
			}
		case "image", "image_url", "document", "inlineData":
			if !reflect.DeepEqual(sBlock, cBlock) {
				return false
			}
		case "tool_use":
			if fmt.Sprintf("%v", sBlock["id"]) != fmt.Sprintf("%v", cBlock["id"]) ||
				fmt.Sprintf("%v", sBlock["name"]) != fmt.Sprintf("%v", cBlock["name"]) {
				return false
			}
			if !reflect.DeepEqual(sBlock["input"], cBlock["input"]) {
				return false
			}
		case "tool_result":
			if fmt.Sprintf("%v", sBlock["tool_use_id"]) != fmt.Sprintf("%v", cBlock["tool_use_id"]) {
				return false
			}
			if fmt.Sprintf("%v", sBlock["is_error"]) != fmt.Sprintf("%v", cBlock["is_error"]) {
				return false
			}
			if !validateContentBlocks(sBlock["content"], cBlock["content"]) {
				return false
			}
		case "text":
			sText, _ := sBlock["text"].(string)
			cText, _ := cBlock["text"].(string)
			// A block that had text and comes back empty is a deletion dressed as
			// a compression. Checking only for nil let "" through.
			if sText != "" && cText == "" {
				return false
			}
		default:
			if !reflect.DeepEqual(sBlock, cBlock) {
				return false
			}
		}
	}

	return true
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	default:
		return 0, false
	}
}
