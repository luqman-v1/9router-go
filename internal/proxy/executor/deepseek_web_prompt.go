package executor

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"regexp"
	"strconv"
	"strings"
)

const deepSeekDefaultMaxPromptChars = 400_000

func deepSeekMaxPromptChars(connData map[string]any) int {
	if connData == nil {
		return deepSeekDefaultMaxPromptChars
	}
	switch value := connData["maxPromptChars"].(type) {
	case int:
		if value >= 0 {
			return value
		}
	case float64:
		if value >= 0 {
			return int(value)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && parsed >= 0 {
			return parsed
		}
	}
	return deepSeekDefaultMaxPromptChars
}

func deepSeekClampPrompt(prompt string, limit int) string {
	if limit <= 0 || len(prompt) <= limit {
		return prompt
	}
	head := prompt[len(prompt)-limit:]
	if cut := strings.Index(head, "\n\n"); cut >= 0 && cut < limit/2 {
		head = head[cut+len("\n\n"):]
	}
	return head
}

type deepSeekMessage struct {
	Role       string         `json:"role"`
	Content    jsontext.Value `json:"content"`
	ToolCalls  jsontext.Value `json:"tool_calls"`
	ToolCallID string         `json:"tool_call_id"`
	Name       string         `json:"name"`
}

type deepSeekTurnLine struct {
	role string
	text string
}

// deepSeekDefaultAutoHistoryWindow bounds the auto-replayed trajectory when a
// connection configures no window of its own, matching upstream's
// DEFAULT_AUTO_HISTORY_WINDOW.
//
// This is the difference between a chat provider and an agentic one for this
// upstream. /api/v0/chat/completion accepts a single `prompt` string and no
// message array, so a whole conversation has to be folded into one. Sending
// only the last user message makes an agent client silently lose the original
// task after a couple of tool-result turns, because only the newest line ever
// reaches the model.
const deepSeekDefaultAutoHistoryWindow = 20

func deepSeekMessageText(content jsontext.Value) string {
	var asString string
	if err := json.Unmarshal(content, &asString); err == nil {
		return asString
	}

	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &parts); err != nil {
		return ""
	}
	var b strings.Builder
	for _, part := range parts {
		if part.Type == "text" && part.Text != "" {
			b.WriteString(part.Text)
			b.WriteString("\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func deepSeekMessagesToPrompt(messages []deepSeekMessage, historyWindow int, transcript bool) string {
	if len(messages) == 0 {
		return ""
	}

	var systemParts []string
	var conversation []deepSeekTurnLine
	toolNames := make(map[string]string)
	lastUser := ""

	for _, message := range messages {
		text := strings.TrimSpace(deepSeekMessageText(message.Content))
		switch message.Role {
		case "system":
			if text != "" {
				systemParts = append(systemParts, text)
			}
		case "user", "assistant":
			if message.Role == "user" {
				if text != "" {
					conversation = append(conversation, deepSeekTurnLine{role: "user", text: text})
				}
				lastUser = text
				deepSeekCollectToolNames(message.ToolCalls, toolNames)
				break
			}
			conversation = deepSeekAppendAssistant(conversation, text, message.ToolCalls)
			deepSeekCollectToolNames(message.ToolCalls, toolNames)
		case "tool":
			if text == "" {
				continue
			}
			name := message.Name
			if resolved, ok := toolNames[message.ToolCallID]; ok && resolved != "" {
				name = resolved
			}
			if name == "" {
				name = "tool"
			}
			conversation = append(conversation, deepSeekTurnLine{role: "tool", text: "(" + name + ") " + text})
		}
	}

	var parts []string
	if len(systemParts) > 0 {
		parts = append(parts, strings.Join(systemParts, "\n\n"))
	}

	// Transcript mode renders the whole conversation, untruncated: the upstream
	// session is the memory in that mode, and only the tail of this prompt is
	// ever sent, so a local window would serve no purpose while making each
	// turn's prompt shorter than the last and unusable as an extension of it.
	if transcript {
		parts = append(parts, deepSeekRenderTranscript(conversation))
		return deepSeekStripImages(strings.Join(parts, "\n\n"))
	}

	window := historyWindow
	if window <= 0 && len(conversation) > 1 {
		window = deepSeekDefaultAutoHistoryWindow
	}

	if window > 0 && len(conversation) > 1 {
		recent := conversation
		if len(recent) > window {
			recent = recent[len(recent)-window:]
		}
		parts = append(parts, deepSeekRenderTranscript(recent))
	} else if lastUser != "" {
		parts = append(parts, lastUser)
	}

	return deepSeekStripImages(strings.Join(parts, "\n\n"))
}

// deepSeekMarkdownImage is a markdown image reference, which this upstream's
// prompt format has no way to render — the model reads the link syntax as
// noise around the alt text.
var deepSeekMarkdownImage = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)

// deepSeekStripImages removes markdown image references from prompt text,
// mirroring upstream's `replace(/!\[.*?\]\(.*?\)/g, "")` in messagesToPrompt.
func deepSeekStripImages(text string) string {
	return deepSeekMarkdownImage.ReplaceAllString(text, "")
}

func deepSeekRenderTranscript(turns []deepSeekTurnLine) string {
	lines := make([]string, 0, len(turns))
	for _, turn := range turns {
		switch turn.role {
		case "assistant":
			lines = append(lines, "Assistant: "+turn.text)
		case "tool":
			lines = append(lines, "Tool result "+turn.text)
		default:
			lines = append(lines, "User: "+turn.text)
		}
	}
	return strings.Join(lines, "\n\n")
}

type deepSeekToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func deepSeekCollectToolNames(toolCalls jsontext.Value, into map[string]string) {
	if len(toolCalls) == 0 {
		return
	}
	var calls []deepSeekToolCall
	if err := json.Unmarshal(toolCalls, &calls); err != nil {
		return
	}
	for _, call := range calls {
		if call.ID != "" && call.Function.Name != "" {
			into[call.ID] = call.Function.Name
		}
	}
}

// deepSeekRequestEnvelope is the subset of the inbound request body that changes
// what is sent upstream. Everything else is dropped, because this upstream
// accepts only the fields in deepSeekCompletionRequest.
type deepSeekRequestEnvelope struct {
	Model    string            `json:"model"`
	Messages []deepSeekMessage `json:"messages"`
	// Tools are carried only so the executor can tell a tool-calling request
	// from an ordinary one; they never reach the upstream as a parameter,
	// because this endpoint has no field for them.
	Tools           []deepSeekToolSpec   `json:"tools"`
	ThinkingEnabled bool                 `json:"thinking_enabled"`
	Thinking        deepSeekThinkingFlag `json:"thinking"`
	ReasoningEffort string               `json:"reasoning_effort"`
	SearchEnabled   bool                 `json:"search_enabled"`
	Search          bool                 `json:"search"`
	WebSearch       bool                 `json:"web_search"`
}

type deepSeekThinkingFlag bool

func (f *deepSeekThinkingFlag) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '{' {
		var obj struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &obj); err != nil {
			return err
		}
		*f = deepSeekThinkingFlag(!strings.EqualFold(obj.Type, "disabled"))
		return nil
	}
	var b bool
	if err := json.Unmarshal(data, &b); err != nil {
		return err
	}
	*f = deepSeekThinkingFlag(b)
	return nil
}

// deepSeekModelOptions is how a requested model maps onto this upstream's two
// switches. It has no per-model catalogue of its own: the web UI exposes one
// model with two behaviours, and the requested id is where a client's choice
// survives.
type deepSeekModelOptions struct {
	modelType string
	thinking  bool
	search    bool
}

// resolveDeepSeekModelOptions derives the upstream switches from the requested
// model and the request body, matching upstream's resolveModelOptions: "pro" and
// "expert" pick the reasoning model, and think/reason/r1 or an explicit
// reasoning_effort turn reasoning on; "search" or an explicit search flag turns
// web search on.
func resolveDeepSeekModelOptions(model string, body deepSeekRequestEnvelope) deepSeekModelOptions {
	name := strings.ToLower(model)
	options := deepSeekModelOptions{
		modelType: "default",
		thinking: strings.Contains(name, "r1") ||
			strings.Contains(name, "think") ||
			strings.Contains(name, "reason") ||
			body.ThinkingEnabled || bool(body.Thinking) || body.ReasoningEffort != "",
		search: strings.Contains(name, "search") ||
			body.SearchEnabled || body.Search || body.WebSearch,
	}
	if strings.Contains(name, "pro") || strings.Contains(name, "expert") {
		options.modelType = "expert"
	}
	return options
}

func deepSeekRenderToolCalls(toolCalls jsontext.Value) string {
	if len(toolCalls) == 0 {
		return ""
	}
	var calls []deepSeekToolCall
	if err := json.Unmarshal(toolCalls, &calls); err != nil {
		return ""
	}
	lines := make([]string, 0, len(calls))
	for _, call := range calls {
		if call.Function.Name == "" {
			continue
		}
		line := "[called " + call.Function.Name
		if call.Function.Arguments != "" {
			line += " with " + call.Function.Arguments
		}
		lines = append(lines, line+"]")
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func deepSeekAppendAssistant(conversation []deepSeekTurnLine, text string, toolCalls jsontext.Value) []deepSeekTurnLine {
	call := deepSeekRenderToolCalls(toolCalls)

	kept := deepSeekDsmlStripped(text)
	// A JSON call object is the other dialect the extractor reads, and one that
	// reached the client as content is replayed here for the same reason markup
	// is not: it shows the model that answering with a bare object is accepted.
	// Only the object goes, and only when it really is a call — an answer that
	// merely contains a JSON fragment the extractor rejected is left alone.
	for _, called := range deepSeekFindToolCallObjects(kept) {
		kept = deepSeekRemoveObject(kept, called)
	}

	if call != "" {
		if kept != "" {
			conversation = append(conversation, deepSeekTurnLine{role: "assistant", text: kept})
		}
		return append(conversation, deepSeekTurnLine{role: "assistant", text: call})
	}
	if kept != "" {
		return append(conversation, deepSeekTurnLine{role: "assistant", text: kept})
	}
	// Nothing but markup: the turn was a call, and saying so beats leaving a gap
	// the model reads as never having called anything.
	if summary := deepSeekMarkupCallSummary(text); summary != "" {
		return append(conversation, deepSeekTurnLine{role: "assistant", text: summary})
	}
	return conversation
}

func deepSeekDsmlStripped(text string) string {
	if !deepSeekHasDSML(text) {
		return text
	}
	return deepSeekStripDSML(text)
}

func deepSeekFindToolCallObjects(text string) []string {
	var objects []string
	for _, obj := range deepSeekFindJSONObjects(text) {
		var call struct {
			Name string         `json:"name"`
			Args jsontext.Value `json:"arguments"`
			Para jsontext.Value `json:"parameters"`
		}
		if err := json.Unmarshal([]byte(obj), &call); err != nil || call.Name == "" {
			continue
		}
		if len(call.Args) == 0 && len(call.Para) == 0 {
			continue
		}
		objects = append(objects, obj)
	}
	return objects
}

func deepSeekRemoveObject(text, obj string) string {
	return strings.TrimSpace(strings.Replace(text, obj, "", 1))
}

func deepSeekMarkupCallSummary(text string) string {
	names := make([]string, 0, 2)
	for _, invoke := range deepSeekDSMLInvokes(text) {
		attributes, _, _ := strings.Cut(invoke, ">")
		if name := deepSeekDSMLAttribute(attributes, "name"); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "[called " + strings.Join(names, ", ") + "]"
}
