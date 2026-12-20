package executor

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	json "encoding/json/v2"
)

// Grok's client-tool bridge, ported from upstream
// open-sse/executors/grok-web-tools.js (38a0c449, part of #624).
//
// Grok's web stream exposes four native tool cards (bash / readFile /
// webSearch / browsePage). When the client declares OpenAI `tools`, this
// bridge (1) injects a CLIENT_TOOLS manifest into the prompt so Grok can also
// call arbitrary tools via <tool_call> markup, and (2) maps native cards onto
// the best-matching declared tool by name/description/schema scoring — in
// both cases emitting standard OpenAI tool_calls back to the client.

// grokClientTool is one declared function tool, kept in the shape the client
// sent it.
type grokClientTool struct {
	name        string
	description string
	parameters  map[string]any
}

// grokToolRegistry is what one request's tool state resolves to.
type grokToolRegistry struct {
	enabled            bool
	toolsByName        map[string]grokClientTool
	lastUserText       string
	executedToolKeys   map[string]bool
	completedToolCalls []string
}

func grokExtractTextContent(msg map[string]any) string {
	switch content := msg["content"].(type) {
	case string:
		return content
	case []any:
		parts := make([]string, 0, len(content))
		for _, part := range content {
			switch p := part.(type) {
			case string:
				parts = append(parts, p)
			case map[string]any:
				if text, ok := p["text"].(string); ok && text != "" {
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func grokGetLastUserText(messages []any) string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg, _ := messages[i].(map[string]any)
		if msg == nil {
			continue
		}
		if role, _ := msg["role"].(string); role == "user" {
			return grokExtractTextContent(msg)
		}
	}
	return ""
}

// grokSemanticToolKey identifies an executed call by name plus sorted args,
// so a replayed card with reordered keys still dedupes.
func grokSemanticToolKey(name string, args map[string]any) string {
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", key, grokNormalizeLike(args[key])))
	}
	return fmt.Sprintf("%s(%s)", name, strings.Join(parts, ","))
}

func grokNormalizeLike(value any) string {
	if s, ok := value.(string); ok {
		lower := grokWhitespaceRunRE.ReplaceAllString(s, " ")
		lower = strings.NewReplacer("\"", "", "'", "", "`", "").Replace(lower)
		return strings.ToLower(lower)
	}
	return fmt.Sprintf("%v", value)
}

func grokSummarizeCompletedToolCall(name string, args map[string]any) string {
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := fmt.Sprintf("%v", args[key])
		if len(value) > 60 {
			value = value[:60]
		}
		parts = append(parts, value)
	}
	return fmt.Sprintf("%s(%s)", name, strings.Join(parts, ", "))
}

func grokGetExecutedToolState(messages []any) (map[string]bool, []string) {
	keys := map[string]bool{}
	var summaries []string
	for _, raw := range messages {
		msg, _ := raw.(map[string]any)
		if msg == nil {
			continue
		}
		if role, _ := msg["role"].(string); role != "assistant" {
			continue
		}
		calls, _ := msg["tool_calls"].([]any)
		for _, rawCall := range calls {
			call, _ := rawCall.(map[string]any)
			if call == nil {
				continue
			}
			fn, _ := call["function"].(map[string]any)
			if fn == nil {
				continue
			}
			name, _ := fn["name"].(string)
			args := map[string]any{}
			if encoded, ok := fn["arguments"].(string); ok {
				_ = json.Unmarshal([]byte(encoded), &args)
			}
			keys[grokSemanticToolKey(name, args)] = true
			if name == "" {
				name = "tool"
			}
			summaries = append(summaries, grokSummarizeCompletedToolCall(name, args))
		}
	}
	return keys, summaries
}

func grokForcedToolChoiceName(toolChoice any) string {
	if choice, ok := toolChoice.(map[string]any); ok {
		if fn, ok := choice["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok {
				return name
			}
		}
	}
	return ""
}

func grokSchemaProperties(parameters map[string]any) map[string]any {
	if parameters == nil {
		return map[string]any{}
	}
	props, _ := parameters["properties"].(map[string]any)
	if props == nil {
		return map[string]any{}
	}
	return props
}

func grokSchemaRequired(parameters map[string]any) []string {
	if parameters == nil {
		return nil
	}
	required, _ := parameters["required"].([]any)
	out := make([]string, 0, len(required))
	for _, name := range required {
		if s, ok := name.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func grokFormatToolArgsSummary(parameters map[string]any) string {
	props := grokSchemaProperties(parameters)
	propNames := make([]string, 0, len(props))
	for name := range props {
		propNames = append(propNames, name)
	}
	sort.Strings(propNames)
	required := grokSchemaRequired(parameters)
	var segments []string
	if len(propNames) > 0 {
		segments = append(segments, "args="+strings.Join(propNames, ","))
	}
	if len(required) > 0 {
		segments = append(segments, "required="+strings.Join(required, "; "))
	}
	if len(segments) == 0 {
		return ""
	}
	return " (" + strings.Join(segments, "; ") + ")"
}

func grokToolText(tool grokClientTool) string {
	return strings.ToLower(tool.name + " " + tool.description)
}

func grokHasAnyProperty(tool grokClientTool, names []string) bool {
	lower := map[string]bool{}
	for name := range grokSchemaProperties(tool.parameters) {
		lower[strings.ToLower(name)] = true
	}
	for _, name := range names {
		if lower[strings.ToLower(name)] {
			return true
		}
	}
	return false
}

var (
	grokMetaToolRE    = regexp.MustCompile(`\b(mcp|mcpproxy|upstream|registry|oauth|cache key|token usage|handoff|context management|memory|memories|lsp|language server|plan file|server management|tool discovery)\b`)
	grokContextToolRE = regexp.MustCompile(`\b(ctx_|memory|memories|conversation history|session notes|project memories|context\.db)\b`)
	grokTerminalName  = regexp.MustCompile(`\b(bash|shell|terminal|run_command|execute_command|exec|command)\b`)
	grokTerminalText  = regexp.MustCompile(`\b(?:run|execute).{0,24}\b(?:shell|bash|terminal|command)\b|\b(?:shell|bash|terminal)\b`)
	grokFileReadText  = regexp.MustCompile(`\b(read|file|filesystem|open)\b`)
	grokFileNotReadRE = regexp.MustCompile(`\b(write|edit|patch|delete|remove|grep|search|bash|shell|command)\b`)
	grokUrlFetchName  = regexp.MustCompile(`\b(webfetch|web\.fetch|fetch_url|url_fetch|read_url|browse_page|browsepage)\b`)
	grokUrlFetchText  = regexp.MustCompile(`\b(?:fetch|browse|read).{0,32}\b(?:url|uri|web page|page content)\b|\b(?:url|uri|web page|page content).{0,32}\b(?:fetch|browse|read)\b`)
	grokWebSearchText = regexp.MustCompile(`\b(web|internet|exa|browser|browse|serp)\b`)
	grokSearchFileRE  = regexp.MustCompile(`\b(glob|grep|search files?|file search|content search)\b`)
	grokEditWriteRE   = regexp.MustCompile(`\b(edit|write|patch|modify|apply)\b`)
	grokAgentTaskRE   = regexp.MustCompile(`\b(task|agent|delegate|subagent)\b`)

	// The per-intent scorer patterns (grokToolScore) and the normalizer's
	// whitespace run used to be compiled inline on every call, once per
	// declared tool per request (issue #2823).
	grokBashIntentText      = regexp.MustCompile(`bash|shell|terminal|command|execute|run`)
	grokBashIntentName      = regexp.MustCompile(`read|search|grep|web|http|browser|context|note|memory`)
	grokFileReadIntentText  = regexp.MustCompile(`read.*file|file.*read|filesystem`)
	grokFileReadAntiText    = regexp.MustCompile(`write|edit|delete|remove|bash|shell|command`)
	grokUrlFetchIntentName  = regexp.MustCompile(`webfetch|web_fetch|fetch|browse|browse_page|read_url|url_fetch|page`)
	grokUrlFetchIntentText  = regexp.MustCompile(`fetch|browse|url|web page|page content|extract.*url|read.*url`)
	grokSearchIntentName    = regexp.MustCompile(`websearch|web_search|search`)
	grokWebSearchIntentText = regexp.MustCompile(`web.*search|search.*web|internet|browse`)
	grokWebSearchAntiText   = regexp.MustCompile(`file|bash|shell|command|write|edit`)
	grokWhitespaceRunRE     = regexp.MustCompile(`\s+`)
)

func grokIsMetaOrInfrastructureTool(tool grokClientTool) bool {
	return grokMetaToolRE.MatchString(grokToolText(tool))
}

func grokIsContextMemoryTool(tool grokClientTool) bool {
	return grokContextToolRE.MatchString(grokToolText(tool))
}

func grokIsTerminalTool(tool grokClientTool) bool {
	if grokIsMetaOrInfrastructureTool(tool) {
		return false
	}
	text := grokToolText(tool)
	name := strings.ToLower(tool.name)
	explicitName := grokTerminalName.MatchString(name)
	explicitText := grokTerminalText.MatchString(text)
	return explicitName || (grokHasAnyProperty(tool, []string{"command", "cmd", "shell"}) && explicitText)
}

func grokIsFileReadTool(tool grokClientTool) bool {
	text := grokToolText(tool)
	return grokHasAnyProperty(tool, []string{"filePath", "file_path", "path"}) &&
		grokFileReadText.MatchString(text) &&
		!grokFileNotReadRE.MatchString(text)
}

// grokWantsURLFetch reports whether the user text carries a URL to fetch.
// strings.Contains on the two schemes matches exactly what the `https?://`
// pattern did, without compiling it per call.
func grokWantsURLFetch(text string) bool {
	return strings.Contains(text, "https://") || strings.Contains(text, "http://")
}

func grokIsUrlFetchTool(tool grokClientTool) bool {
	text := grokToolText(tool)
	name := strings.ToLower(tool.name)
	explicitName := grokUrlFetchName.MatchString(name)
	explicitUrlText := grokUrlFetchText.MatchString(text)
	return explicitName || (!grokIsMetaOrInfrastructureTool(tool) && grokHasAnyProperty(tool, []string{"url", "uri"}) && explicitUrlText)
}

func grokIsWebSearchTool(tool grokClientTool) bool {
	text := grokToolText(tool)
	return grokHasAnyProperty(tool, []string{"query", "search"}) &&
		grokWebSearchText.MatchString(text) &&
		!grokIsMetaOrInfrastructureTool(tool) &&
		!grokIsContextMemoryTool(tool)
}

// grokBuildToolRegistry reads one request's OpenAI tools into the bridge state.
func grokBuildToolRegistry(body map[string]any) grokToolRegistry {
	tools, _ := body["tools"].([]any)
	messages, _ := body["messages"].([]any)
	toolChoice := body["tool_choice"]
	if toolChoice == nil {
		toolChoice = "auto"
	}
	executedKeys, executedSummaries := grokGetExecutedToolState(messages)
	registry := grokToolRegistry{
		toolsByName:        map[string]grokClientTool{},
		lastUserText:       grokGetLastUserText(messages),
		executedToolKeys:   executedKeys,
		completedToolCalls: executedSummaries,
	}
	if choice, ok := toolChoice.(string); ok && choice == "none" {
		return registry
	}
	var functionTools []grokClientTool
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		if tool == nil {
			continue
		}
		if typ, _ := tool["type"].(string); typ != "function" {
			continue
		}
		fn, _ := tool["function"].(map[string]any)
		if fn == nil {
			continue
		}
		name := strings.TrimSpace(fmt.Sprintf("%v", fn["name"]))
		// A missing name formats as "<nil>"; treat only non-empty real names.
		if name == "" || name == "<nil>" {
			continue
		}
		entry := grokClientTool{name: name, parameters: map[string]any{"type": "object", "properties": map[string]any{}}}
		if description, ok := fn["description"].(string); ok {
			entry.description = description
		}
		if parameters, ok := fn["parameters"].(map[string]any); ok && parameters != nil {
			entry.parameters = parameters
		}
		functionTools = append(functionTools, entry)
	}
	if forced := grokForcedToolChoiceName(toolChoice); forced != "" {
		registry.toolsByName[forced] = grokClientTool{name: forced}
		for _, tool := range functionTools {
			if tool.name == forced {
				registry.toolsByName[forced] = tool
			}
		}
		registry.enabled = true
		return registry
	}
	for _, tool := range functionTools {
		registry.toolsByName[tool.name] = tool
	}
	registry.enabled = len(registry.toolsByName) > 0
	return registry
}

func grokBaseToolOrderScore(tool grokClientTool) int {
	switch {
	case grokIsUrlFetchTool(tool):
		return 90
	case grokIsWebSearchTool(tool):
		return 85
	case grokIsFileReadTool(tool):
		return 75
	case grokIsTerminalTool(tool):
		return 70
	case grokSearchFileRE.MatchString(grokToolText(tool)):
		return 60
	case grokEditWriteRE.MatchString(grokToolText(tool)):
		return 50
	case grokAgentTaskRE.MatchString(grokToolText(tool)):
		return 40
	case grokIsContextMemoryTool(tool):
		return 20
	case grokIsMetaOrInfrastructureTool(tool):
		return 10
	}
	return 30
}

// grokOrderedTools lists the declared tools in the manifest's priority order.
func grokOrderedTools(registry grokToolRegistry) []grokClientTool {
	tools := make([]grokClientTool, 0, len(registry.toolsByName))
	for _, tool := range registry.toolsByName {
		tools = append(tools, tool)
	}
	sort.SliceStable(tools, func(i, j int) bool {
		si, sj := grokBaseToolOrderScore(tools[i]), grokBaseToolOrderScore(tools[j])
		if si != sj {
			return si > sj
		}
		return tools[i].name < tools[j].name
	})
	return tools
}
