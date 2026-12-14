package translator

import (
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

// Port of open-sse/translator/request/openai-to-kiro.js: OpenAI Chat
// Completions -> Kiro/CodeWhisperer `conversationState` envelope.
//
// The kiro.dev gateway answers 400 {"message":"Improperly formed
// request.","reason":"REQUEST_BODY_INVALID"} for any body that is not a
// conversationState envelope — a top-level `systemPrompt` is also rejected, so
// the system text travels inside the first user turn's content.
//
// Session replay and tool-spec name canonicalization from the JS version are
// NOT ported. A thinking budget is: internal/thinking writes it onto
// additionalModelRequestFields, which this translator carries onto the
// envelope (upstream 3e57bfc2). This otherwise covers text/image conversations
// plus tool calls and tool results, which is what the dashboard and CLI clients
// send.

const kiroDefaultMaxTokens = 32000

// kiroEmptyUserText mirrors kiroEmptyUserContent in kiroConversation.js: an
// empty user turn would make the model answer "nothing to continue", so a
// neutral placeholder is injected (decolua/9router #4109).
const (
	kiroToolResultsPlaceholder = "Tool results provided."
	kiroEmptyUserPlaceholder   = "continue"
	kiroAssistantPlaceholder   = "..."
)

// KiroTranslateOptions carries the per-connection material the envelope needs.
type KiroTranslateOptions struct {
	// Model is the upstream model id (provider prefix already stripped).
	Model string
	// ProfileArn is the connection's resolved CodeWhisperer profile ARN.
	ProfileArn string
	// ContentPrefix is prepended to the first user turn (system prompt, time
	// context). Empty means only the timestamp is added.
	ContentPrefix string
}

// OpenAIToKiro converts an OpenAI chat-completions body into the Kiro
// conversationState envelope. It returns an error when the conversation cannot
// be shaped into a valid envelope, so callers fail locally instead of spending
// an upstream call that is guaranteed to 400.
func OpenAIToKiro(body []byte, opts KiroTranslateOptions) ([]byte, error) {
	var in struct {
		Messages    []map[string]any `json:"messages"`
		Tools       []map[string]any `json:"tools"`
		Temperature *float64         `json:"temperature"`
		TopP        *float64         `json:"top_p"`
		// AdditionalModelRequestFields carries the thinking budget the thinking
		// pass wrote (internal/thinking writeKiro); Kiro reads it on the
		// envelope, not in the OpenAI body.
		AdditionalModelRequestFields map[string]any `json:"additionalModelRequestFields"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, fmt.Errorf("kiro: parse openai body: %w", err)
	}

	history, current, err := kiroConvertMessages(in.Messages, opts.Model)
	if err != nil {
		return nil, err
	}

	// history excludes currentMessage upstream; the gateway takes the last
	// user turn separately in currentMessage.
	kiroStampModelIDs(history, opts.Model)

	conversationID := newKiroConversationID()
	timestamp := time.Now().UTC().Format(time.RFC3339)
	prefix := strings.TrimSpace(strings.Join([]string{
		opts.ContentPrefix,
		"[Context: Current time is " + timestamp + "]",
	}, "\n\n"))
	currentContent := kiroApplyContentPrefix(current, prefix)

	userInput := map[string]any{
		"content": currentContent,
		"modelId": opts.Model,
		"origin":  "AI_EDITOR",
	}
	if imgs, ok := current["images"].([]any); ok && len(imgs) > 0 {
		userInput["images"] = imgs
	}
	if ctx, ok := current["userInputMessageContext"].(map[string]any); ok && len(ctx) > 0 {
		userInput["userInputMessageContext"] = ctx
	}
	// Kiro has no top-level `tools` array: the catalogue travels on the last
	// user turn. Without it the model invents tools in plain text instead of
	// emitting toolUseEvent, and clients never get tool_calls.
	if specs, _ := kiroNormalizeToolSpecs(in.Tools); len(specs) > 0 {
		userCtx, _ := userInput["userInputMessageContext"].(map[string]any)
		if userCtx == nil {
			userCtx = map[string]any{}
			userInput["userInputMessageContext"] = userCtx
		}
		userCtx["tools"] = specs
	}

	payload := map[string]any{
		"conversationState": map[string]any{
			"chatTriggerType": "MANUAL",
			"conversationId":  conversationID,
			"currentMessage": map[string]any{
				"userInputMessage": userInput,
			},
			"history": history,
		},
	}
	if opts.ProfileArn != "" {
		payload["profileArn"] = opts.ProfileArn
	}
	if len(in.AdditionalModelRequestFields) > 0 {
		payload["additionalModelRequestFields"] = in.AdditionalModelRequestFields
	}

	inference := map[string]any{"maxTokens": kiroDefaultMaxTokens}
	if in.Temperature != nil {
		inference["temperature"] = *in.Temperature
	}
	if in.TopP != nil {
		inference["topP"] = *in.TopP
	}
	payload["inferenceConfig"] = inference

	out, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("kiro: marshal envelope: %w", err)
	}
	return out, nil
}

// kiroConvertMessages maps OpenAI messages onto Kiro turns. system/tool become
// user turns, consecutive same-role turns merge, and the trailing user turn is
// returned separately as the current message.
func kiroConvertMessages(messages []map[string]any, model string) ([]map[string]any, map[string]any, error) {
	var history []map[string]any
	currentRole := ""
	var pendingUser, pendingAssistant []string
	var pendingToolResults, pendingImages []any
	flush := func() {
		switch currentRole {
		case "user":
			content := strings.TrimSpace(strings.Join(pendingUser, "\n\n"))
			if content == "" {
				if len(pendingToolResults) > 0 {
					content = kiroToolResultsPlaceholder
				} else {
					content = kiroEmptyUserPlaceholder
				}
			}
			turn := map[string]any{
				"userInputMessage": map[string]any{
					"content": content,
					"modelId": "",
				},
			}
			if len(pendingImages) > 0 {
				turn["userInputMessage"].(map[string]any)["images"] = pendingImages
			}
			if len(pendingToolResults) > 0 {
				turn["userInputMessage"].(map[string]any)["userInputMessageContext"] = map[string]any{
					"toolResults": pendingToolResults,
				}
			}
			history = append(history, turn)
		case "assistant":
			content := strings.TrimSpace(strings.Join(pendingAssistant, "\n\n"))
			if content == "" {
				content = kiroAssistantPlaceholder
			}
			history = append(history, map[string]any{
				"assistantResponseMessage": map[string]any{"content": content},
			})
		}
		pendingUser = nil
		pendingAssistant = nil
		pendingToolResults = nil
		pendingImages = nil
	}

	for _, msg := range messages {
		if msg == nil {
			continue
		}
		rawRole, _ := msg["role"].(string)
		wasSystem := rawRole == "system" || rawRole == "developer"
		role := rawRole
		if role == "system" || role == "developer" || role == "tool" {
			role = "user"
		}

		if currentRole != "" && role != currentRole {
			flush()
		}
		currentRole = role

		switch role {
		case "user":
			content, images, toolResults := kiroUserContent(msg)
			pendingImages = append(pendingImages, images...)
			pendingToolResults = append(pendingToolResults, toolResults...)
			if content != "" {
				if wasSystem {
					content = "<instructions>\n" + content + "\n</instructions>"
				}
				pendingUser = append(pendingUser, content)
			}
		case "assistant":
			text := kiroAssistantText(msg)
			toolUses := kiroAssistantToolUses(msg)
			if text != "" {
				pendingAssistant = append(pendingAssistant, text)
			}
			if len(toolUses) > 0 {
				flush()
				if n := len(history); n > 0 {
					if arm, ok := history[n-1]["assistantResponseMessage"].(map[string]any); ok {
						arm["toolUses"] = toolUses
					}
				}
				currentRole = ""
			}
		}
	}
	if currentRole != "" {
		flush()
	}

	// A conversation that ends on an assistant turn gets a fresh placeholder
	// user turn, so the final turn is always a user turn.
	if n := len(history); n == 0 || history[n-1]["userInputMessage"] == nil {
		history = append(history, map[string]any{"userInputMessage": map[string]any{
			"content": kiroEmptyUserPlaceholder,
			"modelId": model,
		}})
	}
	history = repairKiroToolPairing(history)

	// The final turn is the current message; the rest stays in history. Return
	// the inner userInputMessage (callers read content/images/context off it).
	n := len(history)
	current := history[n-1]["userInputMessage"].(map[string]any)
	return mergeKiroConsecutiveUsers(history[: n-1 : n-1]), current, nil
}

func syntheticUserTurn(uses map[string]bool, placeholder func(string) map[string]any) map[string]any {
	res := make([]any, 0, len(uses))
	for id := range uses {
		res = append(res, placeholder(id))
	}
	return map[string]any{"userInputMessage": map[string]any{
		"content":                 kiroToolResultsPlaceholder,
		"modelId":                 "",
		"userInputMessageContext": map[string]any{"toolResults": res},
	}}
}

// repairKiroToolPairing enforces Kiro's turn contract: every toolUse must be
// answered by a toolResult in the very next turn, and no toolResult may answer
// nothing. A transcript can arrive missing a result (a tool call that never
// returned) or carrying a stray one; Kiro rejects both with
// TOOL_USE_RESULT_MISMATCH instead of running the turn.
func repairKiroToolPairing(turns []map[string]any) []map[string]any {
	placeholderResult := func(id string) map[string]any {
		return map[string]any{
			"toolUseId": id,
			"status":    "error",
			"content":   []any{map[string]any{"text": "Tool did not return a result."}},
		}
	}
	usesOf := func(turn map[string]any) map[string]bool {
		arm, ok := turn["assistantResponseMessage"].(map[string]any)
		if !ok {
			return nil
		}
		uses, _ := arm["toolUses"].([]any)
		if len(uses) == 0 {
			return nil
		}
		ids := make(map[string]bool, len(uses))
		for _, u := range uses {
			if id, _ := u.(map[string]any)["toolUseId"].(string); id != "" {
				ids[id] = true
			}
		}
		return ids
	}
	resultsOf := func(uim map[string]any) []any {
		ctx, _ := uim["userInputMessageContext"].(map[string]any)
		res, _ := ctx["toolResults"].([]any)
		return res
	}
	out := make([]map[string]any, 0, len(turns)+1)
	var openUses map[string]bool // toolUses of the immediately preceding assistant turn
	for _, turn := range turns {
		uim, isUser := turn["userInputMessage"].(map[string]any)
		if !isUser {
			if openUses != nil {
				// The previous assistant turn is followed by another assistant;
				// Kiro needs a user turn answering the uses in between.
				out = append(out, syntheticUserTurn(openUses, placeholderResult))
			}
			out = append(out, turn)
			openUses = usesOf(turn)
			continue
		}
		ctx, _ := uim["userInputMessageContext"].(map[string]any)
		var res []any
		if openUses != nil {
			answered := map[string]bool{}
			for _, r := range resultsOf(uim) {
				id, _ := r.(map[string]any)["toolUseId"].(string)
				if openUses[id] && !answered[id] {
					answered[id] = true
					res = append(res, r)
				}
			}
			for id := range openUses {
				if !answered[id] {
					res = append(res, placeholderResult(id))
				}
			}
		}
		openUses = nil
		if len(res) == 0 {
			if ctx != nil {
				delete(ctx, "toolResults")
			}
			out = append(out, turn)
			continue
		}
		if ctx == nil {
			ctx = map[string]any{}
			uim["userInputMessageContext"] = ctx
		}
		ctx["toolResults"] = res
		out = append(out, turn)
	}
	return out
}

// kiroUserContent flattens one user/tool message into text, Kiro image blocks
