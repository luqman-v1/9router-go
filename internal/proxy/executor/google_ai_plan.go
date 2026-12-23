package executor

import (
	"9router/proxy/internal/translator"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ForwardGoogleAiPlan serves the Google AI Ultra plan on the Gemini
// Interactions per-user-quota endpoint (upstream decolua/9router a8dada61,
// open-sse/executors/google-ai-plan.js).
//
// The gateway speaks Gemini-native to this provider: the shared OpenAI→Gemini
// translation has already run before dispatch, so this executor converts the
// Gemini request into an Interactions request and folds the Interactions
// event stream back into Gemini chunks, which the stock Gemini response
// translator serves to the client.
//
// Billing fence: only the plan's OAuth bearer is ever sent. An API key,
// x-goog-user-project and a DPoP proof are all forbidden on this endpoint —
// the proof belongs to the token endpoint alone
// (googleAiPlanForbiddenHeaders).

const (
	// googleAiPlanUserAgent is the plan's own client identity
	// (GOOGLE_AI_PLAN_USER_AGENT upstream).
	googleAiPlanUserAgent = "opencode/2.5.1"
	// googleAiPlanInteractionsPath is the per-user-quota surface: the plan's
	// models are served there and nowhere else on v1beta.
	googleAiPlanInteractionsPath = "/interactions:createPerUserQuota"
	// googleAiPlanPlanName labels every user-facing message.
	googleAiPlanPlanName = "Google AI Ultra plan"

	// googleAiPlanHeadBufferMaxMS bounds how long the executor holds the
	// stream waiting for the first output chunk, so an upfront `error`
	// event reaches the client as an HTTP error instead of a 200 stream
	// (upstream HEAD_BUFFER_MAX_MS).
	googleAiPlanHeadBufferMaxMS = 15_000
	// googleAiPlanResetCountdownMinMS is the wait that reads as "your monthly
	// allowance is spent" rather than a per-minute throttle.
	googleAiPlanResetCountdownMinMS = 300_000
	// googleAiPlanPermissionAttempts is how many times the provisioning 403
	// is retried: an admitted request is charged whether it succeeds or not,
	// and Google finishes provisioning within about a minute.
	googleAiPlanPermissionAttempts = 4

	// googleAiPlanSkipSignature stands in for a thought signature Gemini
	// cannot validate, which the Interactions API accepts in its place.
	googleAiPlanSkipSignature = "skip_thought_signature_validator"
	// googleAiPlanPackedPrefix packs the thought signatures that preceded a
	// call plus the call's own: "gaip1:<thought,thought>:<own>". OpenAI and
	// Claude clients keep only per-call signatures, so this is how the signed
	// thought steps survive to the next turn.
	googleAiPlanPackedPrefix = "gaip1:"
)

// googleAiPlanForbiddenHeaders are the headers a model call must never carry
// (upstream FORBIDDEN_HEADERS). Operator header overrides are filtered
// through it: an x-goog-api-key here would bill the request to a key.
var googleAiPlanForbiddenHeaders = map[string]bool{
	"x-goog-api-key":      true,
	"x-goog-user-project": true,
	"dpop":                true,
	"authorization":       true,
}

// googleAiPlanPermissionDelaysMS is upstream's PERMISSION_PROPAGATION_DELAYS_MS:
// the provisioning 403 backs off on this ladder, because Google finishes
// enabling the plan within about a minute and each attempt is charged.
var googleAiPlanPermissionDelaysMS = []int{2000, 4000, 8000, 15000}

// googleAiPlanPermissionDelay is the default wait between attempts once the
// ladder runs out. A var so a test can shrink the two-second upstream delay.
var googleAiPlanPermissionDelay = 2 * time.Second

// googleAiPlanPermissionPropagation matches the provisioning refusal in a
// 403 body — the one 403 worth retrying.
var googleAiPlanPermissionPropagation = regexp.MustCompile(`(?i)\bpropagation of the new permission may take a few minutes\b`)

// The error classifier's phrase table (upstream's regexes, verbatim semantics).
var (
	googleAiPlanAllowanceText  = regexp.MustCompile(`(?i)\bbreached (?:your monthly|today's)\b[^\n]*?\b(?:allowance|limit)\b`)
	googleAiPlanSanitizedQuota = regexp.MustCompile(`(?i)\brate limit exceeded(?: for model \S+)? \((?:limit: (\d+) )?(?:tokens|requests|usage|allowance) per (?:month|day)\)`)
	googleAiPlanAllowanceQuota = regexp.MustCompile(`Month|Per30Days|Week|PerDay`)
	googleAiPlanUpgradeTier    = regexp.MustCompile(`(?i)\bupgrade your tier\b`)
	googleAiPlanRetryIn        = regexp.MustCompile(`(?i)\bretry in\b`)

	googleAiPlanScopeInsufficient   = regexp.MustCompile(`(?i)\binsufficient authentication scopes\b|ACCESS_TOKEN_SCOPE_INSUFFICIENT`)
	googleAiPlanConfigProblem       = regexp.MustCompile(`(?i)SERVICE_DISABLED|oauth client is not authorized`)
	googleAiPlanUnsupportedLocation = regexp.MustCompile(`(?i)\blocation is not supported\b|\bnot available in your current location\b`)
	googleAiPlanUnsupportedForPlan  = regexp.MustCompile(`(?i)not supported for per-user quota|(?:isn't|aren't) supported for this request`)
)

// googleAiPlanRPCStatus maps a google.rpc status name an error event may
// carry instead of an HTTP code (upstream RPC_STATUS_HTTP).
var googleAiPlanRPCStatus = map[string]int{
	"INVALID_ARGUMENT":    http.StatusBadRequest,
	"FAILED_PRECONDITION": http.StatusBadRequest,
	"UNAUTHENTICATED":     http.StatusUnauthorized,
	"PERMISSION_DENIED":   http.StatusForbidden,
	"NOT_FOUND":           http.StatusNotFound,
	"RESOURCE_EXHAUSTED":  http.StatusTooManyRequests,
	"INTERNAL":            http.StatusInternalServerError,
	"UNAVAILABLE":         http.StatusServiceUnavailable,
	"DEADLINE_EXCEEDED":   http.StatusGatewayTimeout,
}

// googleAiPlanFinishReason maps an Interactions status onto the Gemini
// finishReason (the Gemini translator maps STOP plus calls onto tool_calls).
var googleAiPlanFinishReason = map[string]string{
	"completed":       "STOP",
	"requires_action": "STOP",
	"incomplete":      "MAX_TOKENS",
}

// ---- Interactions request shape ----

// gaipContentPart is one Interactions content part (text or media).
type gaipContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
}

// gaipToolDecl is one Interactions tool declaration.
type gaipToolDecl struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters,omitempty"`
}

// The Interactions input steps. One struct per step type so each step
// carries only the members its type owns.
type (
	gaipThoughtStep struct {
		Type      string            `json:"type"`
		Signature string            `json:"signature"`
		Summary   []gaipContentPart `json:"summary,omitempty"`
	}
	gaipOutputStep struct {
		Type    string            `json:"type"`
		Content []gaipContentPart `json:"content"`
	}
	gaipUserStep struct {
		Type    string            `json:"type"`
		Content []gaipContentPart `json:"content"`
	}
	gaipCallStep struct {
		Type      string         `json:"type"`
		ID        string         `json:"id,omitempty"`
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
		Signature string         `json:"signature,omitempty"`
	}
	gaipResultStep struct {
		Type    string         `json:"type"`
		CallID  string         `json:"call_id"`
		Name    string         `json:"name"`
		Result  jsontext.Value `json:"result"`
		IsError bool           `json:"is_error"`
	}
)

// gaipInteractionsBody is the request body of /interactions:createPerUserQuota.
// store:false and stream:true are the plan's contract: the endpoint is
// stateless, so nothing is retained between turns.
type gaipInteractionsBody struct {
	Model             string         `json:"model"`
	Store             bool           `json:"store"`
	Stream            bool           `json:"stream"`
	SystemInstruction string         `json:"system_instruction,omitempty"`
	Tools             []gaipToolDecl `json:"tools,omitempty"`
	GenerationConfig  map[string]any `json:"generation_config"`
	Input             []any          `json:"input"`
}

// gaipGeminiGenConfig is the slice of generationConfig this lane reads.
type gaipGeminiGenConfig struct {
	ThinkingConfig *struct {
		ThinkingLevel   string `json:"thinkingLevel"`
		IncludeThoughts *bool  `json:"includeThoughts"`
	} `json:"thinkingConfig"`
	MaxOutputTokens *float64 `json:"maxOutputTokens"`
	Temperature     *float64 `json:"temperature"`
	TopP            *float64 `json:"topP"`
	StopSequences   []string `json:"stopSequences"`
}

// gaipGeminiRequest is the slice of a Gemini generateContent body this lane
// reads. The gateway has already translated the client's OpenAI body.
type gaipGeminiRequest struct {
	SystemInstruction *translator.GeminiContent  `json:"systemInstruction"`
	Contents          []translator.GeminiContent `json:"contents"`
	Tools             []translator.GeminiTool    `json:"tools"`
	ToolConfig        map[string]any             `json:"toolConfig"`
	GenerationConfig  jsontext.Value             `json:"generationConfig"`
}

// gaipIsRealSignature reports whether a thought signature can be replayed.
// The skip placeholder and the translator's hardcoded fallback are not real
// signatures: Gemini validates the signature, not the summary, so replaying
// either is refused.
func gaipIsRealSignature(sig string) bool {
	return sig != "" && sig != googleAiPlanSkipSignature &&
		sig != translator.DefaultThinkingSignature &&
		!strings.HasPrefix(sig, googleAiPlanPackedPrefix)
}

// gaipPackSignature packs the thought signatures that preceded a call plus
// the call's own into one per-call signature.
func gaipPackSignature(thoughts []string, own string) string {
	if len(thoughts) == 0 && own == "" {
		return googleAiPlanSkipSignature
	}
	return googleAiPlanPackedPrefix + strings.Join(thoughts, ",") + ":" + own
}

// gaipUnpackSignature is the reverse of gaipPackSignature.
func gaipUnpackSignature(sig string) (thoughts []string, own string) {
	if !strings.HasPrefix(sig, googleAiPlanPackedPrefix) {
		if gaipIsRealSignature(sig) {
			return nil, sig
		}
		return nil, ""
	}
	thoughtList, ownPart, _ := strings.Cut(strings.TrimPrefix(sig, googleAiPlanPackedPrefix), ":")
	for _, t := range strings.Split(thoughtList, ",") {
		if gaipIsRealSignature(t) {
			thoughts = append(thoughts, t)
		}
	}
	if gaipIsRealSignature(ownPart) {
		own = ownPart
	}
	return thoughts, own
}

// gaipMediaContent maps a Gemini inline/file part onto an Interactions media
// part: image, audio and video keep their kind, everything else is a document.
func gaipMediaContent(mimeType string, part gaipContentPart) gaipContentPart {
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	kind, _, _ := strings.Cut(mimeType, "/")
	switch kind {
	case "image", "audio", "video":
	default:
		kind = "document"
	}
	part.Type = kind
	part.MimeType = mimeType
	return part
}

// gaipPartsText joins the text parts of a content into one system instruction.
func gaipPartsText(parts []translator.GeminiPart) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p.Text) != "" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n")
}

// gaipIsResultWrapper reports whether a value nests one more {result: …}
// level, the shape the Gemini translator emits for tool output.
func gaipIsResultWrapper(v any) bool {
	m, ok := v.(map[string]any)
	return ok && len(m) == 1
}

// gaipFunctionResultValue flattens the nested {result:{result:…}} wrappers
// and renders the value an Interactions function_result step carries.
func gaipFunctionResultValue(response any) jsontext.Value {
	value := response
	for gaipIsResultWrapper(value) {
		next, ok := value.(map[string]any)["result"]
		if !ok || next == nil {
			break
		}
		value = next
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) == 0 {
		return jsontext.Value(`""`)
	}
	return jsontext.Value(raw)
}

// gaipContentsToSteps converts Gemini contents[] into Interactions input
// steps. Signed thoughts lead the turn (thought → output → call), exactly as
// the Interactions stream emitted them.
func gaipContentsToSteps(contents []translator.GeminiContent) []any {
	var steps []any
	callSeq := 0
	// A functionResponse without an id answers the oldest unanswered call of
	// that name.
	unanswered := map[string][]string{}

	// appendText folds consecutive model text into one model_output step.
	appendText := func(text string) {
		if n := len(steps); n > 0 {
			if last, ok := steps[n-1].(gaipOutputStep); ok {
				last.Content = append(last.Content, gaipContentPart{Type: "text", Text: text})
				steps[n-1] = last
				return
			}
		}
		steps = append(steps, gaipOutputStep{
			Type:    "model_output",
			Content: []gaipContentPart{{Type: "text", Text: text}},
		})
	}
	nextCallID := func() string {
		callSeq++
		return "call_" + strconv.Itoa(callSeq)
	}

	for _, content := range contents {
		if content.Role == "model" {
			var thoughts []gaipThoughtStep
			type callItem struct {
				fc  *translator.GeminiFunctionCall
				own string
			}
			var calls []callItem
			// modelText collects the turn's text in document order, so the
			// model_output steps are emitted after the thoughts that led them.
			var modelText []string
			for _, part := range content.Parts {
				sig := part.ThoughtSignature
				switch {
				case part.FunctionCall != nil:
					packed, own := gaipUnpackSignature(sig)
					for _, t := range packed {
						thoughts = append(thoughts, gaipThoughtStep{Type: "thought", Signature: t})
					}
					calls = append(calls, callItem{fc: part.FunctionCall, own: own})
				case part.Thought != nil && *part.Thought, part.Text == "" && sig != "":
					// An unsigned thought cannot replay: Gemini validates the
					// signature, not the summary.
					if !gaipIsRealSignature(sig) {
						continue
					}
					step := gaipThoughtStep{Type: "thought", Signature: sig}
					if part.Thought != nil && *part.Thought && strings.TrimSpace(part.Text) != "" {
						step.Summary = []gaipContentPart{{Type: "text", Text: part.Text}}
					}
					thoughts = append(thoughts, step)
				case strings.TrimSpace(part.Text) != "":
					modelText = append(modelText, part.Text)
				}
			}
			// Signed thoughts lead the turn (thought → output → call), exactly
			// as the Interactions stream emitted them.
			steps = append(steps, gaipThoughtStepsAsAny(thoughts)...)
			signed := len(thoughts) > 0
			for _, text := range modelText {
				appendText(text)
			}
			for _, item := range calls {
				id := item.fc.ID
				if id == "" {
					id = nextCallID()
				}
				signature := item.own
				if signature == "" && !signed {
					signature = googleAiPlanSkipSignature
				}
				if item.own != "" {
					signed = true
				}
				args := item.fc.Args
				if args == nil {
					args = map[string]any{}
				}
				steps = append(steps, gaipCallStep{
					Type: "function_call", ID: id, Name: item.fc.Name,
					Arguments: args, Signature: signature,
				})
				if item.fc.ID == "" {
					unanswered[item.fc.Name] = append(unanswered[item.fc.Name], id)
				}
			}
			continue
		}

		// user (and function) role
		var userContent []gaipContentPart
		flushUser := func() {
			if len(userContent) > 0 {
				steps = append(steps, gaipUserStep{Type: "user_input", Content: userContent})
				userContent = nil
			}
		}
		for _, part := range content.Parts {
			if fr := part.FunctionResponse; fr != nil {
				flushUser()
				callID := fr.ID
				if callID == "" {
					if queue := unanswered[fr.Name]; len(queue) > 0 {
						callID, unanswered[fr.Name] = queue[0], queue[1:]
					} else {
						callID = nextCallID()
					}
				}
				var result any
				if fr.Response != nil {
					result = fr.Response.Result
				}
				steps = append(steps, gaipResultStep{
					Type: "function_result", CallID: callID, Name: fr.Name,
					Result: gaipFunctionResultValue(result), IsError: false,
				})
				continue
			}
			if inline := part.InlineData; inline != nil && inline.Data != "" {
				userContent = append(userContent,
					gaipMediaContent(inline.MimeType, gaipContentPart{Data: inline.Data}))
				continue
			}
			if file := part.FileData; file != nil && file.FileUri != "" {
				userContent = append(userContent,
					gaipMediaContent(file.MimeType, gaipContentPart{URI: file.FileUri}))
				continue
			}
			if strings.TrimSpace(part.Text) != "" {
				userContent = append(userContent, gaipContentPart{Type: "text", Text: part.Text})
			}
		}
		flushUser()
	}
	return steps
}

// gaipThoughtStepsAsAny widens the typed thought steps into the mixed input
// slice.
func gaipThoughtStepsAsAny(thoughts []gaipThoughtStep) []any {
	out := make([]any, 0, len(thoughts))
	for _, t := range thoughts {
		out = append(out, t)
	}
	return out
}

// gaipToolsToInteractions converts Gemini function declarations into
// Interactions tools.
func gaipToolsToInteractions(tools []translator.GeminiTool) []gaipToolDecl {
	var out []gaipToolDecl
	for _, tool := range tools {
		for _, fn := range tool.FunctionDeclarations {
			params := fn.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			out = append(out, gaipToolDecl{
				Type: "function", Name: fn.Name, Description: fn.Description, Parameters: params,
			})
		}
	}
	return out
}

// gaipToolChoice maps Gemini's toolConfig onto Interactions' tool_choice.
func gaipToolChoice(toolConfig map[string]any) any {
	cfg, _ := toolConfig["functionCallingConfig"].(map[string]any)
	mode, _ := cfg["mode"].(string)
	mode = strings.ToLower(mode)
	switch mode {
	case "":
		return nil
	case "auto":
		return nil
	case "none":
		return "none"
	case "any":
		if names, ok := cfg["allowedFunctionNames"].([]any); ok && len(names) > 0 {
			allowed := make([]string, 0, len(names))
			for _, n := range names {
				if s, ok := n.(string); ok && s != "" {
					allowed = append(allowed, s)
				}
			}
			return map[string]any{"allowed_tools": map[string]any{"mode": "any", "tools": allowed}}
		}
		return "any"
	}
	return nil
}

// gaipGenerationConfig maps Gemini's generationConfig onto Interactions'.
func gaipGenerationConfig(raw jsontext.Value) map[string]any {
	out := map[string]any{}
	var gc gaipGeminiGenConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &gc); err != nil {
			return out
		}
	}
	if tc := gc.ThinkingConfig; tc != nil && tc.ThinkingLevel != "" {
		out["thinking_level"] = strings.ToLower(tc.ThinkingLevel)
		if tc.IncludeThoughts == nil || *tc.IncludeThoughts {
			out["thinking_summaries"] = "auto"
		}
	}
	if gc.MaxOutputTokens != nil {
		out["max_output_tokens"] = *gc.MaxOutputTokens
	}
	if gc.Temperature != nil {
		out["temperature"] = *gc.Temperature
	}
	if gc.TopP != nil {
		out["top_p"] = *gc.TopP
	}
	if len(gc.StopSequences) > 0 {
		out["stop_sequences"] = gc.StopSequences
	}
	return out
}

// gaipGeminiToInteractions converts a Gemini generateContent body into the
// Interactions request body.
func gaipGeminiToInteractions(model string, body []byte) (*gaipInteractionsBody, error) {
	var req gaipGeminiRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("parse gemini body: %w", err)
	}
	out := &gaipInteractionsBody{
		Model:  strings.TrimPrefix(model, "models/"),
		Store:  false,
		Stream: true,
		Input:  gaipContentsToSteps(req.Contents),
	}
	if req.SystemInstruction != nil {
		if system := gaipPartsText(req.SystemInstruction.Parts); system != "" {
			out.SystemInstruction = system
		}
	}
	if tools := gaipToolsToInteractions(req.Tools); len(tools) > 0 {
		out.Tools = tools
	}
	out.GenerationConfig = gaipGenerationConfig(req.GenerationConfig)
	if choice := gaipToolChoice(req.ToolConfig); choice != nil {
		out.GenerationConfig["tool_choice"] = choice
	}
	return out, nil
}
