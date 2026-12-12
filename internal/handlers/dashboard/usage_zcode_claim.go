package dashboard

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"sync"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

var (
	zcodeClaimMu       sync.Mutex
	zcodeClaimInFlight = make(map[string]bool)
)

// HandleGetZcodeClaimable handles GET /api/usage/{connectionId}/zcode-claim.
// Lists the plans this ZCode account may claim, so the reset modal can show a
// chooser before anything is spent.
func (h *DashboardHandler) HandleGetZcodeClaimable(w http.ResponseWriter, r *http.Request) {
	conn, jwt, deviceID, ok := h.zcodeClaimConnection(w, r)
	if !ok {
		return
	}
	plans, err := zcodeClaimable(r.Context(), jwt, deviceID)
	if err != nil {
		writePlainError(w, http.StatusBadGateway, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"connectionId": conn.ID,
		"plans":        plans,
	})
}

// HandleClaimZcodePlan handles POST /api/usage/{connectionId}/zcode-claim.
// Takes {planId} and posts the claim. A successful claim is followed by a
// caller-side quota refresh, so nothing is cached here.
func (h *DashboardHandler) HandleClaimZcodePlan(w http.ResponseWriter, r *http.Request) {
	conn, jwt, deviceID, ok := h.zcodeClaimConnection(w, r)
	if !ok {
		return
	}

	var body struct {
		PlanID string `json:"planId"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4*1024))
	if err != nil {
		writePlainError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	if len(raw) > 0 {
		if uerr := json.Unmarshal(raw, &body); uerr != nil {
			writePlainError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	body.PlanID = strings.TrimSpace(body.PlanID)
	if body.PlanID == "" {
		writePlainError(w, http.StatusBadRequest, "planId is required")
		return
	}

	// Claiming consumes a one-time campaign grant; a double submit must not
	// spend it twice, so one claim per connection runs at a time.
	zcodeClaimMu.Lock()
	if zcodeClaimInFlight[conn.ID] {
		zcodeClaimMu.Unlock()
		handlerutil.WriteJSONError(w, http.StatusConflict, "A ZCode plan claim is already in progress for this connection.")
		return
	}
	zcodeClaimInFlight[conn.ID] = true
	zcodeClaimMu.Unlock()
	defer func() {
		zcodeClaimMu.Lock()
		delete(zcodeClaimInFlight, conn.ID)
		zcodeClaimMu.Unlock()
	}()

	res, status, err := zcodeClaim(r.Context(), jwt, deviceID, body.PlanID)
	if err != nil {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			writePlainError(w, http.StatusUnauthorized, err.Error())
			return
		}
		// The claim may or may not have landed when the answer was not a
		// clean success: report the server's own message with the code so
		// the user can retry only when it is safe.
		out := map[string]any{
			"claimed": false,
			"planId":  body.PlanID,
			"code":    res.Code,
			"message": res.Message,
		}
		if out["message"] == "" {
			out["message"] = err.Error()
		}
		handlerutil.WriteJSON(w, http.StatusBadGateway, out)
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, res)
}

// zcodeClaimConnection resolves the connection and the credential triple the
// claim endpoints need: the plan JWT (access token) and the stored device id.
// It also enforces the zcode provider check, writing the error response itself
// when anything fails.
func (h *DashboardHandler) zcodeClaimConnection(w http.ResponseWriter, r *http.Request) (conn *models.ProviderConnection, jwt, deviceID string, ok bool) {
	connID := getURLParam(r, "connectionId")
	if connID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connectionId")
		return nil, "", "", false
	}
	row, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return nil, "", "", false
	}
	if row == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return nil, "", "", false
	}
	if row.Provider != "zcode" {
		writePlainError(w, http.StatusBadRequest, "Plan claims are only available for ZCode connections.")
		return nil, "", "", false
	}
	var data map[string]any
	if row.Data != "" {
		_ = json.Unmarshal([]byte(row.Data), &data)
	}
	accessToken, apiKey, psd := usageCreds(data)
	jwt = firstNonEmptyStr(accessToken, apiKey)
	if jwt == "" {
		writePlainError(w, http.StatusBadRequest, "ZCode plan token is missing. Re-authorize the connection.")
		return nil, "", "", false
	}
	return row, jwt, psdStr(psd, "deviceId"), true
}
