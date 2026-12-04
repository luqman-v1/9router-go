package executor

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"

	json "encoding/json/v2"
)

func grokCallID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return "call_" + hex.EncodeToString(buf)
}

// grokOpenAIToolCall is one OpenAI tool_calls entry.
type grokOpenAIToolCall struct {
	ID       string                     `json:"id"`
	Type     string                     `json:"type"`
	Function grokOpenAIToolCallFunction `json:"function"`
}

type grokOpenAIToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// grokMapNativeToolCard maps a Grok native toolUsageCard onto a declared
// client tool. Returns nil when nothing matches.
func grokMapNativeToolCard(card map[string]any, cardID string, registry grokToolRegistry) *grokOpenAIToolCall {
	if !registry.enabled || card == nil {
		return nil
	}
	if cardID == "" {
		cardID = grokCallID()
	}

	tryIntent := func(intent string, rawArgs any) *grokOpenAIToolCall {
		args, _ := rawArgs.(map[string]any)
		if args == nil {
			return nil
		}
		name := grokPickDeclaredTool(intent, registry)
		if name == "" {
			return nil
		}
		adapted := grokAdaptArguments(name, args, registry, intent)
		if registry.executedToolKeys[grokSemanticToolKey(name, adapted)] {
			return nil
		}
		encoded, _ := json.Marshal(adapted)
		return &grokOpenAIToolCall{
			ID:   cardID,
			Type: "function",
			Function: grokOpenAIToolCallFunction{
				Name:      name,
				Arguments: string(encoded),
			},
		}
	}

	// bash / readFile / webSearch / browsePage, in upstream's order.
	type cardSlot struct {
		names  []string
		intent string
	}
	for _, slot := range []cardSlot{
		{names: []string{"bash"}, intent: "bash"},
		{names: []string{"readFile", "read_file"}, intent: "readFile"},
		{names: []string{"webSearch"}, intent: "webSearch"},
		{names: []string{"browsePage", "browse_page"}, intent: "browsePage"},
	} {
		for _, cardName := range slot.names {
			entry, _ := card[cardName].(map[string]any)
			if entry == nil {
				continue
			}
			if args, ok := entry["args"].(map[string]any); ok && args != nil {
				if call := tryIntent(slot.intent, args); call != nil {
					return call
				}
			}
		}
	}
	return nil
}

// ——— Markup fallback for arbitrary tools ———

var (
	grokToolCallOpen  = regexp.MustCompile(`<tool_call>`)
	grokToolCallClose = regexp.MustCompile(`</tool_call>`)
	grokMarkupOpenRE  = regexp.MustCompile(`<tool(?:_call)?$|<tool_call[^>]*$`)
)

// grokFindTagBlocks yields every <tool_call>…</tool_call> inner block.
func grokFindTagBlocks(text string) []string {
	var blocks []string
	for {
		open := grokToolCallOpen.FindStringIndex(text)
		if open == nil {
			return blocks
		}
		innerStart := open[0] + len("<tool_call>")
		rest := text[innerStart:]
		close := grokToolCallClose.FindStringIndex(rest)
		if close == nil {
			return blocks
		}
		blocks = append(blocks, rest[:close[0]])
		text = rest[close[0]+len("</tool_call>"):]
		if !strings.Contains(text, "<tool_call>") {
			return blocks
		}
	}
}

// grokNormalizeArbitraryArgs accepts an arguments object or a raw string.
func grokNormalizeArbitraryArgs(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case string:
		parsed := map[string]any{}
		if json.Unmarshal([]byte(typed), &parsed) == nil && parsed != nil {
			return parsed
		}
		return map[string]any{"input": typed}
	}
	return map[string]any{}
}

// grokParseClientToolCallMarkup extracts <tool_call> blocks naming declared
// tools; nil when the reply carries none.
func grokParseClientToolCallMarkup(text string, registry grokToolRegistry) []grokOpenAIToolCall {
	if !registry.enabled || !strings.Contains(text, "<tool_call>") {
		return nil
	}
	var calls []grokOpenAIToolCall
	for _, block := range grokFindTagBlocks(text) {
		parsed := map[string]any{}
		if json.Unmarshal([]byte(strings.TrimSpace(block)), &parsed) != nil || parsed == nil {
			continue
		}
		name, _ := parsed["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, declared := registry.toolsByName[name]; !declared {
			continue
		}
		args := grokAdaptArguments(name, grokNormalizeArbitraryArgs(parsed["arguments"]), registry, "clientTool")
		if registry.executedToolKeys[grokSemanticToolKey(name, args)] {
			continue
		}
		id, _ := parsed["id"].(string)
		if strings.TrimSpace(id) == "" {
			id = grokCallID()
		}
		encoded, _ := json.Marshal(args)
		calls = append(calls, grokOpenAIToolCall{
			ID:   id,
			Type: "function",
			Function: grokOpenAIToolCallFunction{
				Name:      name,
				Arguments: string(encoded),
			},
		})
	}
	return calls
}

// grokHasOpenToolCallMarkup reports whether a <tool_call> block may still be
// streaming in — the flusher holds text back while this is true.
func grokHasOpenToolCallMarkup(text string) bool {
	if grokMarkupOpenRE.MatchString(text) {
		return true
	}
	return strings.Contains(text, "<tool_call>") && !strings.Contains(text, "</tool_call>")
}

// grokStripToolCallMarkup removes tool-call blocks from content destined back
// to the client, the way upstream strips them on the non-streaming path.
func grokStripToolCallMarkup(text string) string {
	for strings.Contains(text, "<tool_call>") {
		open := grokToolCallOpen.FindStringIndex(text)
		if open == nil {
			break
		}
		innerStart := open[0] + len("<tool_call>")
		rest := text[innerStart:]
		close := grokToolCallClose.FindStringIndex(rest)
		if close == nil {
			break
		}
		text = text[:open[0]] + rest[close[0]+len("</tool_call>"):]
	}
	return strings.TrimSpace(text)
}
