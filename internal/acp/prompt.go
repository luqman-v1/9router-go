package acp

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ChatRequest is the subset of an OpenAI Chat Completions body the ACP
// adapter needs. Unknown fields are preserved in Raw for passthrough only.
type ChatRequest struct {
	Model     string          `json:"model"`
	Messages  []ChatMessage   `json:"messages"`
	Stream    bool            `json:"stream"`
	Tools     json.RawMessage `json:"tools,omitempty"`
	MaxTokens int             `json:"max_tokens,omitempty"`
}

// ChatMessage is one message of the OpenAI history.
type ChatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

// Text returns the message's textual content. The content is either a plain
// string or an array of {type:text,text:...} blocks.
func (m ChatMessage) Text() string {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Content, &blocks) == nil {
		var out strings.Builder
		for _, b := range blocks {
			if b.Type == "text" {
				out.WriteString(b.Text)
			}
		}
		return out.String()
	}
	return ""
}

// PromptBlock is one ACP content block.
type PromptBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// DefaultPreamble is prepended to every folded prompt. An ACP agent answers a
// turn with a status note and no further chunks on some prompts, leaving the
// client waiting forever with no answer. The preamble tells the agent to
// finish the answer in the same turn; it is protocol data for this gateway,
// not a user message.
const DefaultPreamble = `[9router gateway instruction]
Answer the request below directly and completely in THIS turn. Do not reply
with a status note such as "checking model and configuration in the
background" and do not defer the answer to a later message. Any progress
notice must be followed in the same turn by the actual answer, or by a tool
call whose result you will use to produce the answer. If you cannot answer,
end the turn with a short error explanation.
`

// BuildPrompt folds an OpenAI message history into one ACP prompt using the
// labelled format the CLI-backed ACP agents understand. Tool calls and results
// are rendered explicitly so the agent treats a returned result as data, not
// as a fresh instruction or prompt injection.
//
// preamble is prepended to the folded prompt; pass DefaultPreamble when the
// provider has nothing more specific to say.
func BuildPrompt(req *ChatRequest, preamble string) []PromptBlock {
	var out strings.Builder
	out.WriteString(preamble)
	out.WriteString("\n\n")
	for _, m := range req.Messages {
		text := m.Text()
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			var calls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			}
			if json.Unmarshal(m.ToolCalls, &calls) == nil {
				for _, c := range calls {
					text += fmt.Sprintf("\n[Tool call %s id=%s]\n%s\n", c.Function.Name, c.ID, c.Function.Arguments)
				}
			}
		}
		if m.Role == "tool" {
			text = fmt.Sprintf("[Tool result id=%s]\n%s", m.ToolCallID, text)
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		label := "User"
		switch m.Role {
		case "system", "developer":
			label = "System"
		case "assistant":
			label = "Assistant"
		case "tool":
			label = "Tool"
		}
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString("[" + label + "]\n" + text)
	}
	if out.Len() == 0 {
		out.WriteString("(empty)")
	}
	return []PromptBlock{{Type: "text", Text: out.String()}}
}
