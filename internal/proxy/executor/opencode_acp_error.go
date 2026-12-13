package executor

import (
	"errors"
	"net/http"

	"9router/proxy/internal/acp/opencode"
	"9router/proxy/internal/proxy"
)

// opencodeACPError maps an opencode-acp failure onto the HTTP status the
// router acts on. It is the opencode counterpart of acpError, which serves
// the agy-acp lane.
func opencodeACPError(err error) error {
	if err == nil {
		return nil
	}
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, opencode.ErrFreeLimit):
		// The free-tier gate refused this egress. Keep the gate's
		// FreeUsageLimitError token in the body: the chat handler's proxy
		// walk recognizes the refusal by it and moves to the next egress
		// instead of parking the connection.
		return &proxy.UpstreamError{StatusCode: http.StatusTooManyRequests, Body: jsonError("opencode-acp: free tier refused this egress (FreeUsageLimitError): " + err.Error())}
	case errors.Is(err, opencode.ErrAuth):
		status = http.StatusUnauthorized
	case errors.Is(err, opencode.ErrQuota):
		status = http.StatusTooManyRequests
	case errors.Is(err, opencode.ErrPolicy):
		status = http.StatusForbidden
	case errors.Is(err, opencode.ErrBinary):
		status = http.StatusServiceUnavailable
	case errors.Is(err, opencode.ErrNoModel), errors.Is(err, opencode.ErrStall):
	}
	return &proxy.UpstreamError{StatusCode: status, Body: jsonError("opencode-acp: " + err.Error())}
}
