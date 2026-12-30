package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/service"
	"9router/proxy/internal/shutdown"
	"9router/proxy/internal/updater"
)

var (
	restartSelf          = updater.RestartSelf
	restartSelfSupported = updater.RestartSupported
	serviceStatus        = service.Status
	requestStop          = shutdown.RequestStop
)

var restartDelay = 200 * time.Millisecond

const restartConfirm = "restart"

func (h *DashboardHandler) HandleRestartGateway(w http.ResponseWriter, r *http.Request) {
	// The confirm word is only meaningful when the caller could set a JSON body.
	// A cross-site form post cannot, so requiring the media type makes the
	// promise real instead of incidental, and the trailing-bytes check stops a
	// second document riding along behind the confirm object.
	if ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))); !strings.HasPrefix(ct, "application/json") {
		handlerutil.WriteJSONError(w, http.StatusUnsupportedMediaType, "application/json body required")
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	var req struct {
		Confirm string `json:"confirm"`
	}
	if err := dec.Decode(&req); err != nil || req.Confirm != restartConfirm {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, `send {"confirm":"`+restartConfirm+`"} to restart the gateway`)
		return
	}
	if dec.More() {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "unexpected trailing data")
		return
	}
	restart, err := planRestart()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "cannot restart this process: "+err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success":    true,
		"restarting": true,
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	// Both are read here, not in the goroutine: a reader of the package vars
	// after the response would race a caller that swaps them.
	delay := restartDelay
	go func() {
		time.Sleep(delay)
		restart()
	}()
}

func planRestart() (func(), error) {
	// The supervisor branch needs a supervisor that is actually running: a unit
	// file on disk proves nothing. With the unit installed but inactive, asking
	// for a stop would leave the gateway down, so an inactive or unknown state
	// falls through to the self-restart.
	if info, ok := serviceStatus(); ok && info.Active && !info.ActiveUnknown && supervisorRestartsOnExit(info.Backend) {
		return requestStop, nil
	}
	if err := restartSelfSupported(); err != nil {
		return nil, err
	}
	return restartSelf, nil
}

func supervisorRestartsOnExit(backend service.Backend) bool {
	switch backend {
	case service.BackendSystemdUser, service.BackendLaunchd, service.BackendOpenRC, service.BackendRunit:
		return true
	default:
		return false
	}
}
