package dashboard

import (
	"io"
	"net/http"

	json "encoding/json/v2"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/handlerutil"
)

// HandleAuthTotpGet handles GET /api/auth/totp: the operator-facing second
// factor state (9router-pro v0.5.109-pro.38 parity). The secret never leaves
// this endpoint; setup carries it once in the POST response.
func (h *DashboardHandler) HandleAuthTotpGet(w http.ResponseWriter, r *http.Request) {
	cfg := auth.TotpLoadConfig(h.Repo)
	noStore(w)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"enabled":              cfg.Enabled,
		"backupCodesRemaining": len(cfg.BackupHashes),
		"hasPendingSetup":      cfg.PendingSecret != "",
	})
}

// HandleAuthTotpPost handles POST /api/auth/totp with action =
// setup|enable|disable. Setup is two-step: the pending secret + otpauth URL +
// backup codes are shown once, and nothing is enforced until `enable` proves a
// valid code. Disable accepts either an authenticator code or a backup code.
func (h *DashboardHandler) HandleAuthTotpPost(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writePlainError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var payload struct {
		Action string `json:"action"`
		Code   string `json:"code"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		writePlainError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	switch payload.Action {
	case "setup":
		secret, otpauthURL, codes, err := auth.TotpStartSetup(h.Repo)
		if err != nil {
			noStore(w)
			handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		noStore(w)
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"secret":      secret,
			"otpauthUrl":  otpauthURL,
			"backupCodes": codes,
		})
	case "enable":
		if !auth.TotpEnable(h.Repo, payload.Code) {
			noStore(w)
			handlerutil.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Invalid authenticator code"})
			return
		}
		noStore(w)
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"enabled": true})
	case "disable":
		if !auth.TotpDisable(h.Repo, payload.Code) {
			noStore(w)
			handlerutil.WriteJSON(w, http.StatusUnauthorized, map[string]any{"error": "Invalid authenticator or backup code"})
			return
		}
		noStore(w)
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"enabled": false})
	default:
		writePlainError(w, http.StatusBadRequest, "Unknown action")
	}
}
