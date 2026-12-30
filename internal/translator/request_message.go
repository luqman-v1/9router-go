package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
)

func convertClaudeMessage(msg ClaudeMessage, preserveCacheControl bool) ([]OpenAIMessage, error) {
	if msg.Role == "system" {
		var contentStr string
		if err := json.Unmarshal(msg.Content, &contentStr); err == nil {
			rem := systemReminderText(contentStr)
			if rem != "" {
				return []OpenAIMessage{{Role: "user", Content: rem}}, nil
			}
			return nil, nil
		}

		var singleBlock ClaudeContentBlock
		if err := json.Unmarshal(msg.Content, &singleBlock); err == nil && singleBlock.Text != "" {
			rem := systemReminderText(singleBlock.Text)
			if rem != "" {
				return []OpenAIMessage{{Role: "user", Content: rem}}, nil
			}
			return nil, nil
		}

		var contentBlocks []ClaudeContentBlock
		if err := json.Unmarshal(msg.Content, &contentBlocks); err == nil {
			var textParts []string
			for _, block := range contentBlocks {
				if block.Type == "text" && block.Text != "" {
					textParts = append(textParts, block.Text)
				}
			}
			rem := systemReminderText(strings.Join(textParts, "\n"))
			if rem != "" {
				return []OpenAIMessage{{Role: "user", Content: rem}}, nil
			}
		}
		return nil, nil
	}

	role := "user"
	if msg.Role == "assistant" {
		role = "assistant"
	}

	var simpleContent string
	if err := json.Unmarshal(msg.Content, &simpleContent); err == nil {
		if role == "user" && strings.TrimSpace(simpleContent) == "" {
			return nil, nil
		}
		return []OpenAIMessage{{Role: role, Content: simpleContent}}, nil
	}

	var blocks []ClaudeContentBlock
	var singleBlock ClaudeContentBlock
	if err := json.Unmarshal(msg.Content, &singleBlock); err == nil && (singleBlock.Type != "" || singleBlock.Text != "") {
		blocks = []ClaudeContentBlock{singleBlock}
	} else if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return nil, err
	}

	var textParts []OpenAIContentBlock
	var toolCalls []OpenAIToolCall
	var toolResults []OpenAIMessage
	var reasoningContent string

	for _, block := range blocks {
		switch block.Type {
		case "text":
			tb := OpenAIContentBlock{
				Type: "text",
				Text: block.Text,
			}
			if preserveCacheControl && len(block.CacheControl) > 0 {
				tb.CacheControl = block.CacheControl
			}
			textParts = append(textParts, tb)
		case "thinking":
			if block.Thinking != "" {
				reasoningContent += block.Thinking
			}
		case "image":
			if block.Source != nil && block.Source.Type == "base64" {
				url := fmt.Sprintf("data:%s;base64,%s", block.Source.MediaType, block.Source.Data)
				textParts = append(textParts, OpenAIContentBlock{
					Type:     "image_url",
					ImageUrl: &OpenAIImageUrl{URL: url},
				})
			}
		case "document":
			if block.Source != nil && block.Source.Type == "base64" {
				url := fmt.Sprintf("data:%s;base64,%s", block.Source.MediaType, block.Source.Data)
				textParts = append(textParts, OpenAIContentBlock{
					Type: "file",
					File: &OpenAIFile{FileData: url},
				})
			}
		case "tool_use":
			toolCalls = append(toolCalls, OpenAIToolCall{
				ID:   block.ID,
				Type: "function",
				Function: OpenAIFunctionCall{
					Name:      block.Name,
					Arguments: string(block.Input),
				},
			})
		case "tool_result":
			var resultContent string
			var resultImages []OpenAIContentBlock
			var resultCacheControl jsontext.Value
			if err := json.Unmarshal(block.Content, &resultContent); err != nil {
				var contentArr []ClaudeContentBlock
				if err2 := json.Unmarshal(block.Content, &contentArr); err2 == nil {
					var parts []string
					for _, c := range contentArr {
						if c.Type == "text" {
							parts = append(parts, c.Text)
							if preserveCacheControl && len(c.CacheControl) > 0 {
								resultCacheControl = c.CacheControl
							}
						} else if c.Type == "image" && c.Source != nil && c.Source.Type == "base64" {
							mediaType := c.Source.MediaType
							if mediaType == "" {
								mediaType = "image/png"
							}
							resultImages = append(resultImages, OpenAIContentBlock{
								Type: "image_url",
								ImageUrl: &OpenAIImageUrl{
									URL: "data:" + mediaType + ";base64," + c.Source.Data,
								},
							})
						}
					}
					resultContent = strings.Join(parts, "\n")
				} else {
					resultContent = string(block.Content)
				}
			}
			toolResults = append(toolResults, OpenAIMessage{
				Role:       "tool",
				ToolCallID: block.ToolUseID,
				Content:    resultContent,
			})
			if len(resultImages) > 0 {
				imgText := OpenAIContentBlock{
					Type: "text",
					Text: fmt.Sprintf("[Image from tool result %s]", block.ToolUseID),
				}
				if resultCacheControl != nil {
					imgText.CacheControl = resultCacheControl
				}
				textParts = append(textParts, imgText)
				textParts = append(textParts, resultImages...)
			}
		}
	}

	var results []OpenAIMessage
	if len(toolResults) > 0 {
		results = append(results, toolResults...)
		if len(textParts) > 0 {
			results = append(results, OpenAIMessage{
				Role:    "user",
				Content: collapseTextParts(textParts),
			})
		}
		return results, nil
	}
	if len(toolCalls) > 0 {
		msg := OpenAIMessage{
			Role:             "assistant",
			ReasoningContent: reasoningContent,
			ToolCalls:        toolCalls,
		}
		if len(textParts) > 0 {
			msg.Content = collapseTextParts(textParts)
		}
		return []OpenAIMessage{msg}, nil
	}
	if len(textParts) > 0 {
		collapsed := collapseTextParts(textParts)
		if s, ok := collapsed.(string); ok && role == "user" && strings.TrimSpace(s) == "" {
			return nil, nil
		}
		return []OpenAIMessage{{
			Role:    role,
			Content: collapsed,
		}}, nil
	}
	if len(blocks) == 0 {
		if role == "user" {
			return nil, nil
		}
		return []OpenAIMessage{{Role: role, Content: ""}}, nil
	}
	return nil, nil
}
