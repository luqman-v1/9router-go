package executor

import (
	"fmt"
	"regexp"
	"strings"

	json "encoding/json/v2"
)

// grokBuildClientToolManifest renders the CLIENT_TOOLS block injected into the
// prompt so Grok can call caller-runtime tools through markup.
func grokBuildClientToolManifest(registry grokToolRegistry, toolChoice any) string {
	if !registry.enabled {
		return ""
	}
	if toolChoice == nil {
		toolChoice = "auto"
	}
	choiceJSON, _ := json.Marshal(toolChoice)
	lines := []string{
		"CLIENT_TOOLS: use this caller-runtime tool list as the tool interface for this request. To call one, respond only with <tool_call>{\"name\":\"exact_tool_name\",\"arguments\":{...}}</tool_call>. After tool results, answer normally.",
		fmt.Sprintf("tool_choice=%s", choiceJSON),
	}
	if len(registry.completedToolCalls) > 0 {
		lines = append(lines, "completed_tool_calls:")
		for _, summary := range registry.completedToolCalls {
			lines = append(lines, "- "+summary)
		}
		lines = append(lines, "Do not repeat completed tool calls unless a different result is required; use their tool results to answer.")
	}
	lines = append(lines, "tools (priority order for this request):")
	for i, tool := range grokOrderedTools(registry) {
		line := fmt.Sprintf("%d. name: %s%s", i+1, tool.name, grokFormatToolArgsSummary(tool.parameters))
		if tool.description != "" {
			line += "\n   description: " + tool.description
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// grokBuildMessage parses OpenAI messages into Grok's single-message format,
// tool-aware: tool results after the last user turn are folded in as caller
// runtime results, earlier ones dropped, and the manifest closes the prompt.
func grokBuildMessage(messages []any, registry grokToolRegistry, toolChoice any) string {
	manifest := grokBuildClientToolManifest(registry, toolChoice)
	lastUserSourceIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		msg, _ := messages[i].(map[string]any)
		if msg == nil {
			continue
		}
		if role, _ := msg["role"].(string); role == "user" {
			lastUserSourceIdx = i
			break
		}
	}
	type turn struct {
		role string
		text string
	}
	var extracted []turn
	for i, raw := range messages {
		msg, _ := raw.(map[string]any)
		if msg == nil {
			continue
		}
		role, _ := msg["role"].(string)
		if role == "" {
			role = "user"
		}
		if role == "developer" {
			role = "system"
		}
		content := grokExtractTextContent(msg)
		if role == "tool" {
			if i < lastUserSourceIdx {
				continue
			}
			toolName, _ := msg["name"].(string)
			if toolName == "" {
				toolName = "unknown_tool"
			}
			callID, _ := msg["tool_call_id"].(string)
			if callID == "" {
				callID = "unknown_call"
			}
			content = fmt.Sprintf("CLIENT TOOL RESULT from caller runtime for %s (%s). Use this result to answer; do not call the same tool again:\n%s", toolName, callID, content)
		} else if role == "assistant" {
			if calls, ok := msg["tool_calls"].([]any); ok && len(calls) > 0 {
				if i < lastUserSourceIdx {
					continue
				}
				encoded, _ := json.Marshal(calls)
				content = strings.Join([]string{content, fmt.Sprintf("Previous assistant tool calls: %s", encoded)}, "\n")
			}
		}
		if strings.TrimSpace(content) == "" {
			continue
		}
		extracted = append(extracted, turn{role: role, text: content})
	}
	lastUserIdx := -1
	for i := len(extracted) - 1; i >= 0; i-- {
		if extracted[i].role == "user" {
			lastUserIdx = i
			break
		}
	}
	parts := make([]string, 0, len(extracted)+1)
	for i, t := range extracted {
		if i == lastUserIdx {
			parts = append(parts, t.text)
		} else {
			parts = append(parts, t.role+": "+t.text)
		}
	}
	if strings.TrimSpace(manifest) != "" {
		parts = append(parts, strings.TrimSpace(manifest))
	}
	return strings.Join(parts, "\n\n")
}

func grokFirstString(values ...any) string {
	for _, value := range values {
		if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func grokHasValue(value any) bool {
	return value != nil && value != ""
}

func grokArgString(args map[string]any, names ...string) any {
	for _, name := range names {
		if value, ok := args[name]; ok {
			return value
		}
	}
	return nil
}

// grokDefaultRequiredValue fills a required key the model left out from the
// values it did send, by the key's conventional meaning.
func grokDefaultRequiredValue(key string, args map[string]any, intent string) string {
	lower := strings.ToLower(key)
	command := grokFirstString(grokArgString(args, "command", "cmd", "shell", "input"))
	path := grokFirstString(grokArgString(args, "filePath", "file_path", "path", "filename"))
	query := grokFirstString(grokArgString(args, "query", "search", "input"))
	targetURL := grokFirstString(grokArgString(args, "url", "uri"))
	switch lower {
	case "command", "cmd":
		return command
	case "filepath", "file_path", "path":
		return path
	case "query", "search":
		return query
	case "url", "uri":
		return targetURL
	case "input":
		return grokFirstString(grokArgString(args, "query", "url", "command"), path)
	case "description", "reason":
		switch {
		case command != "":
			return "Execute shell command: " + command
		case path != "":
			return "Read file: " + path
		case targetURL != "":
			return "Fetch URL: " + targetURL
		case query != "":
			return "Search: " + query
		}
		return "Grok Web " + intent + " tool call"
	}
	return ""
}

// grokAdaptArguments renames Grok's native-card arguments onto the declared
// tool's schema and drops keys the schema does not know, so the client's
// validator accepts the call.
func grokAdaptArguments(toolName string, args map[string]any, registry grokToolRegistry, intent string) map[string]any {
	tool, ok := registry.toolsByName[toolName]
	if !ok {
		return args
	}
	properties := grokSchemaProperties(tool.parameters)
	required := grokSchemaRequired(tool.parameters)
	out := make(map[string]any, len(args)+len(required))
	for key, value := range args {
		out[key] = value
	}
	aliases := [][3]string{
		{"filePath", "filePath", "file_path"},
		{"file_path", "file_path", "filePath"},
		{"path", "path", "filePath"},
		{"query", "query", "search"},
		{"url", "url", "uri"},
		{"uri", "uri", "url"},
		{"input", "input", "query"},
	}
	for _, alias := range aliases {
		dest, first, second := alias[0], alias[1], alias[2]
		if _, has := properties[dest]; has && !grokHasValue(out[dest]) {
			if value := grokFirstString(grokArgString(args, first, second)); value != "" {
				out[dest] = value
			}
		}
	}
	for _, key := range required {
		if grokHasValue(out[key]) {
			continue
		}
		if value := grokDefaultRequiredValue(key, out, intent); value != "" {
			out[key] = value
		}
	}
	filtered := make(map[string]any, len(out))
	for key, value := range out {
		if _, known := properties[key]; known {
			filtered[key] = value
			continue
		}
		// required keys are kept even when absent from properties
		for _, requiredKey := range required {
			if requiredKey == key {
				filtered[key] = value
				break
			}
		}
	}
	return filtered
}

// grokToolScore scores one declared tool against a native-card intent.
func grokToolScore(tool grokClientTool, intent, lastUserText string) int {
	name := strings.ToLower(tool.name)
	description := strings.ToLower(tool.description)
	propNames := map[string]bool{}
	for propName := range grokSchemaProperties(tool.parameters) {
		propNames[strings.ToLower(propName)] = true
	}
	text := name + " " + description
	userText := strings.ToLower(lastUserText)
	score := 0

	switch intent {
	case "bash":
		if !grokIsTerminalTool(tool) {
			score -= 80
		}
		if name == "bash" {
			score += 100
		}
		switch name {
		case "shell", "terminal", "run_command", "execute_command", "exec", "command":
			score += 80
		}
		if propNames["command"] || propNames["cmd"] {
			score += 60
		}
		if regexp.MustCompile(`bash|shell|terminal|command|execute|run`).MatchString(text) {
			score += 25
		}
		if regexp.MustCompile(`read|search|grep|web|http|browser|context|note|memory`).MatchString(name) {
			score -= 50
		}
	case "readFile":
		if !grokIsFileReadTool(tool) {
			score -= 60
		}
		switch name {
		case "read", "read_file", "readfile", "file_read":
			score += 100
		}
		if propNames["filepath"] || propNames["file_path"] || propNames["path"] {
			score += 50
		}
		if regexp.MustCompile(`read.*file|file.*read|filesystem`).MatchString(text) {
			score += 25
		}
		if regexp.MustCompile(`write|edit|delete|remove|bash|shell|command`).MatchString(text) {
			score -= 50
		}
	case "webSearch", "browsePage":
		if grokIsContextMemoryTool(tool) || grokIsMetaOrInfrastructureTool(tool) {
			score -= 180
		}
		if intent == "browsePage" || grokWantsURLFetch(userText) {
			if !grokIsUrlFetchTool(tool) {
				score -= 60
			}
			if regexp.MustCompile(`webfetch|web_fetch|fetch|browse|browse_page|read_url|url_fetch|page`).MatchString(name) {
				score += 140
			}
			if propNames["url"] || propNames["uri"] {
				score += 90
			}
			if regexp.MustCompile(`fetch|browse|url|web page|page content|extract.*url|read.*url`).MatchString(text) {
				score += 55
			}
			if regexp.MustCompile(`websearch|web_search|search`).MatchString(name) && !propNames["url"] && !propNames["uri"] {
				score -= 80
			}
		}
		if intent == "webSearch" && !grokIsWebSearchTool(tool) {
			score -= 60
		}
		switch name {
		case "web_search", "websearch", "search":
			score += 100
		}
		if propNames["query"] || propNames["search"] {
			score += 50
		}
		if regexp.MustCompile(`web.*search|search.*web|internet|browse`).MatchString(text) {
			score += 25
		}
		if regexp.MustCompile(`file|bash|shell|command|write|edit`).MatchString(text) {
			score -= 50
		}
	}
	return score
}

func grokPickDeclaredTool(intent string, registry grokToolRegistry) string {
	bestName := ""
	bestScore := 0
	for name, tool := range registry.toolsByName {
		score := grokToolScore(tool, intent, registry.lastUserText)
		if score <= 0 {
			continue
		}
		if score > bestScore {
			bestName, bestScore = name, score
		}
	}
	return bestName
}
