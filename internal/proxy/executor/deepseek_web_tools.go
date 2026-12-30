package executor

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

// Tool calling on this upstream is not a protocol feature, it is a convention
// the model happens to follow.
//
// There is no `tools[]` parameter on /api/v0/chat/completion and no tool-call
// topic in the event stream. A model told a tool exists answers by *typing* a
// JSON object, one character at a time, through ordinary APPEND operations on the
// fragment content. Everything here exists because of that: a client treating
// the result as a normal streaming answer would hold
// `{"name":"get_weather","parameters":{"` with no way to tell a truncated tool
// call from prose.
//
// So the two paths are kept strictly apart. An ordinary chat streams as it always
// did and never enters this code. A request carrying `tools[]` is buffered to
// completion first, so what gets parsed is always whole JSON — the same guarantee
// the native API gives, since it does not stream tool arguments either.

type deepSeekToolSpec struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  jsontext.Value `json:"parameters"`
	} `json:"function"`
}

func (s *deepSeekToolSpec) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type     string `json:"type"`
		Function struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			Parameters  jsontext.Value `json:"parameters"`
		} `json:"function"`
		Name        string         `json:"name"`
		Description string         `json:"description"`
		InputSchema jsontext.Value `json:"input_schema"`
		Parameters  jsontext.Value `json:"parameters"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("deepseek-web: parse tool declaration: %w", err)
	}

	s.Type = raw.Type
	s.Function.Name = raw.Function.Name
	s.Function.Description = raw.Function.Description
	s.Function.Parameters = raw.Function.Parameters

	// The flat fields only fill what the wrapper left empty, so a declaration
	// carrying both spellings resolves to the nested one.
	if s.Function.Name == "" {
		s.Function.Name = raw.Name
	}
	if s.Function.Description == "" {
		s.Function.Description = raw.Description
	}
	if len(s.Function.Parameters) == 0 {
		s.Function.Parameters = raw.InputSchema
	}
	if len(s.Function.Parameters) == 0 {
		s.Function.Parameters = raw.Parameters
	}
	return nil
}

type deepSeekToolRequest struct {
	Name      string
	Arguments string
	// Raw is the exact object text that was parsed. It lets the caller recover
	// whatever the model wrote around the object instead of discarding it.
	Raw string
}

func deepSeekSchemaText(raw jsontext.Value) string {
	if len(raw) == 0 {
		return `{"type":"object","properties":{}}`
	}
	// A stringified schema arrives as a JSON string, not an object.
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		if trimmed := strings.TrimSpace(asString); deepSeekValidJSON(trimmed) {
			return trimmed
		}
		return `{"type":"object","properties":{}}`
	}
	if deepSeekValidJSON(string(raw)) {
		return string(raw)
	}
	return `{"type":"object","properties":{}}`
}

// deepSeekBoundSchemaText renders a declared schema with the request's nonce
// bound into it as a const property, mirroring upstream's
// serializeDeepSeekToolPrompt.
//
// The binding is injected into the schema rather than only described in prose:
// a model reproducing the schema it was shown reproduces the binding, and one
// that copies a schema from an earlier turn copies a nonce that no longer
// matches. With no nonce the schema is rendered unchanged, which is the
// backward-compatible path for a caller that has not minted one.
func deepSeekBoundSchemaText(raw jsontext.Value, nonce ...string) string {
	rendered := deepSeekSchemaText(raw)
	if len(nonce) == 0 || nonce[0] == "" {
		return rendered
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(rendered), &schema); err != nil {
		return rendered
	}
	properties, _ := schema["properties"].(map[string]any)
	if properties == nil {
		properties = map[string]any{}
	}
	properties["_nonce"] = map[string]any{"type": "string", "const": nonce[0]}
	required, _ := schema["required"].([]any)
	names := make([]string, 0, len(required)+1)
	for _, value := range required {
		if name, ok := value.(string); ok {
			names = append(names, name)
		}
	}
	names = append(names, "_nonce")
	slices.Sort(names)
	schema["properties"] = properties
	schema["required"] = names
	encoded, err := marshalStable(schema)
	if err != nil {
		return rendered
	}
	return string(encoded)
}

func deepSeekRenderTools(tools []deepSeekToolSpec, nonce ...string) string {
	var b strings.Builder
	b.WriteString("You have access to the following tools.\n\n<tools>\n")
	for _, tool := range tools {
		if tool.Function.Name == "" {
			continue
		}
		fmt.Fprintf(&b, "{\"name\": %q, \"description\": %q, \"parameters\": %s}\n",
			tool.Function.Name, tool.Function.Description,
			deepSeekBoundSchemaText(tool.Function.Parameters, nonce...))
	}
	b.WriteString("</tools>\n\n")
	b.WriteString("To use a tool, reply with a single JSON object and nothing else: " +
		`{"name": "<tool name>", "arguments": {<arguments matching that tool's parameters>}}` + ". " +
		"Do not wrap it in prose or a code fence.")
	b.WriteString("\n\nThe tool syntax above is the only one this client understands. " +
		"Native markup is not transmitted: a reply made of `invoke`, `parameter` or " +
		"`calls` elements — including any spelled with a DSML namespace — is discarded " +
		"unread, and you will appear to have answered nothing.\n")
	if len(nonce) > 0 && nonce[0] != "" {
		b.WriteString("\n\nEvery tool call must carry the secret binding " +
			`"_nonce": "` + nonce[0] + `" inside its arguments object, exactly as shown. ` +
			"A call without it, or with a different value, is rejected and the turn is lost.\n")
	}
	b.WriteString("\n\nRules for using tools:\n")
	// Without this a model reads its own tool list as a description of what it
	// lacks and refuses the request — "I cannot check live weather, I have no
	// such capability" — even though the tool it needs is right there. Stating
	// that the tools below are installed and runnable is what turns that refusal
	// into the call the user asked for.
	b.WriteString("- The tools above are installed and runnable. You can use them; a " +
		"request is not outside your abilities because it needs one.\n")
	b.WriteString("- Never answer that you lack a capability the list above provides. " +
		"Call the tool instead.\n")
	b.WriteString("- If a request needs information you do not have, call a tool that " +
		"can fetch it before answering.\n")
	// A model that cannot see the difference between itself and its tools
	// refuses with "I have no internet access" while a command tool sits in the
	// list able to fetch exactly that. Only the tools need the network.
	b.WriteString("- A tool that runs commands executes on a real machine with network " +
		"access. \"I have no internet access\" is not a reason to refuse while such " +
		"a tool is declared — the tool has it, even when you do not.\n")
	b.WriteString("- A line reading \"[called <name> with <arguments>]\" means you already " +
		"made that call and its result is the following \"Tool result\" line. Do not repeat it.\n")
	b.WriteString("- Once you have a tool result for what was asked, answer the user in plain " +
		"text. Calling a tool again for the same information is an error.\n")
	// A tool result is the only evidence the model has. Without this rule it
	// fills the gap from memory and presents the numbers as if the call had
	// returned them — a failed command followed by a confident table is the
	// failure mode, and the user cannot tell the data is invented.
	b.WriteString("- A \"Tool result\" line is your only source of fact. Never state a " +
		"figure, date, temperature, price or count that is not in one of those lines, " +
		"and never present invented data as though a tool returned it.\n")
	b.WriteString("- When a tool result is empty, an error, or says nothing was found, " +
		"say so plainly. Do not substitute what you recall, and do not describe output " +
		"that was not returned.\n")
	b.WriteString("- Only call a tool when you actually need data you do not already have.\n")
	b.WriteString("- If several calls are needed, put them all in one reply rather than " +
		"answering one at a time.\n")
	return b.String()
}

func deepSeekExtractToolCalls(text string, tools []deepSeekToolSpec, nonce ...string) []deepSeekToolRequest {
	binding := ""
	if len(nonce) > 0 {
		binding = nonce[0]
	}
	raw := strings.TrimSpace(text)
	if deepSeekHasDSML(raw) {
		return deepSeekExtractDSML(raw, tools, binding)
	}

	// Every call in the answer, not just the first. A model told two cities are
	// involved writes two objects, and returning one leaves the other sitting in
	// the answer as text the user reads as a leaked fragment.
	calls := deepSeekJSONToolCalls(raw, tools)
	if len(calls) == 0 {
		return nil
	}
	// The binding contract: a call that carries `_nonce` must carry this
	// request's, and must satisfy the schema it was declared with. Upstream
	// applies it to every call in the answer and rejects the answer wholesale on
	// the first failure, so one copied envelope cannot cost the client the rest
	// of its calls.
	cleaned, ok := deepSeekFinalizeBoundCalls(calls, tools, binding)
	if !ok {
		return nil
	}
	return cleaned
}

func deepSeekJSONToolCalls(answer string, tools []deepSeekToolSpec) []deepSeekToolRequest {
	objects := deepSeekFindJSONObjects(answer)
	calls := make([]deepSeekToolRequest, 0, len(objects))
	for _, obj := range objects {
		if call, ok := deepSeekParseJSONCall(obj, tools); ok {
			calls = append(calls, call)
		}
	}
	if len(calls) == 0 {
		return nil
	}
	return calls
}

func deepSeekParseJSONCall(obj string, tools []deepSeekToolSpec) (deepSeekToolRequest, bool) {
	var call struct {
		Name      string         `json:"name"`
		Arguments jsontext.Value `json:"arguments"`
		// Some models write "parameters" instead of "arguments"; both are read so
		// a correct call is not discarded over a key name.
		Params jsontext.Value `json:"parameters"`
	}
	if err := json.Unmarshal([]byte(obj), &call); err != nil {
		return deepSeekToolRequest{}, false
	}

	arguments := call.Arguments
	if len(arguments) == 0 {
		arguments = call.Params
	}
	if call.Name == "" || !deepSeekToolDeclared(call.Name, tools) {
		return deepSeekToolRequest{}, false
	}

	encoded := "{}"
	if len(arguments) > 0 {
		if !deepSeekValidJSON(string(arguments)) {
			return deepSeekToolRequest{}, false
		}
		encoded = string(arguments)
	}
	return deepSeekToolRequest{Name: call.Name, Arguments: encoded, Raw: obj}, true
}

func deepSeekToolDeclared(name string, tools []deepSeekToolSpec) bool {
	for _, tool := range tools {
		if tool.Function.Name == name {
			return true
		}
	}
	return false
}

func deepSeekValidJSON(s string) bool {
	var scratch jsontext.Value
	return json.Unmarshal([]byte(s), &scratch) == nil
}

func deepSeekToolCallID(name string) string {
	return "call_" + name + "_" + strconv.FormatUint(deepSeekToolCallSeq.Add(1), 10)
}

var deepSeekToolCallSeq atomic.Uint64

func deepSeekSurroundingText(answer string, raws ...string) string {
	if answer == "" || len(raws) == 0 {
		return ""
	}

	remaining := answer
	surrounding := ""
	for _, raw := range raws {
		if raw == "" {
			continue
		}
		idx := strings.Index(remaining, raw)
		if idx < 0 {
			continue
		}
		surrounding += remaining[:idx]
		remaining = remaining[idx+len(raw):]
	}
	surrounding += remaining

	surrounding = strings.TrimSpace(deepSeekDsmlStripped(surrounding))
	surrounding = deepSeekStripStrayToolTags(surrounding)
	surrounding = strings.TrimSpace(strings.Trim(surrounding, "`"))
	return strings.TrimSpace(strings.TrimPrefix(surrounding, "json"))
}

func deepSeekFindJSONObjects(s string) []string {
	var objects []string
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		end := deepSeekMatchBrace(s, i)
		if end <= i {
			continue
		}
		candidate := s[i : end+1]
		if !deepSeekValidJSON(candidate) {
			continue
		}
		objects = append(objects, candidate)
		// Skip past the object rather than descending into it: braces between
		// these two indices are its own, and a nested object is not a call.
		i = end
	}
	return objects
}

func deepSeekMatchBrace(s string, start int) int {
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case inString:
			// Braces inside a string are literal text.
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}
