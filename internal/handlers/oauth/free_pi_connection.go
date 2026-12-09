package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// saveFreePiConnection persists the connection a successful login produced.
//
// It deliberately does NOT store a session id. The executor derives one from the
// account identity (see executor/free_pi_session.go), and a stored value would be
// read back as an operator PIN — which freePiRotatedSessionIDFor returns at every
// step, so a mid-conversation account switch could never rotate the session and
// upstream would keep refusing the conversation as owned by another account.
// Persisting the derived value here is what caused that: it looked like a cache,
// but every reader treats the field as authoritative.
func (h *OAuthHandler) saveFreePiConnection(w http.ResponseWriter, r *http.Request, token string) {
	cv, err := freePiFetchClientVersion(r.Context())
	if err != nil {
		// Not fatal: the token is the thing that matters, and the catalogue is
		// re-derivable later.
		log.Warn("oauth", "free-pi client-version unavailable; using the compiled-in floor", "error", err)
	}

	clientVersion := cv.Latest
	if clientVersion == "" {
		clientVersion = providers.FreePiClientVersion
	}

	connID := "fp-" + shortHash(token)
	providerSpecific := map[string]any{
		"authMethod":           "device_flow",
		"freePiClientVersion":  clientVersion,
		"freePiConsentVersion": providers.FreePiConsentVersion,
	}
	if models := freePiModelIDs(cv); len(models) > 0 {
		providerSpecific["freePiModels"] = models
	}

	connName := connectionDisplayName(providers.FreePiProviderID, "", "", connID)

	data := map[string]any{
		"apiKey":               token,
		"accessToken":          token,
		"providerSpecificData": providerSpecific,
	}
	dataBytes, err := json.Marshal(data)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to marshal connection data")
		return
	}

	if h.Repo == nil || h.Repo.RawDB() == nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "connected", "connectionId": connID,
		})
		return
	}

	ctx := r.Context()
	existing, getErr := h.Repo.GetProviderConnectionByID(connID)
	if getErr == nil && existing != nil {
		err = h.Repo.ReplaceProviderConnectionPayload(ctx, connID, connName, string(dataBytes))
		if err == nil && existing.IsActive == 0 {
			// BOOLEAN on PostgreSQL: bind the flag, not the SQLite 1.
			_, err = h.Repo.RawDB().ExecContext(ctx,
				"UPDATE providerConnections SET isActive = ? WHERE id = ?", true, connID)
		}
	} else {
		err = h.createSealedConnection(ctx, connID, providers.FreePiProviderID, "oauth", connName, dataBytes)
	}
	if err != nil {
		log.Error("oauth", "save free-pi connection failed", "conn", connID, "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, fmt.Sprintf("failed to save connection: %v", err))
		return
	}

	log.Info("oauth", "saved free-pi connection", "conn", connID, "clientVersion", clientVersion)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "connected",
		"connectionId": connID,
	})
}

// freePiConnection loads one connection row.
func (h *OAuthHandler) freePiConnection(connID string) (*models.ProviderConnection, error) {
	if h.Repo == nil {
		return nil, errors.New("no repository configured")
	}
	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		return nil, fmt.Errorf("load connection %s: %w", connID, err)
	}
	if conn == nil || conn.Provider != providers.FreePiProviderID {
		return nil, fmt.Errorf("no free-pi connection with id %s", connID)
	}
	return conn, nil
}

// freePiConnectionToken reads the bearer credential off a connection row. The
// device flow writes it under both apiKey and accessToken; a manually created
// connection may carry only one.
func freePiConnectionToken(conn *models.ProviderConnection) string {
	if conn == nil {
		return ""
	}
	var data struct {
		APIKey      string `json:"apiKey"`
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		log.Error("oauth", "parse free-pi connection data failed", "conn", conn.ID, "error", err)
		return ""
	}
	if data.APIKey != "" {
		return data.APIKey
	}
	return data.AccessToken
}

// truncateBody keeps upstream prose in an error message without letting a huge
// HTML error page into a log line or an HTTP response.
func truncateBody(raw []byte) string {
	const max = 200
	s := string(bytes.TrimSpace(raw))
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
