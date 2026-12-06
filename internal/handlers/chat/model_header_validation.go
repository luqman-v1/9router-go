package chat

import (
	"net/http"

	"9router/proxy/internal/handlerutil"

	"golang.org/x/net/http/httpguts"
)

// invalidModelHeaderValue reports whether a requested model name cannot be
// copied into an outbound HTTP header value. The client's model travels into
// header values on several lanes (the gemini-cli User-Agent, freebuff's
// x-freebuff-model, autoclaw's X-Request-Model), and a control character
// there makes the request fail at the transport instead of at validation.
// httpguts applies the same rule as the upstream codec, so SP and HTAB stay
// valid and only controls and DEL are refused. Prior art: agent-router
// 102b6e11c2.
func invalidModelHeaderValue(model string) bool {
	return !httpguts.ValidHeaderFieldValue(model)
}

// writeInvalidModelError answers a request whose model name cannot be used
// as a header value, with the same 400 shape the other malformed-body
// rejections use.
func writeInvalidModelError(w http.ResponseWriter) {
	handlerutil.WriteJSONError(w, http.StatusBadRequest, "malformed request: model name contains invalid characters")
}
