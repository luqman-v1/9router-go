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
