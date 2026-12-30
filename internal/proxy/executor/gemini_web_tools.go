package executor

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"

	json "encoding/json/v2"
)

func geminiWebRenderTools(tools []deepSeekToolSpec, toolChoice jsontext.Value) string {
	// "none" means the client declared tools it does not want called. The
	// declarations are not rendered at all: telling the model about a tool
	// it must not use is how a client ends up with a call it did not ask for.
	if geminiWebToolChoice(toolChoice) == geminiWebToolChoiceNone {
		return ""
	}
	var b strings.Builder
	b.WriteString(deepSeekRenderTools(tools))
	switch geminiWebToolChoice(toolChoice) {
	case geminiWebToolChoiceRequired:
		b.WriteString("\n\nYou MUST call one of the tools above in this reply. " +
			"Answering in prose is a failure — the caller is waiting for a tool call.\n")
	case geminiWebToolChoiceNamed:
		name := geminiWebToolChoiceName(toolChoice)
		fmt.Fprintf(&b, "\n\nYou MUST call the tool %q in this reply. "+
			"Answering in prose is a failure — the caller is waiting for that call.\n", name)
	}
	return b.String()
}

type geminiWebToolChoiceMode int

const (
	// geminiWebToolChoiceAuto leaves the choice to the model.
	geminiWebToolChoiceAuto geminiWebToolChoiceMode = iota
	// geminiWebToolChoiceNone forbids any tool call.
	geminiWebToolChoiceNone
	// geminiWebToolChoiceRequired demands a call, of any declared tool.
	geminiWebToolChoiceRequired
	// geminiWebToolChoiceNamed demands one specific tool.
	geminiWebToolChoiceNamed
)

func geminiWebToolChoice(toolChoice jsontext.Value) geminiWebToolChoiceMode {
	if len(toolChoice) == 0 {
		return geminiWebToolChoiceAuto
	}
	var asString string
	if err := json.Unmarshal(toolChoice, &asString); err == nil {
		switch strings.ToLower(strings.TrimSpace(asString)) {
		case "none":
			return geminiWebToolChoiceNone
		case "required", "any":
			return geminiWebToolChoiceRequired
		default:
			return geminiWebToolChoiceAuto
		}
	}
	var asObject struct {
		Type     string `json:"type"`
		Name     string `json:"name"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(toolChoice, &asObject); err != nil {
		return geminiWebToolChoiceAuto
	}
	if strings.EqualFold(asObject.Type, "function") {
		if asObject.Function.Name != "" {
			return geminiWebToolChoiceNamed
		}
		if asObject.Name != "" {
			return geminiWebToolChoiceNamed
		}
		return geminiWebToolChoiceRequired
	}
	return geminiWebToolChoiceAuto
}

func geminiWebToolChoiceName(toolChoice jsontext.Value) string {
	var asObject struct {
		Name     string `json:"name"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(toolChoice, &asObject); err != nil {
		return ""
	}
	if asObject.Function.Name != "" {
		return asObject.Function.Name
	}
	return asObject.Name
}

func geminiWebValidToolArguments(tools []deepSeekToolSpec, name string, arguments string) bool {
	schema := geminiWebToolSchema(tools, name)
	if len(schema) == 0 {
		return true
	}
	var declared struct {
		Type       string                    `json:"type"`
		Properties map[string]jsontext.Value `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(schema, &declared); err != nil {
		// A schema this build cannot read is not a reason to drop the call.
		return true
	}
	wantsObject := declared.Type == "object" || len(declared.Properties) > 0
	if !wantsObject && len(declared.Required) == 0 {
		return true
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
		return false
	}
	for _, required := range declared.Required {
		if _, present := parsed[required]; !present {
			return false
		}
	}
	return true
}

func geminiWebToolSchema(tools []deepSeekToolSpec, name string) jsontext.Value {
	for _, tool := range tools {
		if tool.Function.Name == name {
			return tool.Function.Parameters
		}
	}
	return nil
}
