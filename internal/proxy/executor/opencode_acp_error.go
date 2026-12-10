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
