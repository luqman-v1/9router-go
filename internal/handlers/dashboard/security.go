package dashboard

import (
	"io"
	"net/http"
	"strings"

	json "encoding/json/v2"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/handlerutil"
)

// HandleListLoginLockouts handles GET /api/security/lockouts: the live per-IP
// login lockouts, newest lock first (the list side of Pro's admin security
// center).
func (h *DashboardHandler) HandleListLoginLockouts(w http.ResponseWriter, r *http.Request) {
	lockouts := auth.ListLoginLockouts()
	if lockouts == nil {
		lockouts = []auth.LoginLockout{}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"lockouts": lockouts})
}

// HandleUnlockLoginLockout handles POST /api/security/lockouts with
// {"action":"unlock","ip"}: clear exactly that IP's login bucket, the same
// reset a successful login gets. Anything else is a 400. The dashboard's
// audit middleware records the POST by itself.
func (h *DashboardHandler) HandleUnlockLoginLockout(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if action, _ := data["action"].(string); action != "unlock" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "unknown action")
		return
	}
	ip, _ := data["ip"].(string)
	ip = strings.TrimSpace(ip)
	if ip == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing ip")
		return
	}
	auth.ClearLoginLockout(ip)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"unlocked": ip})
}
