package chat

import (
	"net/http"

	"golang.org/x/net/http/httpguts"

	"9router/proxy/internal/handlerutil"
)

// validateModelHeaderValue refuses a requested model that cannot be used as an
// outbound HTTP header field value, and reports true when the model is valid.
//
// Provider routes copy the requested model into header values — Freebuff's
// x-freebuff-model, AutoClaw's X-Request-Model, gemini-web's model header — and
// a model carrying CR, LF, NUL or another control byte is not a valid header
// field value. The request then fails later, during outbound request
// construction, as a transport error ("net/http: invalid header field value")
// that the client cannot trace back to its own input, and nothing is logged.
// Those bytes are malformed client input, so they are refused here at the
// request boundary with a 400, before any provider dispatch.
//
// httpguts.ValidHeaderFieldValue is exactly the rule the HTTP client applies
// when it writes the request, so SP and HTAB stay valid and only control bytes
// and DEL are refused: provider/model syntax, the ":free" suffix and the
// "@cf/..." spelling are unaffected.
func validateModelHeaderValue(w http.ResponseWriter, model string) bool {
	if httpguts.ValidHeaderFieldValue(model) {
		return true
	}
	handlerutil.WriteJSONError(w, http.StatusBadRequest,
		"malformed request: model name contains invalid characters")
	return false
}
