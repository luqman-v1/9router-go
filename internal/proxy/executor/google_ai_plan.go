package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	"9router/proxy/internal/translator"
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

// ---- Interactions response fold ----

// gaipEvent is one Interactions stream event.
type gaipEvent struct {
	EventType   string           `json:"event_type"`
	Index       *int             `json:"index"`
	Step        *gaipEventStep   `json:"step"`
	Delta       *gaipEventDelta  `json:"delta"`
	Interaction *gaipInteraction `json:"interaction"`
	Error       *gaipRPCError    `json:"error"`
}

type (
	gaipEventStep struct {
		Type      string            `json:"type"`
		ID        string            `json:"id"`
		Name      string            `json:"name"`
		Arguments map[string]any    `json:"arguments"`
		Signature string            `json:"signature"`
		Content   []gaipContentPart `json:"content"`
		Summary   []gaipContentPart `json:"summary"`
	}
	gaipEventDelta struct {
		Type      string           `json:"type"`
		Text      string           `json:"text"`
		Arguments string           `json:"arguments"`
		Signature string           `json:"signature"`
		Content   *gaipContentPart `json:"content"`
	}
	gaipInteraction struct {
		Status string        `json:"status"`
		Error  *gaipRPCError `json:"error"`
		Usage  *gaipUsage    `json:"usage"`
	}
	gaipUsage struct {
		TotalInputTokens   int `json:"total_input_tokens"`
		TotalCachedTokens  int `json:"total_cached_tokens"`
		TotalOutputTokens  int `json:"total_output_tokens"`
		TotalThoughtTokens int `json:"total_thought_tokens"`
		TotalTokens        int `json:"total_tokens"`
	}
	gaipRPCError struct {
		Code    any    `json:"code"`
		Message string `json:"message"`
		Details []any  `json:"details"`
	}
)

// gaipEmittedPart is one part of a Gemini response candidate.
type gaipEmittedPart struct {
	Text             string           `json:"text,omitempty"`
	Thought          bool             `json:"thought,omitempty"`
	ThoughtSignature string           `json:"thoughtSignature,omitempty"`
	FunctionCall     *gaipEmittedCall `json:"functionCall,omitempty"`
}

type gaipEmittedCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// gaipChunk is one Gemini generateContent response chunk.
type gaipChunk struct {
	Candidates    []gaipCandidate `json:"candidates"`
	UsageMetadata *gaipUsageMeta  `json:"usageMetadata,omitempty"`
	ModelVersion  string          `json:"modelVersion"`
	ResponseID    string          `json:"responseId"`
}

type (
	gaipCandidate struct {
		Content      gaipContent `json:"content"`
		Index        int         `json:"index"`
		FinishReason string      `json:"finishReason,omitempty"`
	}
	gaipContent struct {
		Role  string            `json:"role"`
		Parts []gaipEmittedPart `json:"parts"`
	}
	gaipUsageMeta struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		CachedContentTokenCount int `json:"cachedContentTokenCount"`
		CandidatesTokenCount    int `json:"candidatesTokenCount"`
		ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		TotalTokenCount         int `json:"totalTokenCount"`
	}
)

// gaipOpenStep is a step whose stop event has not arrived yet.
type gaipOpenStep struct {
	kind      string // thought | text | call
	signature string
	id, name  string
	args      strings.Builder
}

// gaipFold folds Interactions stream events into Gemini chunks. push returns
// the chunks one event produced; completed turns true on
// interaction.completed, and error carries the upstream failure.
type gaipFold struct {
	model      string
	responseID string
	open       map[int]*gaipOpenStep
	completed  bool
	err        *gaipRPCError
	parts      []gaipEmittedPart
	// pendingThoughts are thought signatures not yet attached to a call:
	// they pack onto the next call, or stay replayable at the end.
	pendingThoughts []string
	finishReason    string
	usage           *gaipUsage
}

func newGaipFold(model string) *gaipFold {
	return &gaipFold{
		model:      model,
		responseID: "gaip-" + strconv.FormatInt(time.Now().UnixMilli(), 36),
		open:       map[int]*gaipOpenStep{},
	}
}

// gaipChunkFor builds one Gemini chunk from parts.
func (f *gaipFold) chunkFor(parts []gaipEmittedPart, finishReason string, usage *gaipUsage) gaipChunk {
	chunk := gaipChunk{
		Candidates:   []gaipCandidate{{Content: gaipContent{Role: "model", Parts: parts}, Index: 0}},
		ModelVersion: f.model,
		ResponseID:   f.responseID,
	}
	if finishReason != "" {
		chunk.Candidates[0].FinishReason = finishReason
	}
	if usage != nil {
		chunk.UsageMetadata = &gaipUsageMeta{
			PromptTokenCount:        usage.TotalInputTokens,
			CachedContentTokenCount: usage.TotalCachedTokens,
			CandidatesTokenCount:    usage.TotalOutputTokens,
			ThoughtsTokenCount:      usage.TotalThoughtTokens,
			TotalTokenCount:         usage.TotalTokens,
		}
	}
	return chunk
}

func (f *gaipFold) emit(part gaipEmittedPart) gaipChunk {
	f.parts = append(f.parts, part)
	return f.chunkFor([]gaipEmittedPart{part}, "", nil)
}

// gaipOpenStepAt returns the open step at index, creating it from the step's
// own type when none exists yet (a delta can arrive before its step.start).
func (f *gaipFold) openStepAt(index int, typ string, step *gaipEventStep) *gaipOpenStep {
	if existing, ok := f.open[index]; ok {
		return existing
	}
	kind := ""
	switch typ {
	case "thought":
		kind = "thought"
	case "model_output":
		kind = "text"
	case "function_call":
		kind = "call"
	}
	if kind == "" {
		return nil
	}
	entry := &gaipOpenStep{kind: kind}
	if step != nil {
		entry.signature = step.Signature
		entry.id, entry.name = step.ID, step.Name
		if step.Arguments != nil {
			if raw, err := json.Marshal(step.Arguments); err == nil {
				entry.args.Write(raw)
			}
		}
	}
	f.open[index] = entry
	return entry
}

// closeStep flushes the step at index: a thought collects its signature, a
// call emits the functionCall part with the thoughts packed onto it.
func (f *gaipFold) closeStep(index int) []gaipChunk {
	entry, ok := f.open[index]
	if !ok {
		return nil
	}
	delete(f.open, index)
	switch entry.kind {
	case "thought":
		if gaipIsRealSignature(entry.signature) {
			f.pendingThoughts = append(f.pendingThoughts, entry.signature)
		}
		return nil
	case "call":
		var args map[string]any
		raw := entry.args.String()
		if raw != "" {
			_ = json.Unmarshal([]byte(raw), &args)
		}
		if args == nil {
			args = map[string]any{}
		}
		part := gaipEmittedPart{
			FunctionCall: &gaipEmittedCall{ID: entry.id, Name: entry.name, Args: args},
			// The Gemini translator stores this per call id; packing keeps
			// the thoughts replayable on the next turn.
			ThoughtSignature: gaipPackSignature(f.pendingThoughts, entry.signature),
		}
		f.pendingThoughts = nil
		return []gaipChunk{f.emit(part)}
	}
	return nil
}

func (f *gaipFold) closeAll() []gaipChunk {
	var out []gaipChunk
	for index := range f.open {
		out = append(out, f.closeStep(index)...)
	}
	return out
}

// push folds one Interactions event into Gemini chunks.
func (f *gaipFold) push(event *gaipEvent) []gaipChunk {
	if event == nil {
		return nil
	}
	switch event.EventType {
	case "step.start":
		if event.Index == nil || event.Step == nil {
			return nil
		}
		entry := f.openStepAt(*event.Index, event.Step.Type, event.Step)
		if entry == nil {
			return nil
		}
		var out []gaipChunk
		switch entry.kind {
		case "thought":
			for _, p := range event.Step.Summary {
				if p.Text != "" {
					out = append(out, f.emit(gaipEmittedPart{Thought: true, Text: p.Text}))
				}
			}
		case "text":
			for _, p := range event.Step.Content {
				if p.Text != "" {
					out = append(out, f.emit(gaipEmittedPart{Text: p.Text}))
				}
			}
		}
		return out

	case "step.delta":
		if event.Index == nil || event.Delta == nil {
			return nil
		}
		entry := f.openStepAt(*event.Index, gaipDeltaStepType(event.Delta.Type), nil)
		if entry == nil {
			return nil
		}
		var out []gaipChunk
		switch d := event.Delta; {
		case d.Type == "thought_summary" && entry.kind == "thought" && d.Content != nil && d.Content.Text != "":
			out = append(out, f.emit(gaipEmittedPart{Thought: true, Text: d.Content.Text}))
		case d.Type == "thought_signature" && d.Signature != "" && entry.kind != "text":
			entry.signature = d.Signature
		case d.Type == "text" && entry.kind == "text" && d.Text != "":
			out = append(out, f.emit(gaipEmittedPart{Text: d.Text}))
		case d.Type == "arguments_delta" && entry.kind == "call" && d.Arguments != "":
			entry.args.WriteString(d.Arguments)
		}
		return out

	case "step.stop":
		if event.Index == nil {
			return nil
		}
		return f.closeStep(*event.Index)

	case "interaction.completed":
		out := f.closeAll()
		interaction := event.Interaction
		if interaction == nil {
			interaction = &gaipInteraction{}
		}
		finishReason := googleAiPlanFinishReason[interaction.Status]
		if finishReason == "" {
			// failed / cancelled / unknown: never report a partial answer as
			// a success.
			f.err = interaction.Error
			if f.err == nil {
				f.err = &gaipRPCError{}
			}
			if f.err.Code == nil {
				f.err.Code = http.StatusBadGateway
			}
			if f.err.Message == "" {
				f.err.Message = fmt.Sprintf("Google AI plan interaction ended with status %q", interaction.Status)
			}
			return out
		}
		// Thoughts with no call after them stay replayable for Gemini-native
		// clients.
		for _, sig := range f.pendingThoughts {
			out = append(out, f.emit(gaipEmittedPart{ThoughtSignature: sig}))
		}
		f.pendingThoughts = nil
		f.finishReason = finishReason
		f.usage = interaction.Usage
		out = append(out, f.chunkFor(nil, finishReason, interaction.Usage))
		f.completed = true
		return out

	case "error":
		out := f.closeAll()
		if event.Error != nil {
			f.err = event.Error
		} else {
			f.err = &gaipRPCError{Message: "Google AI plan stream error"}
		}
		return out
	}
	// interaction.created / interaction.status_update carry nothing to render.
	return nil
}

// gaipDeltaStepType names the step a delta belongs to when its step.start has
// not arrived yet.
func gaipDeltaStepType(deltaType string) string {
	switch deltaType {
	case "text":
		return "model_output"
	case "arguments_delta":
		return "function_call"
	case "thought_summary", "thought_signature":
		return "thought"
	}
	return ""
}

// toJSON merges adjacent text and thought deltas into the single Gemini
// response a non-stream client reads.
func (f *gaipFold) toJSON() gaipChunk {
	var merged []gaipEmittedPart
	for _, part := range f.parts {
		isText := part.Text != "" && part.FunctionCall == nil && part.ThoughtSignature == ""
		if n := len(merged); isText && n > 0 {
			last := merged[n-1]
			if last.Text != "" && last.FunctionCall == nil && last.ThoughtSignature == "" && last.Thought == part.Thought {
				last.Text += part.Text
				merged[n-1] = last
				continue
			}
		}
		merged = append(merged, part)
	}
	finish := f.finishReason
	if finish == "" {
		finish = "STOP"
	}
	return f.chunkFor(merged, finish, f.usage)
}

// gaipParseSSELine parses one SSE `data:` line into an event. Anything that is
// not a data line, is empty, is [DONE] or is not JSON is skipped, exactly as
// upstream does: one malformed frame must not end a turn.
func gaipParseSSELine(line string) *gaipEvent {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return nil
	}
	payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	if payload == "" || payload == "[DONE]" {
		return nil
	}
	var event gaipEvent
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		return nil
	}
	return &event
}

// gaipReadEvents reads the SSE body of an Interactions stream, yielding the
// parsed events. The final read is flushed so a body that ends without a
// trailing newline still delivers its last frame.
type gaipSSEReader struct {
	src     io.Reader
	scanner *bufio.Scanner
}

func newGaipSSEReader(src io.Reader) *gaipSSEReader {
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	return &gaipSSEReader{src: src, scanner: scanner}
}

func (r *gaipSSEReader) next() (*gaipEvent, bool) {
	for r.scanner.Scan() {
		if event := gaipParseSSELine(r.scanner.Text()); event != nil {
			return event, true
		}
	}
	return nil, false
}

// gaipErrorStatus names the HTTP status an Interactions error carries, from
// its numeric code or its google.rpc status name.
func gaipErrorStatus(err *gaipRPCError) int {
	if err == nil {
		return http.StatusBadGateway
	}
	switch code := err.Code.(type) {
	case float64:
		if code >= 400 && code <= 599 {
			return int(code)
		}
	case string:
		if status, ok := googleAiPlanRPCStatus[code]; ok {
			return status
		}
	}
	return http.StatusBadGateway
}

// gaipStreamFrames renders chunks as Gemini SSE frames.
func gaipStreamFrames(chunks []gaipChunk) []byte {
	var out []byte
	for _, chunk := range chunks {
		raw, err := json.Marshal(chunk)
		if err != nil {
			continue
		}
		out = append(out, "data: "...)
		out = append(out, raw...)
		out = append(out, '\n', '\n')
	}
	return out
}

// gaipFoldSource converts an Interactions SSE body into Gemini SSE frames on
// a pipe, so the head-buffering read can be bounded by a deadline while the
// fold itself keeps running in the background.
type gaipFoldSource struct {
	pipe   *io.PipeWriter
	reader *io.PipeReader
	fold   *gaipFold
	// failure is the error the pipe closed with, readable once it closes.
	failure error
}

func newGaipFoldSource(body io.Reader, model string) *gaipFoldSource {
	pipeReader, pipeWriter := io.Pipe()
	src := &gaipFoldSource{pipe: pipeWriter, fold: newGaipFold(model)}
	src.reader = pipeReader
	go src.run(body)
	return src
}

// reader is the end the stream writer consumes.
func (s *gaipFoldSource) run(body io.Reader) {
	reader := newGaipSSEReader(body)
	for {
		event, ok := reader.next()
		if !ok {
			if s.fold.err == nil && !s.fold.completed {
				s.failure = errGaipStreamEnded
				_ = s.pipe.CloseWithError(s.failure)
				return
			}
			_ = s.pipe.Close()
			return
		}
		frames := gaipStreamFrames(s.fold.push(event))
		if s.fold.err != nil {
			s.failure = gaipFoldError(s.fold.err)
			_ = s.pipe.CloseWithError(s.failure)
			return
		}
		if len(frames) > 0 {
			if _, err := s.pipe.Write(frames); err != nil {
				return
			}
		}
	}
}

// errGaipStreamEnded marks a stream that stopped before interaction.completed.
var errGaipStreamEnded = fmt.Errorf("google-ai-plan: stream ended before the interaction completed")

// gaipHeadResult is one bounded read of the pipe.
type gaipHeadResult struct {
	n   int
	err error
}

// gaipReadBounded reads at most len(buf) bytes, giving up after deadline. The
// read runs in its own goroutine so a silent upstream cannot hold the
// response forever; the fold goroutine keeps draining the body either way.
func gaipReadBounded(r io.Reader, buf []byte, deadline time.Duration) (int, error) {
	ch := make(chan gaipHeadResult, 1)
	go func() {
		n, err := r.Read(buf)
		ch <- gaipHeadResult{n: n, err: err}
	}()
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.n, res.err
	case <-timer.C:
		return 0, errGaipHeadTimeout
	}
}

// errGaipHeadTimeout marks a first chunk that took longer than the head
// buffer allows. The stream is served anyway: a long first thought is normal.
var errGaipHeadTimeout = fmt.Errorf("google-ai-plan: no first chunk within the head buffer")

// gaipFoldError renders the fold's failure as an upstream error the fallback
// layer understands.
func gaipFoldError(err *gaipRPCError) error {
	status := gaipErrorStatus(err)
	return &proxy.UpstreamError{
		StatusCode: status,
		Body:       jsonErrorBody(err.Message, "upstream_error", status),
	}
}

// gaipClassifiedError is one classified upstream refusal.
type gaipClassifiedError struct {
	Status  int
	Message string
}

// gaipClassifyStatusError maps an upstream refusal onto what the client is
// told: the plan's own allowance, a missing plan, a region block or the raw
// message (upstream parseError).
func gaipClassifyStatusError(status int, body []byte, header http.Header) gaipClassifiedError {
	var parsed any
	_ = json.Unmarshal(body, &parsed)
	// 401s and gateway 403s arrive as a one-element array of google.rpc.Status.
	if list, ok := parsed.([]any); ok && len(list) > 0 {
		parsed = list[0]
	}
	envelope, _ := parsed.(map[string]any)
	var rpcErr *gaipRPCError
	if raw, err := json.Marshal(envelope["error"]); err == nil {
		_ = json.Unmarshal(raw, &rpcErr)
	}
	bodyText := string(body)
	message := bodyText
	if rpcErr != nil && rpcErr.Message != "" {
		message = rpcErr.Message
	} else if s, ok := envelope["error"].(string); ok && s != "" {
		message = s
	}
	if message == "" {
		message = fmt.Sprintf("HTTP %d", status)
	}

	switch {
	case status == http.StatusTooManyRequests:
		waitMs := gaipRetryDelayMs(rpcErr, header)
		switch gaipClassifyQuota(rpcErr, message, waitMs) {
		case "unavailable":
			return gaipClassifiedError{http.StatusBadRequest,
				"This model or feature isn't available on the " + googleAiPlanPlanName + ". Switch to another Gemini model."}
		case "allowance":
			out := gaipClassifiedError{Status: status,
				Message: "You've reached your monthly " + googleAiPlanPlanName + " allowance in third-party apps. Every plan model shares it."}
			if waitMs >= googleAiPlanResetCountdownMinMS {
				out.Message += " It resets in about " + (time.Duration(waitMs) * time.Millisecond).String() + "."
			}
			return out
		}
		return gaipClassifiedError{Status: status,
			Message: "Google is limiting requests right now: " + message}

	case status == http.StatusForbidden && googleAiPlanScopeInsufficient.MatchString(bodyText):
		return gaipClassifiedError{Status: status,
			Message: "The " + googleAiPlanPlanName + " access was not granted for this Google account. Reconnect and approve access."}
	case status == http.StatusForbidden && googleAiPlanPermissionPropagation.MatchString(message):
		// Still provisioning after the retries: transient, not an account problem.
		return gaipClassifiedError{Status: http.StatusServiceUnavailable,
			Message: "Google is still enabling the " + googleAiPlanPlanName + " for this account. Try again in a minute."}
	case status == http.StatusForbidden && !googleAiPlanConfigProblem.MatchString(bodyText):
		return gaipClassifiedError{Status: status,
			Message: "This Google account doesn't have an eligible " + googleAiPlanPlanName + " (https://ai.dev/ultra)."}
	case status == http.StatusBadRequest && googleAiPlanUnsupportedForPlan.MatchString(message):
		// Accepted as a 400, not a failure: the model is outside the plan.
		return gaipClassifiedError{Status: status,
			Message: "This model or feature isn't available on the " + googleAiPlanPlanName + ". Switch to another Gemini model."}
	case status == http.StatusBadRequest && googleAiPlanUnsupportedLocation.MatchString(message):
		return gaipClassifiedError{Status: status,
			Message: "Gemini API access isn't available in your region (" + message + ")"}
	}
	return gaipClassifiedError{Status: status, Message: message}
}

// gaipRetryDelayMs reads the Retry-After or google.rpc.RetryInfo delay from a
// refusal, in milliseconds.
func gaipRetryDelayMs(err *gaipRPCError, header http.Header) int {
	if err != nil {
		for _, detail := range err.Details {
			entry, ok := detail.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := entry["@type"].(string)
			if !strings.HasSuffix(typ, "google.rpc.RetryInfo") {
				continue
			}
			if delay, ok := entry["retryDelay"].(string); ok {
				if m := regexp.MustCompile(`^(\d+(?:\.\d+)?)s$`).FindStringSubmatch(delay); m != nil {
					if secs, convErr := strconv.ParseFloat(m[1], 64); convErr == nil {
						return int(secs * 1000)
					}
				}
			}
		}
	}
	if header == nil {
		return 0
	}
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil {
		return secs * 1000
	}
	if when, err := http.ParseTime(value); err == nil {
		if ms := int(time.Until(when).Milliseconds()); ms > 0 {
			return ms
		}
	}
	return 0
}

// gaipQuotaViolation reads the QuotaFailure detail a 429 carries.
func gaipQuotaViolation(err *gaipRPCError) (allowance bool, value int, present bool) {
	if err == nil {
		return false, 0, false
	}
	for _, detail := range err.Details {
		entry, ok := detail.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := entry["@type"].(string)
		if !strings.HasSuffix(typ, "google.rpc.QuotaFailure") {
			continue
		}
		violations, _ := entry["violations"].([]any)
		var chosen map[string]any
		for _, v := range violations {
			if vm, ok := v.(map[string]any); ok {
				quotaID, _ := vm["quotaId"].(string)
				if googleAiPlanAllowanceQuota.MatchString(quotaID) {
					chosen = vm
					break
				}
			}
		}
		if chosen == nil && len(violations) > 0 {
			chosen, _ = violations[0].(map[string]any)
		}
		if chosen == nil {
			continue
		}
		quotaID, _ := chosen["quotaId"].(string)
		if raw, ok := chosen["quotaValue"]; ok {
			if text := strings.TrimSpace(fmt.Sprintf("%v", raw)); text != "" {
				if n, convErr := strconv.Atoi(text); convErr == nil {
					value = n
				}
			}
			return googleAiPlanAllowanceQuota.MatchString(quotaID), value, true
		}
		return googleAiPlanAllowanceQuota.MatchString(quotaID), 0, true
	}
	return false, 0, false
}

// gaipClassifyQuota splits a 429 into "unavailable" (the plan lacks the
// model or feature), "allowance" (monthly, account-wide) and "burst"
// (per-minute).
func gaipClassifyQuota(err *gaipRPCError, message string, waitMs int) string {
	allowanceText := googleAiPlanAllowanceText.MatchString(message)
	limit := ""
	if m := googleAiPlanSanitizedQuota.FindStringSubmatch(message); m != nil {
		limit = m[1]
	}
	allowance, value, present := gaipQuotaViolation(err)
	upgradeOnly := googleAiPlanUpgradeTier.MatchString(message) &&
		!googleAiPlanRetryIn.MatchString(message) && waitMs == 0

	switch {
	case limit == "0", !allowanceText && ((present && value == 0) || upgradeOnly):
		return "unavailable"
	case allowanceText || limit != "" || allowance || waitMs >= googleAiPlanResetCountdownMinMS:
		return "allowance"
	}
	return "burst"
}

// gaipInteractionsURL is the per-user-quota endpoint. A var so a test can
// point the executor at a fake upstream.
var gaipInteractionsURL = "https://generativelanguage.googleapis.com/v1beta" + googleAiPlanInteractionsPath

// ForwardGoogleAiPlan serves the Google AI Ultra plan lane.
func ForwardGoogleAiPlan(w http.ResponseWriter, req *Request) error {
	model := req.ModelName
	if model == "" {
		var probe struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(req.Body, &probe); err == nil {
			model = probe.Model
		}
	}

	// The chat layer hands this lane an OpenAI-format body; the Gemini
	// translation is this lane's first step, exactly as the other
	// Gemini-native executors do.
	geminiBody, err := translator.TranslateOpenAIToGeminiWithSession(req.Body, req.SessionID, req.APIKeyID)
	if err != nil {
		return fmt.Errorf("ForwardGoogleAiPlan: translate to Gemini: %w", err)
	}
	interactions, err := gaipGeminiToInteractions(model, geminiBody)
	if err != nil {
		return fmt.Errorf("ForwardGoogleAiPlan: %w", err)
	}
	sendBody, err := json.Marshal(interactions)
	if err != nil {
		return fmt.Errorf("ForwardGoogleAiPlan: marshal interactions body: %w", err)
	}

	headers := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "text/event-stream",
		"User-Agent":   googleAiPlanUserAgent,
	}
	if req.APIKey != "" {
		// Plan bearer only — never an API key, never a DPoP proof.
		headers["Authorization"] = "Bearer " + req.APIKey
	}
	// Operator header overrides are applied last so they win, minus the
	// forbidden four: an x-goog-api-key here would bill a plan request to a
	// key the endpoint refuses anyway.
	for k, v := range providers.ApplyHeaderOverrides(nil, req.Config.HeaderOverrides) {
		if googleAiPlanForbiddenHeaders[strings.ToLower(k)] {
			continue
		}
		headers[k] = v
	}

	client := req.Client
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := gaipDoWithPermissionRetry(req.Ctx, client, headers, sendBody)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if req.IsStream {
		return gaipStreamGemini(w, resp.Body, req, strings.TrimPrefix(model, "models/"))
	}
	return gaipNonStreamGemini(req.Ctx, w, resp.Body, strings.TrimPrefix(model, "models/"))
}

// gaipDoWithPermissionRetry dials the Interactions endpoint. 502/503/504 are
// replayed by the shared transient policy inside proxy.DoRequest; the
// provisioning 403 is the one this lane retries itself, because it is the
// only failure an extra attempt actually fixes.
func gaipDoWithPermissionRetry(
	ctx context.Context, client *http.Client, headers map[string]string, body []byte,
) (*http.Response, error) {
	for attempt := 1; ; attempt++ {
		resp, err := proxy.DoRequest(ctx, client, http.MethodPost, gaipInteractionsURL, headers, body)
		var ue *proxy.UpstreamError
		if errors.As(err, &ue) && ue.StatusCode == http.StatusForbidden &&
			googleAiPlanPermissionPropagation.Match(ue.Body) &&
			attempt <= googleAiPlanPermissionAttempts {
			delay := googleAiPlanPermissionDelay
			if attempt <= len(googleAiPlanPermissionDelaysMS) {
				delay = time.Duration(googleAiPlanPermissionDelaysMS[attempt-1]) * time.Millisecond
			}
			log.Debug("google-ai-plan", "provisioning refusal, retrying",
				"attempt", attempt, "delay_ms", delay.Milliseconds())
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if err != nil {
			return nil, gaipClassifiedUpstreamError(err)
		}
		return resp, nil
	}
}

// gaipClassifiedUpstreamError rewrites a refusal into what the client is
// told: the plan's own allowance, a missing plan, a region block or the raw
// message.
func gaipClassifiedUpstreamError(err error) error {
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		return fmt.Errorf("ForwardGoogleAiPlan: %w", err)
	}
	classified := gaipClassifyStatusError(ue.StatusCode, ue.Body, ue.Header)
	body := jsonErrorBody(classified.Message, "upstream_error", classified.Status)
	return &proxy.UpstreamError{StatusCode: classified.Status, Body: body, Header: ue.Header}
}

// gaipStreamGemini folds the Interactions stream into Gemini chunks and
// streams them through the shared Gemini writer. The first frames are held
// until they arrive or the head buffer expires, so an upfront `error` event
// reaches the client as an HTTP error instead of a 200 stream carrying it.
func gaipStreamGemini(w http.ResponseWriter, body io.Reader, req *Request, model string) error {
	source := newGaipFoldSource(body, model)
	var head []byte
	buf := make([]byte, 32*1024)
	for len(head) == 0 {
		n, err := gaipReadBounded(source.reader, buf, googleAiPlanHeadBufferMaxMS*time.Millisecond)
		if n > 0 {
			head = append(head, buf[:n]...)
		}
		if err != nil {
			if errors.Is(err, errGaipHeadTimeout) {
				// Slow first output (long thinking): serve the stream anyway.
				break
			}
			if foldErr := gaipSourceError(source, err); foldErr != nil {
				return foldErr
			}
			break
		}
	}
	return geminiStream(w, io.MultiReader(bytes.NewReader(head), source.reader), req.Ctx, req)
}

// gaipSourceError maps a pipe error onto the upstream error the fallback
// layer understands, preferring the fold's own failure when it has one.
func gaipSourceError(source *gaipFoldSource, pipeErr error) error {
	if source.failure != nil {
		return source.failure
	}
	if errors.Is(pipeErr, io.EOF) || errors.Is(pipeErr, io.ErrClosedPipe) {
		return nil
	}
	return fmt.Errorf("ForwardGoogleAiPlan: %w", pipeErr)
}

// gaipNonStreamGemini folds the whole Interactions stream into one Gemini
// response for a non-stream client.
func gaipNonStreamGemini(ctx context.Context, w http.ResponseWriter, body io.Reader, model string) error {
	fold := newGaipFold(model)
	reader := newGaipSSEReader(io.LimitReader(body, constants.MaxUpstreamBodyBytes))
	for {
		event, ok := reader.next()
		if !ok {
			break
		}
		fold.push(event)
		if fold.err != nil {
			return gaipFoldError(fold.err)
		}
	}
	if !fold.completed {
		return proxy.UpstreamFailure(http.StatusBadGateway,
			"google-ai-plan: stream ended before the interaction completed")
	}
	raw, err := json.Marshal(fold.toJSON())
	if err != nil {
		return fmt.Errorf("google-ai-plan: marshal response: %w", err)
	}
	return geminiNonStream(ctx, w, bytes.NewReader(raw))
}
