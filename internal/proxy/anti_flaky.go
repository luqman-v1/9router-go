package proxy

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"

	"9router/proxy/internal/handlerutil"
)

// Anti-flaky guard (9router-pro v0.5.104-pro.4): some upstreams answer HTTP
// 200 with an empty body or with a degenerate repetition loop ("OK.OK.OK...").
// The guard inspects every finished non-streaming response while the
// zero-content probe is armed: a flaky verdict fails over to the next
// account of the same model, and the last account's flaky response is
// served rather than turned into an error.
//
// The empty half of the verdict already existed as IsZeroContentResponse;
// this file adds the degenerate-content verifier and composes both into the
// single verdict the response gates consult.

// The two reasons a finished 200 body reads as flaky, carried on
// ZeroContentError.Reason so the combo loops log which half fired.
const (
	flakyReasonZeroContent = "zero-content"
	flakyReasonDegenerate  = "degenerate-content"
)

// IsFlakyResponse reports whether a finished 200 body is empty (no usable
// content) or degenerate (a repetition loop) — the two shapes the
// anti-flaky guard retries on another account.
func IsFlakyResponse(body []byte) bool {
	return IsZeroContentResponse(body) || IsDegenerateResponse(body)
}

// FlakyResponseError builds the typed error the chat path fails over on.
// The Reason names which half of the verdict fired.
func FlakyResponseError(body []byte) *ZeroContentError {
	reason := flakyReasonZeroContent
	if IsDegenerateResponse(body) {
		reason = flakyReasonDegenerate
	}
	return &ZeroContentError{Body: body, Reason: reason}
}

// IsDegenerateResponse reports whether a finished 200 body carries a
// repetition loop instead of an answer: the same unit repeated again and
// again ("OK.OK.OK...", a single-character run, identical chunks).
//
// A tool-call turn is never degenerate: its content is deliberately empty
// and the call itself is the answer. A reasoning-only answer is never
// degenerate either: the visible content is empty by design, and the
// reasoning field is where the turn lives.
//
// The whole-string period is the detector, deliberately strict: a body is
// flagged only when its text is one unit of at most 64 runes repeated to
// cover the whole answer (at least three times, 9 runes minimum). A longer
// unit or a partial repeat is a legitimate answer this verifier does not
// second-guess.
func IsDegenerateResponse(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || LooksLikeSSE(trimmed) {
		return false
	}

	var probe struct {
		Choices jsontext.Value `json:"choices"`
		Content jsontext.Value `json:"content"`
	}
	if err := json.Unmarshal(trimmed, &probe, handlerutil.UpstreamBody); err != nil {
		return false
	}

	// OpenAI chat shape: choices[0].message (falling back to delta the way
	// upstream's `choice.message || choice.delta` reads).
	if text, ok := openAITextForDegeneracy(probe.Choices); ok {
		return isDegenerateText(text)
	}

	// Anthropic messages shape: top-level content blocks.
	if text, ok := claudeTextForDegeneracy(probe.Content); ok {
		return isDegenerateText(text)
	}
	return false
}

// openAITextForDegeneracy returns the answer text of an OpenAI-shaped
// choices array, and whether the turn is eligible for the degeneracy check
// at all. A tool-call turn is ineligible: its content is empty by design.
func openAITextForDegeneracy(choices jsontext.Value) (string, bool) {
	t := bytes.TrimSpace(choices)
	if len(t) == 0 || t[0] != '[' {
		return "", false
	}
	var items []struct {
		Message jsontext.Value `json:"message"`
		Delta   jsontext.Value `json:"delta"`
	}
	if err := json.Unmarshal(t, &items, handlerutil.UpstreamBody); err != nil || len(items) == 0 {
		return "", false
	}
	msgRaw := items[0].Message
	if probeMessageFallsThroughToDelta(msgRaw) {
		msgRaw = items[0].Delta
	}
	if len(bytes.TrimSpace(msgRaw)) == 0 {
		return "", false
	}
	var msg struct {
		Content      jsontext.Value `json:"content"`
		ToolCalls    jsontext.Value `json:"tool_calls"`
		FunctionCall jsontext.Value `json:"function_call"`
	}
	if err := json.Unmarshal(msgRaw, &msg, handlerutil.UpstreamBody); err != nil {
		return "", false
	}
	if probeHasToolCalls(msg.ToolCalls, msg.FunctionCall) {
		// A tool call is the answer, whatever the content field holds.
		return "", false
	}
	text, ok := jsonStringText(msg.Content)
	if !ok || text == "" {
		// No visible text: nothing can be a repetition loop, and an
		// empty answer belongs to the zero-content verdict, not here.
		return "", false
	}
	return text, true
}

// claudeTextForDegeneracy returns the joined text blocks of an
// Anthropic-shaped content array, and whether the turn is eligible. A
// tool_use block makes it ineligible, same rule as the OpenAI shape.
func claudeTextForDegeneracy(content jsontext.Value) (string, bool) {
	t := bytes.TrimSpace(content)
	if len(t) == 0 || t[0] != '[' {
		return "", false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(t, &blocks, handlerutil.UpstreamBody); err != nil {
		return "", false
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			return "", false
		case "text":
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, ""), true
}

// jsonStringText reads a JSON string value, tolerating the array-of-parts
// shape some gateways use for multimodal content (the text parts joined).
func jsonStringText(raw jsontext.Value) (string, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return "", false
	}
	switch t[0] {
	case '"':
		var s string
		if err := json.Unmarshal(t, &s, handlerutil.UpstreamBody); err != nil {
			return "", false
		}
		return s, true
	case '[':
		var items []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(t, &items, handlerutil.UpstreamBody); err != nil {
			return "", false
		}
		var parts []string
		for _, it := range items {
			if it.Text != "" {
				parts = append(parts, it.Text)
			}
		}
		if len(parts) == 0 {
			return "", false
		}
		return strings.Join(parts, ""), true
	}
	return "", false
}

// isDegenerateText reports whether text is a repetition loop: a single
// rune repeated, or one unit of at most 64 runes repeated at least three
// times to cover the whole (trimmed) text.
func isDegenerateText(text string) bool {
	s := strings.TrimSpace(text)
	runes := []rune(s)
	n := len(runes)
	if n < minDegenerateRunes {
		return false
	}
	// Single-character run ("aaaaaaa...").
	uniform := true
	for i := 1; i < n; i++ {
		if runes[i] != runes[0] {
			uniform = false
			break
		}
	}
	if uniform {
		return true
	}
	// Whole-string period: the smallest unit that rebuilds the text. A
	// partial tail is still a loop ("OK.OK.OK" without the final dot).
	for p := 1; p <= maxDegenerateUnitRunes && p*minDegenerateRepeats <= n; p++ {
		periodic := true
		for i := p; i < n; i++ {
			if runes[i] != runes[i%p] {
				periodic = false
				break
			}
		}
		if periodic {
			return true
		}
	}
	return false
}

const (
	// minDegenerateRunes is the shortest answer the degeneracy check will
	// flag: below it a repetition is too short to read as a loop.
	minDegenerateRunes = 9
	// maxDegenerateUnitRunes caps the repeating unit. A longer unit
	// repeated is indistinguishable from a legitimate answer, so the
	// verifier does not flag one.
	maxDegenerateUnitRunes = 64
	// minDegenerateRepeats is how many times the unit must appear before
	// the loop reads as a failure rather than a coincidence.
	minDegenerateRepeats = 3
)
