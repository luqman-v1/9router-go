package translator

import (
	"9router/proxy/internal/providers"
	"9router/proxy/internal/thinking"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

// TranslateOpenAIToGemini converts an OpenAI-compatible request body to Gemini native format.
func TranslateOpenAIToGemini(openaiBody []byte) ([]byte, error) {
	return TranslateOpenAIToGeminiWithSession(openaiBody, "")
}

// TranslateOpenAIToGeminiWithSession is TranslateOpenAIToGemini for a request
// that carries a conversation id. sessionID scopes the thought-signature
// lookup, so a signature stored by another conversation on the same account is
// never replayed here. When sessionID is empty and an apiKeyID is supplied,
// bare-key lookups are namespaced to that key.
func TranslateOpenAIToGeminiWithSession(openaiBody []byte, sessionID string, apiKeyID ...string) ([]byte, error) {
	var oreq struct {
		Model               string         `json:"model"`
		Messages            jsontext.Value `json:"messages"`
		Temperature         *float64       `json:"temperature,omitempty"`
		MaxTokens           *int           `json:"max_tokens,omitempty"`
		MaxCompletionTokens *int           `json:"max_completion_tokens,omitempty"`
		TopP                *float64       `json:"top_p,omitempty"`
		TopK                *int           `json:"top_k,omitempty"`
		Stop                jsontext.Value `json:"stop,omitempty"`
		FrequencyPenalty    *float64       `json:"frequency_penalty,omitempty"`
		PresencePenalty     *float64       `json:"presence_penalty,omitempty"`
		Stream              bool           `json:"stream,omitempty"`
		Tools               jsontext.Value `json:"tools,omitempty"`
		ToolChoice          jsontext.Value `json:"tool_choice,omitempty"`
		// ResponseFormat carries the client's OpenAI response_format (json_object
		// / json_schema). The request is rebuilt field by field below, so a field
		// this struct does not name is a field the Gemini upstream never sees.
		ResponseFormat  jsontext.Value `json:"response_format,omitempty"`
		ReasoningEffort string         `json:"reasoning_effort,omitempty"`
		Thinking        *struct {
			Type         string `json:"type"`
			BudgetTokens int    `json:"budget_tokens"`
		} `json:"thinking,omitempty"`
		ThinkingBudget *int `json:"thinking_budget,omitempty"`
	}
	if err := json.Unmarshal(openaiBody, &oreq); err != nil {
		return nil, fmt.Errorf("parse OpenAI request: %w", err)
	}

	var req GeminiRequest

	// Parse messages
	var msgs []struct {
		Role             string           `json:"role"`
		Content          any              `json:"content"`
		ToolCalls        []OpenAIToolCall `json:"tool_calls,omitempty"`
		ToolCallID       string           `json:"tool_call_id,omitempty"`
		ReasoningContent string           `json:"reasoning_content,omitempty"`
	}
	if err := json.Unmarshal(oreq.Messages, &msgs); err != nil {
		return nil, fmt.Errorf("parse messages: %w", err)
	}

	// Pre-map tool_call_id -> function names from assistant messages, queued per
	// id. An OpenAI tool_call_id is only unique within its own assistant turn, so
	// a long agent session can reuse one id for two different tools; a plain
	// id->name map keeps only the LAST name and an earlier turn's tool result
	// would then be renamed to the later tool. Each tool result consumes the
	// oldest unconsumed name for its id, so a functionResponse always answers the
	// functionCall it belongs to. Parity with decolua/9router #4273 / #4589.
	tcID2Names := make(map[string][]string)
	tcID2Name := make(map[string]string)
	for _, msg := range msgs {
		if msg.Role != "assistant" {
			continue
		}
		for _, tc := range msg.ToolCalls {
			if tc.ID == "" || tc.Function.Name == "" {
				continue
			}
			cleanID := geminiCleanToolCallID(tc.ID)
			tcID2Names[tc.ID] = append(tcID2Names[tc.ID], tc.Function.Name)
			if cleanID != tc.ID {
				tcID2Names[cleanID] = append(tcID2Names[cleanID], tc.Function.Name)
			}
			tcID2Name[tc.ID] = tc.Function.Name
			if cleanID != tc.ID {
				tcID2Name[cleanID] = tc.Function.Name
			}
		}
	}

	// Cursor into tcID2Names: each tool result takes the oldest unconsumed name
	// for its id, so a reused tool_call_id cannot rename an earlier turn.
	tcNameCursor := make(map[string]int)

	// Gemini rejects a request whose functionCall ids repeat anywhere in the
	// history, while an OpenAI tool_call_id is only unique within its own
	// assistant turn. The uniquifier rewrites a repeated id to `<id>-2`, `-3`…
	// as it is emitted, and geminiToolCallIDs queues those emitted ids per
	// original id so the matching functionResponse answers with the same one.
	//
	// Uniqueness is per OCCURRENCE, not per id: two calls sharing an id must
	// end up with different emitted ids, so the mapping is consumed in document
	// order rather than memoised by id. Ids that were already unique pass
	// through untouched, leaving a valid conversation byte-identical.
	toolCallIDUniquifier := newToolCallIDUniquifier()
	geminiToolCallIDs := make(map[string][]string)
	toolIDCursor := make(map[string]int)

	var systemParts []GeminiPart
	for _, msg := range msgs {
		switch msg.Role {
		case "system":
			content := extractContentString(msg.Content)
			if strings.TrimSpace(content) != "" {
				systemParts = append(systemParts, GeminiPart{Text: content})
			}
		case "user":
			parts := convertContentToGeminiParts(msg.Content)
			if len(parts) > 0 {
				req.Contents = append(req.Contents, GeminiContent{Role: "user", Parts: parts})
			}

		case "assistant":
			var parts []GeminiPart

			// Text content
			hasText := false
			if contentStr, ok := msg.Content.(string); ok && contentStr != "" {
				parts = append(parts, GeminiPart{Text: contentStr})
				hasText = true
			} else if contentArr, ok := msg.Content.([]any); ok {
				for _, item := range contentArr {
					if m, ok := item.(map[string]any); ok {
						if text, ok := m["text"].(string); ok && text != "" {
							parts = append(parts, GeminiPart{Text: text})
							hasText = true
						}
					}
				}
			}

			// If there is no text content and no tool calls, use reasoning_content as plain text.
			// Do NOT emit reasoning_content as a thought: true part in history because Gemini
			// requires valid cryptographic signatures on thought: true parts and rejects unsigned
			// thoughts with "Corrupted thought signature".
			if !hasText && len(msg.ToolCalls) == 0 && msg.ReasoningContent != "" {
				parts = append(parts, GeminiPart{Text: msg.ReasoningContent})
			}

			// Tool calls → functionCall parts
			firstFunctionCallSeen := false
			for _, tc := range msg.ToolCalls {
				var args map[string]any
				if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
					args = make(map[string]any)
				}
				ts := extractThoughtSig(tc.ID)
				if ts == "" {
					var apiKey string
					if len(apiKeyID) > 0 {
						apiKey = apiKeyID[0]
					}
					ts = GetGeminiThoughtSignature(tc.ID, sessionID, oreq.Model, apiKey)
				}
				ts = NormalizeGeminiThoughtSignature(ts)
				if ts == "" && !firstFunctionCallSeen {
					ts = DefaultThinkingSignature
				}
				firstFunctionCallSeen = true
				// Gemini validates functionCall id uniqueness across the WHOLE
				// history and rejects the entire request with 400
				// INVALID_ARGUMENT when one repeats. An OpenAI tool_call_id is
				// only unique within its own assistant turn, so a long agent
				// session can legitimately emit call_51859 at turn 14 and
				// again at turn 22. Parity with openai-to-gemini.js.
				//
				// The uniquifier keys on the CLEAN id: the "__ts__<sig>"
				// suffix is this gateway's private transport and must never
				// reach the wire. Uniqueness is a property of the id Gemini
				// sees, so that is the id to make unique.
				cleanToolID := geminiCleanToolCallID(tc.ID)
				emitID := toolCallIDUniquifier.next(cleanToolID)
				geminiToolCallIDs[cleanToolID] = append(geminiToolCallIDs[cleanToolID], emitID)
				if tc.ID != cleanToolID {
					geminiToolCallIDs[tc.ID] = append(geminiToolCallIDs[tc.ID], emitID)
				}
				gp := GeminiPart{FunctionCall: &GeminiFunctionCall{
					Name: tc.Function.Name,
					Args: args,
					ID:   emitID,
				}, ThoughtSignature: ts}
				parts = append(parts, gp)
			}

			if len(parts) > 0 {
				req.Contents = append(req.Contents, GeminiContent{Role: "model", Parts: parts})
			}

		case "tool":
			content := extractContentString(msg.Content)
			cleanID := geminiCleanToolCallID(msg.ToolCallID)
			// Prefer what the request itself proves (the assistant turn that
			// made the call), then this gateway's own record of ids it minted.
			// The id is never parsed: it may be Gemini's opaque token, in which
			// case a "call_<name>_<n>" reading would invent a tool name.
			name := nextToolNameForID(tcID2Names, tcID2Name, tcNameCursor, msg.ToolCallID, cleanID)
			if name == "" {
				name = GetGeminiToolCallName(msg.ToolCallID, "")
			}
			if name == "" {
				name = cleanID
			}
			// Tool result content may be plain text or JSON.
			// Gemini requires the result to be valid JSON.
			var resultValue any
			if jsontext.Value(content).IsValid() {
				resultValue = jsontext.Value(content)
			} else {
				// Wrap plain text as a JSON object
				resultValue = map[string]string{"output": content}
			}
			// The response must carry the id the CALL was emitted with, or
			// Gemini pairs it with nothing. Consume the queue in the same
			// document order the calls were emitted in.
			respID := cleanID
			for _, key := range [2]string{msg.ToolCallID, cleanID} {
				queued := geminiToolCallIDs[key]
				i := toolIDCursor[key]
				if i < len(queued) {
					respID = queued[i]
					toolIDCursor[key] = i + 1
					break
				}
			}
			parts := []GeminiPart{{
				FunctionResponse: &GeminiFunctionResp{
					Name:     name,
					ID:       respID,
					Response: &GeminiFuncResp{Result: resultValue},
				},
			}}
			parts = append(parts, geminiToolMediaParts(msg.Content)...)
			req.Contents = append(req.Contents, GeminiContent{Role: "user", Parts: parts})
		}
	}
	if len(systemParts) > 0 {
		req.SystemInstruction = &GeminiContent{
			Role:  "user",
			Parts: systemParts,
		}
	}

	// Normalize Gemini contents: merge adjacent same-role messages, strip empty parts,
	// and ensure first turn is "user" (parity with decolua/9router v0.5.75 #e7b5f09).
	req.Contents = NormalizeGeminiContentsForModel(req.Contents, oreq.Model)

	// Tools
	// tool_choice maps to Gemini toolConfig mode:
	//   "none"   -> NONE  (don't call any tool; don't send tool declarations)
	//   "required" -> ANY (force at least one tool call)
	//   "auto"/unset -> VALIDATED (default)
	toolConfigMode := "VALIDATED"
	toolChoiceStr := ""
	if len(oreq.ToolChoice) > 0 {
		var s string
		if json.Unmarshal(oreq.ToolChoice, &s) == nil {
			toolChoiceStr = s
		}
	}
	if toolChoiceStr != "" {
		switch toolChoiceStr {
		case "none":
			toolConfigMode = "NONE"
		case "required":
			toolConfigMode = "ANY"
		}
	}
	if toolChoiceStr != "none" && len(oreq.Tools) > 0 {
		var openaiTools []OpenAITool
		if err := json.Unmarshal(oreq.Tools, &openaiTools); err != nil {
			return nil, fmt.Errorf("parse tools: %w", err)
		}
		var decls []GeminiFunctionDecl
		for _, t := range openaiTools {
			params := t.Function.Parameters
			params = CleanParametersSchema(params)
			decls = append(decls, GeminiFunctionDecl{
				Name:        t.Function.Name,
				Description: t.Function.Description,
				Parameters:  params,
			})
		}
		if len(decls) > 0 {
			req.Tools = []GeminiTool{{FunctionDeclarations: decls}}
			req.ToolConfig = map[string]any{
				"functionCallingConfig": map[string]any{
					"mode": toolConfigMode,
				},
			}
		}
	}
	if toolChoiceStr == "none" && req.ToolConfig == nil {
		// No tool declarations but tool_choice: none — still tell Gemini not to
		// invoke any built-in capability.
		req.ToolConfig = map[string]any{
			"functionCallingConfig": map[string]any{
				"mode": "NONE",
			},
		}
	}

	// Generation config
	genConfig := make(map[string]any)
	isGemini4 := isGemini4Model(oreq.Model)
	if !isGemini4 {
		if oreq.Temperature != nil {
			genConfig["temperature"] = *oreq.Temperature
		}
		if oreq.TopP != nil {
			genConfig["topP"] = *oreq.TopP
		}
		if oreq.TopK != nil {
			genConfig["topK"] = *oreq.TopK
		}
		if oreq.FrequencyPenalty != nil {
			genConfig["frequencyPenalty"] = *oreq.FrequencyPenalty
		}
		if oreq.PresencePenalty != nil {
			genConfig["presencePenalty"] = *oreq.PresencePenalty
		}
	}
	// OpenAI stop is a string or a string array; claudeStopSequences already
	// validates exactly that shape into []string.
	if stopSeqs := claudeStopSequences(oreq.Stop); stopSeqs != nil {
		genConfig["stopSequences"] = stopSeqs
	}
	maxTokens := oreq.MaxTokens
	if maxTokens == nil {
		maxTokens = oreq.MaxCompletionTokens
	}

	// Unified thinking intent, same precedence the old chain used
	// (reasoning_effort, then thinking object, then thinking_budget).
	probe := map[string]any{}
	if oreq.ReasoningEffort != "" {
		probe["reasoning_effort"] = oreq.ReasoningEffort
	}
	if oreq.Thinking != nil {
		probe["thinking"] = map[string]any{"type": oreq.Thinking.Type, "budget_tokens": oreq.Thinking.BudgetTokens}
	}
	if oreq.ThinkingBudget != nil {
		probe["thinking_budget"] = *oreq.ThinkingBudget
		probe["enable_thinking"] = true
	}
	intent := thinking.Extract(probe)
	// Parse include_thoughts / includeThoughts from the raw OpenAI body for the
	// gemini-level wire format. includeThoughts defaults to true when thinking
	// is active on the wire (level != "minimal" after clamping); the client can
	// opt out with include_thoughts: false / includeThoughts: false. When the
	// effective level is "minimal" (no thinking), GeminiConfig ignores it.
	if intent != nil {
		var raw map[string]any
		if err := json.Unmarshal(openaiBody, &raw); err == nil {
			if v, ok := raw["include_thoughts"]; ok {
				if b, ok := v.(bool); ok {
					intent.IncludeThoughts = &b
				}
			}
			if intent.IncludeThoughts == nil {
				if v, ok := raw["includeThoughts"]; ok {
					if b, ok := v.(bool); ok {
						intent.IncludeThoughts = &b
					}
				}
			}
		}
	}
	// The capability rows are model patterns, and the pattern table carries no
	// provider scope, so the lookup is provider-agnostic by design: a vendor
	// prefix on the model id is stripped and the global row for the bare id
	// decides the wire format.
	caps := providers.GetCapabilitiesForModel("", oreq.Model)
	supported := providers.GetThinkingLevels("", oreq.Model)
	if tc, floor := thinking.GeminiConfig(intent, caps.ThinkingFormat, caps, supported); tc != nil {
		genConfig["thinkingConfig"] = tc
		if floor > 0 {
			// Raise maxOutputTokens to the floor, never above caps.MaxOutput.
			target := floor
			if caps.MaxOutput > 0 && caps.MaxOutput < target {
				target = caps.MaxOutput
			}
			if maxTokens == nil || *maxTokens < target {
				maxTokens = &target
			}
		}
	}
	if maxTokens != nil {
		genConfig["maxOutputTokens"] = *maxTokens
	}
	// Carry the client's OpenAI response_format onto Gemini's native structured
	// output (generationConfig.responseMimeType / responseJsonSchema). Without
	// this, a client asking for JSON got free text silently: the request is
	// rebuilt field by field, and response_format was dropped on the way.
	// Parity with KeiRouter transform.geminiResponseFormat.
	if mime, schema, ok := geminiResponseFormat(oreq.ResponseFormat); ok {
		genConfig["responseMimeType"] = mime
		if schema != nil {
			genConfig["responseJsonSchema"] = schema
		}
	}
	if len(genConfig) > 0 {
		configJSON, err := json.Marshal(genConfig, json.Deterministic(true))
		if err != nil {
			return nil, fmt.Errorf("marshal generation config: %w", err)
		}
		req.GenerationConfig = configJSON
	}

	out, err := json.Marshal(req, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("marshal gemini request: %w", err)
	}
	return out, nil
}

func isGemini4Model(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "gemini-4") || strings.Contains(m, "gemini-argon")
}

// moveFunctionResponsesLast places all functionResponse parts at the end of the parts array for Gemini 4 models.
func moveFunctionResponsesLast(parts []GeminiPart) []GeminiPart {
	var nonResp []GeminiPart
	var resp []GeminiPart
	for _, p := range parts {
		if p.FunctionResponse != nil {
			resp = append(resp, p)
		} else {
			nonResp = append(nonResp, p)
		}
	}
	if len(resp) == 0 {
		return parts
	}
	return append(nonResp, resp...)
}

func extractThoughtSig(id string) string {
	const sep = "__ts__"
	if _, after, ok := strings.CutLast(id, sep); ok && after != "" {
		return NormalizeGeminiThoughtSignature(after)
	}
	return ""
}

// geminiCleanToolCallID drops the "__ts__<sig>" transport suffix from a tool
// call id, leaving the id the client actually sees. The suffix is a 9router-go
// encoding for carrying a thought signature back to Gemini, so it must never
// reach the wire nor appear on one side of a call/response pair only.
func geminiCleanToolCallID(id string) string {
	if ts := strings.LastIndex(id, "__ts__"); ts != -1 {
		return id[:ts]
	}
	return id
}

// toolCallIDUniquifier rewrites duplicate tool_call_ids so every emitted
// functionCall id is unique across the whole request.
//
// Gemini validates id uniqueness over the entire history and answers
// 400 INVALID_ARGUMENT otherwise, while an OpenAI tool_call_id is only unique
// within its own assistant turn. Parity with createToolCallIdUniquifier in
// open-sse/translator/request/openai-to-gemini.js.
type toolCallIDUniquifier struct {
	used map[string]bool
}

func newToolCallIDUniquifier() *toolCallIDUniquifier {
	return &toolCallIDUniquifier{used: make(map[string]bool)}
}

// next returns an id unique among those already handed out. The state is
// deliberately NOT a map from id to a fixed replacement: two calls sharing an
// id must end up with two DIFFERENT emitted ids, so each call takes the next
// free slot rather than looking up a memoised answer.
func (u *toolCallIDUniquifier) next(id string) string {
	if id == "" {
		return id
	}
	if !u.used[id] {
		u.used[id] = true
		return id
	}
	// An id may already end in "-2"; keep counting rather than collide again.
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d", id, n)
		if !u.used[candidate] {
			u.used[candidate] = true
			return candidate
		}
	}
}

// geminiToolCallID resolves the tool_call id for a functionCall part. Gemini's
// own id wins when present: it is the only id Gemini will match a
// functionResponse against. The generated form carries the tool name for
// readability and the call's index for uniqueness — two parts in one chunk are
// emitted inside a single clock tick, so UnixNano alone collides and the client
// cannot match a result to its call.
// Parity with `functionCall.id || \`${name}-${Date.now()}-${index}\“ in
// open-sse/translator/response/gemini-to-openai.js.
func geminiToolCallID(geminiID, name string, index int) string {
	if geminiID != "" {
		return geminiID
	}
	return fmt.Sprintf("call_%s_%d_%d", name, time.Now().UnixNano(), index)
}
