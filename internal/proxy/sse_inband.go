package proxy

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"9router/proxy/internal/handlerutil"
)

// defaultInbandErrorStatus is reported when a provider-injected error event
// carries no usable status of its own. It matches the rest of the relay,
// where an unusable upstream body is a 502 the fallback layer retries on.
const defaultInbandErrorStatus = http.StatusBadGateway

// InbandStreamErrorMessage is the gateway wording for a turn killed by a
// provider-injected error event. The provider's own message is appended after
// the colon, so the failure stays diagnosable without parroting provider
// phrasing ("JSON error injected into SSE stream") as the whole reason.
const InbandStreamErrorMessage = "upstream event stream carried an error"

// DetectInbandSSEError inspects one raw SSE line for a provider-injected
// error event: a `data:` payload (or a bare JSON line) whose top-level
// `error` field is present and non-null, or that spells the failure as an
// event with `type: "error"` and no error object (decolua/9router 84fac8ce).
// OpenRouter relays a dead downstream
// this way (`choices: []` plus `error: {code, message}` on HTTP 200), and
// Claude-style `event: error` frames carry the same shape in their data line.
//
// It is provider-agnostic on purpose: any `error` object fails the turn, no
// provider id or model substring is ever consulted. A nil error, `[DONE]`,
// comments, heartbeats and plain content lines all report not-found.
func DetectInbandSSEError(line []byte) (code int, message string, found bool) {
	payload := inbandPayload(line)
	if payload == nil {
		return 0, "", false
	}
	return parseInbandError(payload)
}

// InbandErrorFailure converts a provider-injected error payload — a `data:`
// line, a bare JSON document such as a 200 error envelope, or the data line
// of an `event: error` frame — into the upstream failure the fallback layer
// acts on. It returns nil when the payload carries no error, so a call site
// can guard a conversion that would otherwise destroy the provider's reason.
//
// The status follows errorEnvelopeStatus, not inbandStatusCode: the payload
// is a 200 body's error envelope, where a numeric `code` is an application
// code (`"code":404` for a model_not_found refusal), not an HTTP status —
// reading it as one would strip the failure of its fallback eligibility,
// which EmptyUpstreamError deliberately preserves.
func InbandErrorFailure(line []byte) error {
	payload := inbandPayload(line)
	if payload == nil {
		return nil
	}
	_, msg, ok := parseInbandError(payload)
	if !ok {
		return nil
	}
	var env inbandEnvelope
	if err := json.Unmarshal(payload, &env, handlerutil.UpstreamBody); err != nil {
		return nil
	}
	return UpstreamFailure(errorEnvelopeStatus(bytes.TrimSpace(env.Error)), msg)
}

// preOutputQuotaCodes are the structured billing codes that make a 200
// stream's first frame credential-scoped: the account's budget is spent,
// which is no verdict on the model or the request, so the combo can
// rotate to the next account (issue #1774). "insufficient_points" is
// AutoClaw's spelling of the same verdict (its points buckets).
var preOutputQuotaCodes = []string{"insufficient_quota", "credit_balance_exhausted", "insufficient_points"}

// ErrStreamingPreOutputQuota reports a 200 stream whose first frame was a
// structured billing-quota error before any output was committed. The frame
// is swallowed rather than relayed: a spent budget is credential-scoped and
// the stream was never committed, so the failure is reversible and the
// caller rotates to the next combo account.
var ErrStreamingPreOutputQuota = errors.New("streaming upstream carried a pre-output billing-quota error")

// PreOutputQuotaError wraps ErrStreamingPreOutputQuota while keeping the
// upstream's structured code and message. errors.Is against
// ErrStreamingPreOutputQuota reports true.
type PreOutputQuotaError struct {
	Code string
	Msg  string
}

func (e *PreOutputQuotaError) Error() string {
	if e.Msg != "" {
		return ErrStreamingPreOutputQuota.Error() + ": " + e.Msg
	}
	return ErrStreamingPreOutputQuota.Error()
}

func (e *PreOutputQuotaError) Unwrap() error { return ErrStreamingPreOutputQuota }

// InbandBillingQuotaCode reports the structured billing-quota code carried
// by a provider-injected error frame — read from `error.code` then
// `error.type` — or "" when the frame carries none. A numeric code is an
// application status, not a budget verdict, so it never matches.
func InbandBillingQuotaCode(line []byte) string {
	payload := inbandPayload(line)
	if payload == nil {
		return ""
	}
	var env inbandEnvelope
	if err := json.Unmarshal(payload, &env, handlerutil.UpstreamBody); err != nil {
		return ""
	}
	raw := bytes.TrimSpace(env.Error)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		raw = responsesNestedError(env.Response)
	}
	if len(raw) == 0 || raw[0] != '{' {
		return ""
	}
	var obj inbandErrorObject
	if err := json.Unmarshal(raw, &obj, handlerutil.UpstreamBody); err != nil {
		return ""
	}
	for _, candidate := range []string{jsonStringValue(obj.Code), obj.Type} {
		for _, code := range preOutputQuotaCodes {
			if strings.EqualFold(candidate, code) {
				return code
			}
		}
	}
	return ""
}

// jsonStringValue reads a JSON string member; any other shape (a number,
// an object) reads as "".
func jsonStringValue(raw jsontext.Value) string {
	var s string
	if err := json.Unmarshal(raw, &s, handlerutil.UpstreamBody); err != nil {
		return ""
	}
	return s
}

// isEventErrorLine reports a standalone `event: error` label line. The label
// carries no payload itself; the following data line holds the error object
// DetectInbandSSEError reads. Swallowing the label alongside its data line
// keeps the client from seeing a dangling event with no data.
func isEventErrorLine(line []byte) bool {
	rest, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("event:"))
	if !ok {
		return false
	}
	return string(bytes.TrimSpace(rest)) == "error"
}

// inbandPayload extracts the JSON document from one SSE line, or nil when
// the line cannot carry an error event. The `"error"` substring check is a
// cheap prefilter only; the JSON parse in parseInbandError is authoritative,
// so content that merely mentions the word error never matches.
func inbandPayload(line []byte) []byte {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] == ':' {
		return nil
	}
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		return nil
	}
	payload := trimmed
	if rest, ok := bytes.CutPrefix(trimmed, []byte("data:")); ok {
		payload = bytes.TrimSpace(rest)
	}
	if bytes.Equal(payload, []byte("[DONE]")) {
		return nil
	}
	if len(payload) == 0 || payload[0] != '{' {
		return nil
	}
	if !bytes.Contains(payload, []byte(`"error"`)) {
		return nil
	}
	return payload
}

// inbandEnvelope reads only the fields that decide failure.
type inbandEnvelope struct {
	Error jsontext.Value `json:"error"`
	// Responses-API lanes (Codex) report a failed turn as `response.failed`
	// with the reason nested under `response.error`, not at the top level.
	// Without this the peek reads a failure envelope as "an answer" and
	// commits the 200, so the combo can no longer rotate.
	Response jsontext.Value `json:"response"`
	// Type carries the event name when a frame spells the failure as an
	// event (`{"type":"error",...}`) instead of an error object. Raw value:
	// a non-string `type` must not fail the whole envelope parse.
	Type jsontext.Value `json:"type"`
}

// inbandErrorObject reads the failure detail out of an error object. Code
// and Status stay raw: providers disagree on the key and on number-vs-string,
// and httpStatusFromJSON normalizes both.
type inbandErrorObject struct {
	Message string         `json:"message"`
	Type    string         `json:"type"`
	Code    jsontext.Value `json:"code"`
	Status  jsontext.Value `json:"status"`
}

// parseInbandError classifies the payload inbandPayload extracted. Any
// present non-null `error` value fails the turn, even one whose shape is
// unknown — no successful stream ever carries an `error` key.
func parseInbandError(payload []byte) (int, string, bool) {
	var env inbandEnvelope
	if err := json.Unmarshal(payload, &env, handlerutil.UpstreamBody); err != nil {
		return 0, "", false
	}
	raw := bytes.TrimSpace(env.Error)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		// Codex/Responses shape: {"type":"response.failed","response":{"error":{...}}}
		raw = responsesNestedError(env.Response)
	}
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		// Event spelling with no error object (decolua/9router 84fac8ce,
		// codebuddyStream.js `chunk?.type === "error"`): the OpenAI error
		// event shape {"type":"error","code":...,"message":...}. No
		// successful stream carries one.
		if !bytes.Equal(bytes.TrimSpace(env.Type), []byte(`"error"`)) {
			return 0, "", false
		}
		var obj inbandErrorObject
		if err := json.Unmarshal(payload, &obj, handlerutil.UpstreamBody); err != nil {
			return defaultInbandErrorStatus, inbandMessage(""), true
		}
		// obj.Type is the literal "error" here, not a reason; only
		// obj.Message names the failure.
		return inbandStatusCode(obj.Code, obj.Status), inbandMessage(obj.Message), true
	}
	if raw[0] == '"' {
		var msg string
		if err := json.Unmarshal(raw, &msg, handlerutil.UpstreamBody); err != nil || strings.TrimSpace(msg) == "" {
			return 0, "", false
		}
		return defaultInbandErrorStatus, inbandMessage(msg), true
	}
	if raw[0] != '{' {
		return defaultInbandErrorStatus, inbandMessage(""), true
	}
	var obj inbandErrorObject
	if err := json.Unmarshal(raw, &obj, handlerutil.UpstreamBody); err != nil {
		return defaultInbandErrorStatus, inbandMessage(""), true
	}
	msg := obj.Message
	if msg == "" {
		msg = obj.Type
	}
	return inbandStatusCode(obj.Code, obj.Status), inbandMessage(msg), true
}

// responsesNestedError returns the raw `error` member of a Responses-API
// envelope's `response` object, or nil. `{"response":null}` and a response
// without an error both read as "no failure".
func responsesNestedError(raw jsontext.Value) jsontext.Value {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var resp struct {
		Error jsontext.Value `json:"error"`
	}
	if err := json.Unmarshal(raw, &resp, handlerutil.UpstreamBody); err != nil {
		return nil
	}
	return bytes.TrimSpace(resp.Error)
}

// inbandMessage words the gateway error, keeping the provider text for
// diagnosis and classification.
func inbandMessage(providerMsg string) string {
	if strings.TrimSpace(providerMsg) == "" {
		return InbandStreamErrorMessage
	}
	return InbandStreamErrorMessage + ": " + strings.TrimSpace(providerMsg)
}

// inbandStatusCode returns the first usable HTTP status from the candidates,
// defaulting to 502. Non-numeric codes (gateway-style `"upstream_error"`,
// `"overloaded_error"`) and out-of-range numbers never pass through.
func inbandStatusCode(candidates ...jsontext.Value) int {
	for _, raw := range candidates {
		if code := httpStatusFromJSON(bytes.TrimSpace(raw)); code != 0 {
			return code
		}
	}
	return defaultInbandErrorStatus
}

// httpStatusFromJSON reads an HTTP status from a JSON number or numeric
// string. Anything outside 400-599 is not a usable error status here.
func httpStatusFromJSON(raw []byte) int {
	if len(raw) == 0 {
		return 0
	}
	var num float64
	if err := json.Unmarshal(raw, &num, handlerutil.UpstreamBody); err == nil {
		if num >= 400 && num < 600 {
			return int(num)
		}
		return 0
	}
	var str string
	if err := json.Unmarshal(raw, &str, handlerutil.UpstreamBody); err != nil {
		return 0
	}
	if n, err := strconv.Atoi(strings.TrimSpace(str)); err == nil && n >= 400 && n < 600 {
		return n
	}
	return 0
}
