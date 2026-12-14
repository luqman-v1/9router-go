package proxy

import (
	"9router/proxy/internal/handlerutil"
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"strconv"
	"strings"
)

// ZeroContentError is returned by the response path when a 2xx JSON body
// carries zero usable content or a degenerate repetition loop while the
// anti-flaky probe is armed. The chat path fails over to the next account
// on it; the last account's flaky response is served instead.
type ZeroContentError struct {
	Body []byte
	// Reason names which half of the anti-flaky verdict fired:
	// "zero-content" for a body with no usable content,
	// "degenerate-content" for a repetition loop.
	Reason string
}

func (e *ZeroContentError) Error() string {
	if e.Reason == flakyReasonDegenerate {
		return "upstream returned HTTP 200 with degenerate repeated content"
	}
	return "upstream returned HTTP 200 with zero usable content"
}

type emptyCompletionAllowedKey struct{}

// WithEmptyCompletionAllowed marks a reply the router built itself from an
// upstream answer that is final as given, such as a custom JSON business
// endpoint whose reply field was an empty string. Its emptiness is the answer,
// not a broken upstream, so it is served rather than turned into a 502.
func WithEmptyCompletionAllowed(ctx context.Context) context.Context {
	return context.WithValue(ctx, emptyCompletionAllowedKey{}, true)
}

// EmptyCompletionAllowed reports whether WithEmptyCompletionAllowed marked ctx.
func EmptyCompletionAllowed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	allowed, _ := ctx.Value(emptyCompletionAllowedKey{}).(bool)
	return allowed
}

type zeroContentProbeKey struct{}

// WithZeroContentProbe marks ctx with whether the zero-content detector should
// fall back to the next combo member. When canFallback is false (e.g. the last
// member of a combo), a zero-content response is served normally rather than
// intercepted as an error.
func WithZeroContentProbe(ctx context.Context, canFallback bool) context.Context {
	return context.WithValue(ctx, zeroContentProbeKey{}, canFallback)
}

// ZeroContentProbe reports whether the probe is armed, and whether fallback is
// requested.
func ZeroContentProbe(ctx context.Context) (armed bool, canFallback bool) {
	if ctx == nil {
		return false, false
	}
	v, ok := ctx.Value(zeroContentProbeKey{}).(bool)
	if !ok {
		return false, false
	}
	return true, v
}

// HasZeroContentProbe reports whether ctx has the zero-content probe armed and
// can fall back.
func HasZeroContentProbe(ctx context.Context) bool {
	armed, canFallback := ZeroContentProbe(ctx)
	return armed && canFallback
}

// IsZeroContentResponse reports whether a 2xx JSON body carries no usable
// content: no text, no tool call, no reasoning, and a finish that is not a
// normal completion.
func IsZeroContentResponse(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || LooksLikeSSE(trimmed) {
		return false
	}

	var probe struct {
		Choices    jsontext.Value `json:"choices"`
		Content    jsontext.Value `json:"content"`
		StopReason string         `json:"stop_reason"`
	}
	if err := json.Unmarshal(trimmed, &probe, handlerutil.UpstreamBody); err != nil {
		return false
	}

	// OpenAI chat format
	if probe.Choices != nil {
		t := bytes.TrimSpace(probe.Choices)
		if len(t) > 0 && t[0] == '[' {
			var choices []struct {
				Message      jsontext.Value `json:"message"`
				Delta        jsontext.Value `json:"delta"`
				FinishReason jsontext.Value `json:"finish_reason"`
			}
			if err := json.Unmarshal(t, &choices, handlerutil.UpstreamBody); err == nil {
				if len(choices) == 0 {
					return true
				}
				c := choices[0]
				// upstream: const msg = choice.message || choice.delta;
				// `||` tests truthiness, not presence, so a present-but-falsy
				// message ("", false, 0) reads delta too.
				msgRaw := c.Message
				if probeMessageFallsThroughToDelta(msgRaw) {
					msgRaw = c.Delta
				}

				var msg struct {
					Content          jsontext.Value `json:"content"`
					ToolCalls        jsontext.Value `json:"tool_calls"`
					FunctionCall     jsontext.Value `json:"function_call"`
					ReasoningContent jsontext.Value `json:"reasoning_content"`
					ReasoningDetails jsontext.Value `json:"reasoning_details"`
				}
				if len(bytes.TrimSpace(msgRaw)) > 0 {
					_ = json.Unmarshal(msgRaw, &msg, handlerutil.UpstreamBody)
				}

				hasContent := probeHasContent(msg.Content)
				hasToolCalls := probeHasToolCalls(msg.ToolCalls, msg.FunctionCall)
				hasReasoning := probeHasReasoning(msg.ReasoningContent) || probeHasReasoningDetails(msg.ReasoningDetails)

				var finish string
				trimmedFR := bytes.TrimSpace(c.FinishReason)
				if len(trimmedFR) > 0 && trimmedFR[0] == '"' {
					_ = json.Unmarshal(trimmedFR, &finish, handlerutil.UpstreamBody)
				}
				isNormalFinish := finish == "stop" || finish == "length" || finish == "tool_calls" || finish == "function_call"

				if !hasContent && !hasToolCalls && !hasReasoning && (!isNormalFinish || finish == "in_progress" || finish == "incomplete") {
					return true
				}
			}
		}
	}

	// Anthropic messages format
	if probe.Content != nil {
		t := bytes.TrimSpace(probe.Content)
		if len(t) > 0 && t[0] == '[' {
			var blocks []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			}
			if err := json.Unmarshal(t, &blocks, handlerutil.UpstreamBody); err == nil {
				hasContent := false
				for _, b := range blocks {
					if (b.Type == "text" && strings.TrimSpace(b.Text) != "") ||
						b.Type == "tool_use" ||
						(b.Type == "thinking" && strings.TrimSpace(b.Thinking) != "") {
						hasContent = true
						break
					}
				}
				stopReason := probe.StopReason
				if !hasContent && (stopReason == "" || stopReason == "in_progress" || stopReason == "incomplete") {
					return true
				}
			}
		}
	}

	return false
}

// probeMessageFallsThroughToDelta reports whether upstream's
// `choice.message || choice.delta` reads delta for this message value.
// JavaScript's `||` tests truthiness rather than presence: absent, null,
// false, 0 and "" are falsy and let delta through. An object (including
// `{}`), an array (including `[]`), a non-empty string and a non-zero
// number are truthy, so upstream reads them as the message and never the
// delta — that is why `[]` is not treated as absent here: in JS every
// object and every array is truthy, even an empty one.
//
// The classification is done on the raw text, not on a decoded value.
// Decoding the whole message into `any` costs an allocation of the entire
// value on every probe, for a question its first byte already answers.
// It is also wrong: a number outside float64 range (`1e400`) is a value Go
// refuses to decode, and treating the failed decode as "absent" would drop
// to delta where upstream reads `Infinity` — a truthy value — as the
// message. Reading the text keeps both halves of upstream's behaviour.
func probeMessageFallsThroughToDelta(raw jsontext.Value) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	switch trimmed[0] {
	case 'n': // null
		return true
	case 'f': // false
		return true
	case 't': // true
		return false
	case '"':
		// Only the empty string literal is falsy; "0" and "false" are
		// truthy strings upstream.
		return bytes.Equal(trimmed, []byte(`""`))
	case '{', '[':
		// Objects and arrays are truthy in JS, empty ones included.
		return false
	default:
		// A number. Zero is falsy, -0 and 0.0 included, and so is a value
		// that underflows to zero (upstream's JSON.parse("1e-400") is 0).
		// A value that overflows to Infinity stays truthy, which is why an
		// out-of-range parse must not be read as an absent value.
		num, err := strconv.ParseFloat(string(trimmed), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			// Not a number JSON allows; upstream's JSON.parse would have
			// rejected the body as well, so keep the value rather than
			// dropping to delta.
			return false
		}
		return num == 0
	}
}

func probeHasReasoning(raw jsontext.Value) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s, handlerutil.UpstreamBody); err == nil {
		return strings.TrimSpace(s) != ""
	}
	return false
}

// probeHasReasoningDetails accepts the array form gateways modelled on
// OpenRouter stream a model's thinking under (`reasoning_details: [{type,
// text}]`), plus the bare string form. The singular `reasoning_content` probe
// deliberately rejects arrays because that field is specified as a string;
// `reasoning_details` is the array field, so without this a reasoning-only
// reply reads as silence and the peek refuses a healthy turn with
// NoCompletionInStream.
func probeHasReasoningDetails(raw jsontext.Value) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	switch trimmed[0] {
	case '"':
		return probeHasReasoning(trimmed)
	case '[':
		var items []jsontext.Value
		if err := json.Unmarshal(trimmed, &items, handlerutil.UpstreamBody); err == nil {
			return len(items) > 0
		}
	}
	return false
}

func probeHasContent(raw jsontext.Value) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s, handlerutil.UpstreamBody); err == nil {
			return strings.TrimSpace(s) != ""
		}
	case '[':
		var items []jsontext.Value
		if err := json.Unmarshal(trimmed, &items, handlerutil.UpstreamBody); err == nil {
			return len(items) > 0
		}
	}
	return false
}

func probeHasToolCalls(toolCalls, functionCall jsontext.Value) bool {
	trimmedTC := bytes.TrimSpace(toolCalls)
	if len(trimmedTC) > 0 && trimmedTC[0] == '[' {
		var items []jsontext.Value
		if err := json.Unmarshal(trimmedTC, &items, handlerutil.UpstreamBody); err == nil && len(items) > 0 {
			return true
		}
	}
	trimmedFC := bytes.TrimSpace(functionCall)
	if len(trimmedFC) > 0 && !bytes.Equal(trimmedFC, []byte("null")) {
		return true
	}
	return false
}
