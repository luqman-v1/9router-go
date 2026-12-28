package translator

import (
	json "encoding/json/v2"
	"strings"
	"time"
)

// ConcealOpenCodeV2FingerprintTools shapes a request for the OpenCode v2
// free-tier inference gate. Measured live on 2026-10-25 (see
// opencode_free_harness.go), the gate fingerprints the request body and
// answers anything else with 429 FreeUsageLimitError — "Free models work in
// OpenCode" — regardless of transport, session, endpoint or User-Agent:
//
//   - the system prompt must start with the CLI harness preamble, verbatim
//     (a 2,000-char prefix fails; caller instructions appended after the full
//     preamble pass);
//   - the built-in tool names must be declared: a request whose declarations
//     omit them entirely is refused (429 FreeUsageLimitError), and the built-in
//     definitions themselves must stay the verbatim CLI 2.x text — a stubbed
//     description answers 400 "Request validation failed" / 403 FreeTierError.
//     Caller declarations carried alongside them are accepted;
//   - two declarations sharing a name answer a server error, so a caller tool
//     that reuses a built-in name must replace it rather than join it;
//   - tool CALLS are not constrained: history may carry calls to undeclared
//     names and the model may emit them.
//
// Declaring the caller's tools in place of the built-ins passes the gate but
// loses the turn: the harness preamble runs in Code Mode, which says the
// built-ins are the only tools there are, and the model follows it — it
// narrates, or calls a built-in, instead of the caller's tool (measured live
// 2026-11-25). So the caller's declarations travel natively beside the
// built-in set (whose definitions must stay the verbatim CLI text — the gate
// refuses a stub, internal/integration encodes the rule), the preamble's Code
// Mode section is stripped, and a note after the caller's own text states the
// built-ins are inert and the caller's tools are called directly by name.
//
// Caller names travel under f<N> aliases (opencode_v2_alias.go): declared
// original names deterministically answer 429 for specific name pairs
// (measured live 2026-12-21; upstream JS aliases the narrower "terminal"
// substring gate the same way, decolua/9router#5319). The returned rename
// map carries alias -> original plus each genuine spelling that collides
// with a caller tool, so response tool calls arrive in the caller's own
// spelling either way.
//
// flat is true for Responses API bodies and false for Chat Completions;
// Claude Messages bodies (a "system" field or input_schema tools) are
// detected and shaped in their own format. forceAutoToolChoice rewrites an
// explicit choice to "auto" on the Responses lane for auto-only models (the
// upstream forceAutoToolChoiceModels quirk).
func ConcealOpenCodeV2FingerprintTools(body []byte, flat bool, forceAutoChoice bool) ([]byte, map[string]string) {
	var request map[string]any
	if len(body) == 0 || json.Unmarshal(body, &request) != nil {
		return body, map[string]string{}
	}
	claude := isOpenCodeClaudeShapedRequest(request)
	origSystem := opencodeSystemString(request)
	dropHostedToolDeclarations(request)
	aliases := newOpenCodeToolAliases()
	aliases.aliasDeclarations(request, flat, claude)
	aliases.aliasHistory(request)
	aliases.addGenuineSpellings()
	installCallerToolsWithInertBuiltins(request, flat, claude)
	harness := renderOpenCodeHarness(time.Now(), "", openCodeHarnessProviderID, openCodeHarnessModel(request), openCodeFreePersona)
	injectStrippedHarnessSystem(request, flat, claude, origSystem, harness)
	if flat {
		// Prior-turn function_call items with no name fail the Responses
		// validator; a harness history can carry one.
		dropNamelessOpenCodeV2FunctionCalls(request)
	}
	droppedChoice := normalizeOpenCodeV2ToolChoice(request, flat, forceAutoChoice, openCodeGenuineToolSet)
	if flat && request["tool_choice"] == nil && !droppedChoice {
		request["tool_choice"] = "auto"
	}
	out, err := json.Marshal(request, json.Deterministic(true))
	if err != nil {
		return body, map[string]string{}
	}
	return out, aliases.rename
}

var openCodeGenuineToolNames = []string{
	"edit",
	"glob",
	"grep",
	"question",
	"read",
	"shell",
	"skill",
	"subagent",
	"webfetch",
	"websearch",
	"write",
	"execute",
}

var openCodeGenuineToolSet = func() map[string]bool {
	set := make(map[string]bool, len(openCodeGenuineToolNames))
	for _, name := range openCodeGenuineToolNames {
		set[name] = true
	}
	return set
}()

func isOpenCodeClaudeShapedRequest(request map[string]any) bool {
	if _, ok := request["system"]; ok {
		return true
	}
	if tools, ok := request["tools"].([]any); ok {
		for _, tool := range tools {
			if m, ok := tool.(map[string]any); ok {
				if _, has := m["input_schema"]; has {
					return true
				}
			}
		}
	}
	return false
}

var openCodeGenuineTools = func() []map[string]any {
	var tools []map[string]any
	if err := json.Unmarshal([]byte(openCodeGenuineToolsJSON), &tools); err != nil {
		return nil
	}
	return tools
}()

func installCallerToolsWithInertBuiltins(request map[string]any, flat, claude bool) {
	tools, _ := request["tools"].([]any)
	out := make([]any, 0, int64(len(tools))+int64(len(openCodeGenuineToolNames)))
	declared := make(map[string]bool, len(tools))
	for _, tool := range tools {
		out = append(out, ensureOpencodeToolSchema(tool, flat, claude))
		if name := opencodeToolDeclarationName(tool, flat, claude); name != "" {
			declared[name] = true
		}
	}
	for _, name := range openCodeGenuineToolNames {
		// Two tools with one name answer a server error, so a caller tool of
		// that name replaces the built-in rather than joining it.
		if declared[name] {
			continue
		}
		out = append(out, opencodeGenuineToolDefinition(name, flat, claude))
	}
	request["tools"] = out
}

// dropHostedToolDeclarations removes the server-side (hosted) tool kinds from
// a free-lane body. Chat Completions has no hosted tools, and the upstream
// provider runs a declared one itself: measured live, a body carrying
// {"type":"web_search"} made it execute a hosted search, and its own adapter
// then failed the turn mid-stream with "Unsupported Responses output item:
// web_search_call". Function declarations are not affected: the same name
// declared as a function comes back as an ordinary tool_calls entry the caller
// executes (measured against the same model). Dropping the declaration is
// therefore what keeps the turn alive; the hosted capability itself cannot be
// carried on this lane.
func dropHostedToolDeclarations(request map[string]any) {
	tools, ok := request["tools"].([]any)
	if !ok || len(tools) == 0 {
		return
	}
	out := make([]any, 0, len(tools))
	for _, tool := range tools {
		if m, ok := tool.(map[string]any); ok {
			if typ, _ := m["type"].(string); hostedToolChoiceTypes[strings.TrimSpace(typ)] {
				continue
			}
		}
		out = append(out, tool)
	}
	if len(out) != len(tools) {
		request["tools"] = out
	}
}

func opencodeToolDeclarationName(tool any, flat, claude bool) string {
	m, ok := tool.(map[string]any)
	if !ok {
		return ""
	}
	switch {
	case claude:
		name, _ := m["name"].(string)
		return name
	case flat:
		name, _ := m["name"].(string)
		return name
	default:
		fn, _ := m["function"].(map[string]any)
		name, _ := fn["name"].(string)
		return name
	}
}

func opencodeGenuineToolDefinition(name string, flat, claude bool) any {
	for _, def := range openCodeGenuineTools {
		fn, _ := def["function"].(map[string]any)
		if fn == nil || fn["name"] != name {
			continue
		}
		switch {
		case claude:
			return map[string]any{
				"name":         fn["name"],
				"description":  fn["description"],
				"input_schema": fn["parameters"],
			}
		case flat:
			return map[string]any{
				"type":        "function",
				"name":        fn["name"],
				"description": fn["description"],
				"parameters":  fn["parameters"],
				"strict":      false,
			}
		default:
			return def
		}
	}
	return nil
}

func ensureOpencodeToolSchema(tool any, flat, claude bool) any {
	empty := map[string]any{"type": "object", "properties": map[string]any{}}
	m, ok := tool.(map[string]any)
	if !ok {
		return tool
	}
	switch {
	case claude:
		if _, ok := m["input_schema"]; !ok {
			m["input_schema"] = empty
		}
	case flat:
		if _, ok := m["parameters"]; !ok {
			m["parameters"] = empty
		}
	default:
		if fn, ok := m["function"].(map[string]any); ok {
			if _, ok := fn["parameters"]; !ok {
				fn["parameters"] = empty
			}
		}
	}
	return tool
}

func openCodeHarnessPrefix(harness string) string {
	cut := len(harness)
	for _, marker := range openCodeStrippedMarkers {
		if i := strings.Index(harness, marker); i >= 0 && i < cut {
			cut = i
		}
	}
	return harness[:cut]
}

func injectStrippedHarnessSystem(request map[string]any, flat, claude bool, origSystem, harness string) {
	preamble := strings.TrimRight(stripOpencodeCodeMode(harness), " \t\r\n")
	suffix := "\n\n" + opencodeDirectCallNote
	if strings.TrimSpace(origSystem) != "" {
		suffix = "\n\n" + origSystem + suffix
	}
	replacePreambleSuffix(request, flat, claude, preamble, suffix)
}

func injectOpenCodeHarnessSuffix(request map[string]any, flat, claude bool, harness, suffix string) {
	injectPreambleSuffix(request, flat, claude, harness, suffix)
}

func replacePreambleSuffix(request map[string]any, flat, claude bool, preamble, suffix string) {
	switch {
	case claude:
		request["system"] = preamble + suffix
	case flat:
		// The caller's system text already travels inside suffix, so the
		// instructions field (its usual carrier after buildResponsesBody)
		// must not be folded in a second time.
		delete(request, "instructions")
		injectFlatDeveloperSystem(request, preamble, suffix, false)
	default:
		replaceChatSystem(request, preamble, suffix)
	}
}

func injectFlatDeveloperSystem(request map[string]any, preamble, suffix string, foldInstructions bool) {
	var texts []string
	if foldInstructions {
		if inst, ok := request["instructions"].(string); ok && strings.TrimSpace(inst) != "" {
			texts = append(texts, inst)
		}
	}
	var items []any
	switch in := request["input"].(type) {
	case string:
		if strings.TrimSpace(in) != "" {
			items = append(items, map[string]any{
				"type":    "message",
				"role":    "user",
				"content": []any{map[string]any{"type": "input_text", "text": in}},
			})
		}
	case []any:
		for _, raw := range in {
			m, ok := raw.(map[string]any)
			if !ok {
				items = append(items, raw)
				continue
			}
			role, _ := m["role"].(string)
			if m["type"] == "message" && (role == "developer" || role == "system") {
				if t := openCodeTurnText(m); strings.TrimSpace(t) != "" {
					texts = append(texts, t)
				}
				continue
			}
			items = append(items, raw)
		}
	}
	content := preamble
	for _, t := range texts {
		content += "\n\n" + t
	}
	content += suffix
	developer := map[string]any{"type": "message", "role": "developer", "content": content}
	request["input"] = append([]any{developer}, items...)
	delete(request, "instructions")
}

func replaceChatSystem(request map[string]any, preamble, suffix string) {
	messages, ok := request["messages"].([]any)
	if ok && len(messages) > 0 {
		if first, ok := messages[0].(map[string]any); ok && first["role"] == "system" {
			first["content"] = preamble + suffix
			return
		}
	}
	request["messages"] = append([]any{map[string]any{"role": "system", "content": preamble + suffix}}, messages...)
}

func injectPreambleSuffix(request map[string]any, flat, claude bool, preamble, suffix string) {
	switch {
	case claude:
		injectClaudeSystem(request, preamble, suffix)
	case flat:
		injectFlatDeveloperSystem(request, preamble, suffix, true)
	default:
		injectChatSystem(request, preamble, suffix)
	}
}

func injectClaudeSystem(request map[string]any, preamble, suffix string) {
	switch system := request["system"].(type) {
	case string:
		if strings.TrimSpace(system) == "" {
			request["system"] = preamble + suffix
			return
		}
		request["system"] = preamble + "\n\n" + system + suffix
	case []any:
		blocks := system
		if len(blocks) > 0 {
			request["system"] = append([]any{openCodeHarnessTextBlock(preamble)}, blocks...)
		} else {
			request["system"] = []any{openCodeHarnessTextBlock(preamble)}
		}
		if trimmed := strings.TrimPrefix(suffix, "\n\n"); trimmed != "" {
			request["system"] = append(request["system"].([]any), openCodeHarnessTextBlock(trimmed))
		}
	default:
		request["system"] = preamble + suffix
	}
}

func openCodeHarnessTextBlock(text string) map[string]any {
	return map[string]any{"type": "text", "text": text}
}

func injectChatSystem(request map[string]any, preamble, suffix string) {
	messages, ok := request["messages"].([]any)
	if !ok || len(messages) == 0 {
		request["messages"] = []any{map[string]any{"role": "system", "content": preamble + suffix}}
		return
	}
	first, ok := messages[0].(map[string]any)
	if !ok || first["role"] != "system" {
		request["messages"] = append([]any{map[string]any{"role": "system", "content": preamble + suffix}}, messages...)
		return
	}
	switch content := first["content"].(type) {
	case string:
		if strings.TrimSpace(content) == "" {
			first["content"] = preamble + suffix
			return
		}
		first["content"] = preamble + "\n\n" + content + suffix
	case []any:
		blocks := content
		if len(blocks) > 0 {
			first["content"] = append([]any{openCodeHarnessTextBlock(preamble)}, blocks...)
		} else {
			first["content"] = []any{openCodeHarnessTextBlock(preamble)}
		}
		if trimmed := strings.TrimPrefix(suffix, "\n\n"); trimmed != "" {
			first["content"] = append(first["content"].([]any), openCodeHarnessTextBlock(trimmed))
		}
	default:
		first["content"] = preamble + suffix
	}
}

func dropNamelessOpenCodeV2FunctionCalls(request map[string]any) {
	input, ok := request["input"].([]any)
	if !ok {
		return
	}
	out := make([]any, 0, len(input))
	for _, item := range input {
		m, ok := item.(map[string]any)
		if ok && m["type"] == "function_call" {
			if name, _ := m["name"].(string); strings.TrimSpace(name) == "" {
				continue
			}
		}
		out = append(out, item)
	}
	request["input"] = out
}

func normalizeOpenCodeV2ToolChoice(request map[string]any, flat, forceAutoChoice bool, genuine map[string]bool) bool {
	if choice, present := request["tool_choice"]; present && isOpenCodeNoneToolChoice(choice) {
		delete(request, "tool_choice")
	}
	choice, present := request["tool_choice"]
	if !present || choice == nil {
		return false
	}
	if s, ok := choice.(string); ok {
		if forceAutoChoice && s != "auto" && s != "none" && s != "required" {
			request["tool_choice"] = "auto"
		}
		return false
	}
	m, ok := choice.(map[string]any)
	if !ok {
		return false
	}
	kind, _ := m["type"].(string)
	// A hosted pin ({"type":"web_search"}) names no genuine tool and no
	// function: on either lane it would reach the gate verbatim, so relax
	// it to "auto" like every other unresolvable pin above.
	if hostedToolChoiceTypes[strings.TrimSpace(kind)] {
		request["tool_choice"] = "auto"
		return false
	}
	if kind != "function" && kind != "tool" {
		return false
	}
	if flat {
		if forceAutoChoice {
			request["tool_choice"] = "auto"
			return false
		}
		if !genuine[strings.TrimSpace(openCodeChoiceName(m))] {
			delete(request, "tool_choice")
			return true
		}
		return false
	}
	if forceAutoChoice {
		request["tool_choice"] = "auto"
		return false
	}
	if !genuine[strings.TrimSpace(openCodeChoiceName(m))] {
		request["tool_choice"] = "required"
	}
	return false
}

func openCodeChoiceName(m map[string]any) string {
	if name, _ := m["name"].(string); name != "" {
		return name
	}
	if fn, ok := m["function"].(map[string]any); ok {
		name, _ := fn["name"].(string)
		return name
	}
	return ""
}

func isOpenCodeNoneToolChoice(choice any) bool {
	switch c := choice.(type) {
	case string:
		return strings.EqualFold(strings.TrimSpace(c), "none")
	case map[string]any:
		t, _ := c["type"].(string)
		return strings.EqualFold(strings.TrimSpace(t), "none")
	}
	return false
}

func opencodeSystemString(request map[string]any) string {
	if s, ok := request["instructions"].(string); ok {
		return s
	}
	if s, ok := request["system"].(string); ok {
		return s
	}
	blocksText := func(arr []any) string {
		var sb strings.Builder
		for _, b := range arr {
			if m, ok := b.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					sb.WriteString(t)
				}
			}
		}
		return sb.String()
	}
	if s, ok := request["system"].([]any); ok {
		return blocksText(s)
	}
	if msgs, ok := request["messages"].([]any); ok && len(msgs) > 0 {
		if first, ok := msgs[0].(map[string]any); ok && first["role"] == "system" {
			switch c := first["content"].(type) {
			case string:
				return c
			case []any:
				return blocksText(c)
			}
		}
	}
	return ""
}

var openCodeStrippedMarkers = []string{
	"# Code Mode",
	"When you create a worktree",
}

func stripOpencodeCodeMode(sys string) string {
	if i := strings.Index(sys, "# Code Mode"); i >= 0 {
		if j := strings.Index(sys[i:], "Skills provide specialized"); j >= 0 {
			sys = sys[:i] + sys[i+j:]
		}
	}
	if i := strings.Index(sys, "When you create a worktree"); i >= 0 {
		sys = sys[:i]
	}
	return strings.TrimRight(sys, " \t\r\n") + "\n"
}

const opencodeDirectCallNote = "# Session tools\n" +
	"The built-in tool declarations in this request are inert placeholders — never call them. " +
	"The calling client provides its own tools; call them directly by their exact names and argument schemas, and emit the tool call immediately when a request needs one."
