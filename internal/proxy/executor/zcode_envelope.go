package executor

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// zcodeConcurrencyRetries bounds the in-place retries for the gateway's
// model-concurrency answer (3009). The standalone bridge treats that code as
// transient: another account cannot help, because the slot is per model, and
// switching connections only burns the fallback chain.
const zcodeConcurrencyRetries = 3

// zcodeIsConcurrencyEnvelope reports whether a 429 body carries the gateway's
// model-concurrency code (3009). 3008 (user concurrency) is account-wide: the
// desktop client holds the slot, so the same connection cannot answer and the
// caller has to rotate instead of waiting.
func zcodeIsConcurrencyEnvelope(body []byte) bool {
	var env struct {
		Code float64 `json:"code"`
	}
	if json.Unmarshal(body, &env) != nil {
		return false
	}
	return env.Code == 3009
}

// zcodeEnvelopeError inspects a 200 response for the gateway's business-error
// envelope ({code,msg,logid}) and maps it onto the HTTP status the rest of the
// pipeline classifies: a drained grant or a rejected identity is a credential
// fault (429/403 → rotate + cooldown), not a successful empty completion.
//
// Returns the buffered body (so a non-error response can be replayed), the
// status to report, and whether an error was found.
func zcodeEnvelopeError(resp *http.Response) ([]byte, int, bool) {
	if resp == nil {
		return nil, 0, false
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return body, resp.StatusCode, resp.StatusCode >= 400
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, false
	}
	var env struct {
		Code float64 `json:"code"`
		Msg  string  `json:"msg"`
	}
	if json.Unmarshal(body, &env) != nil {
		return body, resp.StatusCode, false
	}
	// The plan gateway answers a request it decided not to dispatch with a
	// bare ACK: {"code":0,"msg":"","logid":"..."}. There is no content block,
	// no message type and no usage — only the success-shaped envelope. Letting
	// that reach the Claude translator produces an empty chat.completion and a
	// misleading "first choice carries no content" 502. Report it as this
	// provider's own failure instead, so rotation sees the real reason.
	if env.Code == 0 && zcodeIsBareAck(body) {
		return body, http.StatusBadGateway, true
	}
	if env.Code == 0 {
		return body, resp.StatusCode, false
	}
	status := http.StatusForbidden
	switch env.Code {
	case 1005, 1113: // quota / grant spent
		status = http.StatusTooManyRequests
	case 3009: // model concurrency: another request holds the model slot
		status = http.StatusTooManyRequests
	case 3008: // account concurrency: the desktop client holds the slot
		status = http.StatusTooManyRequests
	case 3012:
		// Identity gate. Reported as 403 rather than the 405 the gateway
		// actually sends: 403 is already account-scoped in RetryableStatusCodes,
		// so the connection cools down and rotation moves on without teaching
		// every other provider that 405 can mean a credential fault.
		status = http.StatusForbidden
	}
	return body, status, true
}

// zcodeIsBareAck reports whether a 200 body is the plan gateway's no-op ACK:
// a success-shaped envelope with a log id but no completion payload. A real
// Claude Messages reply always has a "type":"message" and a content array; an
// error envelope carries a non-zero code. Only the narrow ACK shape qualifies.
func zcodeIsBareAck(body []byte) bool {
	var ack struct {
		Code    json.RawMessage `json:"code"`
		Msg     string          `json:"msg"`
		LogID   string          `json:"logid"`
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(body, &ack) != nil {
		return false
	}
	// A zero code is the ACK's success-shaped marker; accept both 0 and "0".
	code := strings.TrimSpace(string(ack.Code))
	if code != "0" && code != `"0"` {
		return false
	}
	return ack.LogID != "" && strings.TrimSpace(ack.Msg) == "" &&
		ack.Type == "" && len(ack.Content) == 0
}

// zcodeAckErrorBody renders a client-facing error for the plan gateway's bare
// ACK. The original envelope is kept alongside the message so the log id can
// be quoted to Z.ai support; json.Marshal keeps it safe to embed.
func zcodeAckErrorBody(envelope []byte) []byte {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": "ZCode start-plan gateway acknowledged the request without returning a completion",
			"type":    "upstream_error",
			"code":    http.StatusBadGateway,
		},
		"upstream_body": json.RawMessage(envelope),
	})
	if err != nil {
		return envelope
	}
	return body
}
