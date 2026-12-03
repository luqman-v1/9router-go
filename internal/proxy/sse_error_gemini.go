package proxy

import (
	json "encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
)

// The native /v1beta lane is consumed by google.golang.org/genai, whose
// iterateResponseStream decodes any frame that is not an SSE `data:` event as a
// Google RPC APIError. An OpenAI-shaped `event: error` frame therefore arrives
// as "invalid stream chunk" instead of a typed failure (CLIProxyAPI 249ea68d
// prior art — not decolua parity). These helpers build that one envelope.
type geminiRPCError struct {
	Error geminiRPCErrorDetail `json:"error"`
}

type geminiRPCErrorDetail struct {
	Code    int              `json:"code"`
	Message string           `json:"message"`
	Status  string           `json:"status"`
	Details []map[string]any `json:"details,omitempty"`
}

// BuildGeminiStreamErrorBytes renders the terminal frame for the Gemini lane:
// a single-line Google RPC error object, with no `event:`/`data:` wrapping and
// no trailing [DONE] — Gemini ends by closing the stream.
//
// An upstream Google RPC envelope is preserved as-is once its status and
// message are filled in; anything else (plain text, an OpenAI error object, a
// one-element array) is normalized into the same shape.
func BuildGeminiStreamErrorBytes(code int, message string) []byte {
	if code <= 0 {
		code = http.StatusInternalServerError
	}
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		trimmed = http.StatusText(code)
	}
	if detail, ok := parseGeminiRPCError(trimmed); ok {
		return marshalGeminiRPCError(detail)
	}
	rpcStatus := geminiRPCStatus(code)
	if msg, ok := geminiErrorMessage(trimmed); ok {
		trimmed = msg
	}
	return marshalGeminiRPCError(geminiRPCErrorDetail{
		Code:    code,
		Message: trimmed,
		Status:  rpcStatus,
	})
}

// parseGeminiRPCError reads an upstream Google RPC envelope, or the first
// element of a one-element array of them, and fills in the two fields the SDK
// switches on when the provider left them out.
func parseGeminiRPCError(raw string) (geminiRPCErrorDetail, bool) {
	if strings.HasPrefix(raw, "[") {
		var list []geminiRPCError
		if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list) == 0 {
			return geminiRPCErrorDetail{}, false
		}
		raw = string(mustMarshal(list[0]))
	}
	var envelope geminiRPCError
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return geminiRPCErrorDetail{}, false
	}
	detail := envelope.Error
	if detail.Code <= 0 {
		return geminiRPCErrorDetail{}, false
	}
	if strings.TrimSpace(detail.Status) == "" {
		detail.Status = geminiRPCStatus(detail.Code)
	}
	if strings.TrimSpace(detail.Message) == "" {
		detail.Message = http.StatusText(detail.Code)
	}
	return detail, true
}

// geminiErrorMessage pulls the provider's own message out of a non-Gemini JSON
// body. Text that is not JSON is already the message.
func geminiErrorMessage(raw string) (string, bool) {
	var nested struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(raw), &nested); err != nil {
		return "", false
	}
	if msg := strings.TrimSpace(nested.Error.Message); msg != "" {
		return msg, true
	}
	if msg := strings.TrimSpace(nested.Message); msg != "" {
		return msg, true
	}
	return "", false
}

func marshalGeminiRPCError(detail geminiRPCErrorDetail) []byte {
	encoded, err := json.Marshal(geminiRPCError{Error: detail})
	if err != nil {
		// Deterministic fallback for a message the encoder refuses (invalid
		// UTF-8 in a provider string): still one parseable envelope.
		return []byte(`{"error":{"code":` + strconv.Itoa(detail.Code) +
			`,"message":"upstream stream failed","status":` + strconv.Quote(detail.Status) + `}}`)
	}
	return encoded
}

// geminiRPCStatus maps an HTTP status onto the vocabulary the SDK switches on
// (google.rpc.Code). 499 is the gateway's own client-abort status.
func geminiRPCStatus(code int) string {
	switch code {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	case http.StatusConflict:
		return "ABORTED"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case 499:
		return "CANCELLED"
	case http.StatusNotImplemented:
		return "UNIMPLEMENTED"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	default:
		if code >= 500 {
			return "INTERNAL"
		}
		if code >= 400 {
			return "INVALID_ARGUMENT"
		}
		return "UNKNOWN"
	}
}

// mustMarshal re-encodes a value that came out of a successful Unmarshal, so
// the error is unreachable; a nil result keeps the caller's "not an envelope"
// verdict.
func mustMarshal(v geminiRPCError) []byte {
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return encoded
}
