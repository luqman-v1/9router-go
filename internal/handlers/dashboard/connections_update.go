package dashboard

import (
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/samber/lo"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
	"9router/proxy/internal/usagetracker"
)

func (h *DashboardHandler) HandleUpdateConnection(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connection id")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var rawBody map[string]any
	if err := json.Unmarshal(body, &rawBody); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	_, hasName := rawBody["name"]
	_, hasPriority := rawBody["priority"]
	_, hasData := rawBody["data"]
	_, hasPSD := rawBody["providerSpecificData"]
	_, hasAssignedModel := rawBody["assignedModel"]
	_, hasProxyPool := rawBody["proxyPoolId"]
	_, hasAllowPrivate := rawBody["allowPrivateNetworking"]
	hasIgnoreRateLimit := false
	var ignoreRateLimitVal bool
	if v, ok := rawBody["ignoreRateLimit"].(bool); ok {
		hasIgnoreRateLimit = true
		ignoreRateLimitVal = v
	}
	hasMediaEnabled := false
	var mediaEnabledVal bool
	if v, ok := rawBody["mediaEnabled"].(bool); ok {
		hasMediaEnabled = true
		mediaEnabledVal = v
	}
	hasIsMediaActive := false
	var isMediaActiveVal bool
	if v, ok := rawBody["isMediaActive"].(bool); ok {
		hasIsMediaActive = true
		isMediaActiveVal = v
	}
	hasDisabledKinds := false
	var disabledKindsVal []string
	if dk, ok := rawBody["disabledKinds"].([]any); ok {
		hasDisabledKinds = true
		for _, item := range dk {
			if s, ok := item.(string); ok {
				disabledKindsVal = append(disabledKindsVal, s)
			}
		}
	} else if dk, ok := rawBody["disabledKinds"].([]string); ok {
		hasDisabledKinds = true
		disabledKindsVal = dk
	}
	// Issue #154: rotating the credential from the edit modal. Blank (or
	// whitespace-only) means "keep the stored key" — the modal shows it as a
	// mask and sends nothing when the user did not type one.
	newAPIKey := ""
	if s, ok := rawBody["apiKey"].(string); ok {
		newAPIKey = strings.TrimSpace(s)
	}
	hasAPIKey := newAPIKey != ""
	a, hasIsActive := rawBody["isActive"].(bool)

	// Issue #2679: the credential expiration registry. All four fields are
	// top-level and previously unhandled here, so nothing upstream of this
	// block can have consumed them. Omitted = untouched; empty expiryType /
	// expiresAt = deliberate clear (untracked / unknown); note empty = clear.
	hasExpiryType := false
	expiryTypeVal := ""
	if v, ok := rawBody["expiryType"].(string); ok {
		hasExpiryType = true
		expiryTypeVal = strings.TrimSpace(v)
	}
	hasExpiresAt := false
	expiresAtVal := ""
	if v, ok := rawBody["expiresAt"].(string); ok {
		hasExpiresAt = true
		expiresAtVal = strings.TrimSpace(v)
	}
	hasAlertDays := false
	alertDaysVal := 0
	if v, ok := rawBody["alertDays"].(float64); ok {
		hasAlertDays = true
		alertDaysVal = int(v)
	}
	hasNote := false
	noteVal := ""
	if v, ok := rawBody["note"].(string); ok {
		hasNote = true
		noteVal = strings.TrimSpace(v)
	}
	hasExpiryFields := hasExpiryType || hasExpiresAt || hasAlertDays || hasNote

	// Upstream normalizeProxyPoolUpdate: null/""/"__none__" unbinds, anything
	// else must reference an existing pool.
	proxyPoolID := ""
	unbindProxyPool := false
	if hasProxyPool {
		switch v := rawBody["proxyPoolId"].(type) {
		case nil:
			unbindProxyPool = true
		case string:
			trimmed := strings.TrimSpace(v)
			if trimmed == "" || trimmed == "__none__" {
				unbindProxyPool = true
			} else {
				proxyPoolID = trimmed
			}
		default:
			unbindProxyPool = true
		}
		if proxyPoolID != "" {
			pool, perr := h.Repo.GetProxyPool(proxyPoolID)
			if perr != nil || pool == nil {
				handlerutil.WriteJSONError(w, http.StatusBadRequest, "Proxy pool not found")
				return
			}
		}
	}

	// Fast path: if only updating active status
	if hasIsActive && !hasName && !hasPriority && !hasData && !hasPSD && !hasAssignedModel && !hasProxyPool && !hasAPIKey && !hasAllowPrivate && !hasMediaEnabled && !hasIsMediaActive && !hasDisabledKinds && !hasIgnoreRateLimit && !hasExpiryFields {
		// RowsAffected handles missing IDs without fetching and opening the credential.
		if err := h.Repo.SetConnectionStatus(id, a); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
				return
			}
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		// The active flag gates the usage stream's connection-name map.
		usagetracker.GetTracker().InvalidateConnNames()
		if a {
			chat.ClearCodexQuotaBlock(id)
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id, "isActive": a})
		return
	}

	existing, err := h.Repo.GetProviderConnectionByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}

	name := ""
	if n, ok := rawBody["name"].(string); ok && n != "" {
		name = n
	} else if existing.Name != nil {
		name = *existing.Name
	}
	// A NULL priority must stay NULL. Defaulting it to 0 would sort this row
	// ahead of every other account (0 beats every positive rank) and silently
	// promote it to the top of the rotation on any unrelated edit — rename,
	// proxy assignment, model assignment.
	priority := existing.Priority
	if p, ok := rawBody["priority"].(float64); ok {
		priority = lo.ToPtr(int(p))
	}
	isActive := existing.IsActive == 1
	if hasIsActive {
		isActive = a
	}

	// Refused bodies leave the row untouched: every registry field is
	// validated before either write runs.
	if hasExpiryType && expiryTypeVal != "" && !db.IsValidConnectionExpiryType(expiryTypeVal) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"invalid expiryType "+expiryTypeVal+" (want oauth_token, subscription, api_credits or free_tier_reset)")
		return
	}
	if hasExpiresAt && expiresAtVal != "" {
		if _, perr := time.Parse(time.RFC3339, expiresAtVal); perr != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest,
				"invalid expiresAt "+expiresAtVal+" (want an RFC3339 timestamp)")
			return
		}
	}
	if hasAlertDays && (alertDaysVal < 0 || alertDaysVal > maxConnectionAlertDays) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"invalid alertDays (want 0..365)")
		return
	}
	if hasNote && len(noteVal) > maxConnectionNoteLen {
		handlerutil.WriteJSONError(w, http.StatusBadRequest,
			"note exceeds max maxConnectionNoteLen")
		return
	}

	dataStr := existing.Data
	if hasData || hasPSD || hasAssignedModel || hasProxyPool || hasAPIKey || hasAllowPrivate || hasMediaEnabled || hasIsMediaActive || hasDisabledKinds || hasIgnoreRateLimit {
		dataMap := make(map[string]any)
		if existing.Data != "" {
			_ = json.Unmarshal([]byte(existing.Data), &dataMap)
		}

		if hasData && rawBody["data"] != nil {
			switch d := rawBody["data"].(type) {
			case string:
				var m map[string]any
				if err := json.Unmarshal([]byte(d), &m); err == nil {
					for k, v := range m {
						if k == "providerSpecificData" {
							if psd, ok := v.(map[string]any); ok {
								mergeMapField(dataMap, "providerSpecificData", psd)
								continue
							}
						}
						dataMap[k] = v
					}
				} else {
					dataStr = d
				}
			case map[string]any:
				for k, v := range d {
					if k == "providerSpecificData" {
						if psd, ok := v.(map[string]any); ok {
							mergeMapField(dataMap, "providerSpecificData", psd)
							continue
						}
					}
					dataMap[k] = v
				}
			}
		}

		// Issue #154: credential rotation. Only the key itself is replaced —
		// testStatus/lastError stay whatever the last probe decided. The modal
		// clears them explicitly once it has validated the new key against the
		// provider, which is the only evidence that justifies marking the row
		// active again (upstream EditConnectionModal sends testStatus).
		if hasAPIKey {
			dataMap["apiKey"] = newAPIKey
		}

		if hasPSD {
			if psd, ok := rawBody["providerSpecificData"].(map[string]any); ok {
				mergeMapField(dataMap, "providerSpecificData", psd)
			}
		}

		if hasAssignedModel {
			if am, ok := rawBody["assignedModel"].(string); ok {
				dataMap["assignedModel"] = am
			} else if rawBody["assignedModel"] == nil {
				delete(dataMap, "assignedModel")
			}
		}

		if hasProxyPool {
			// Write both locations: upstream keeps the binding in
			// providerSpecificData.proxyPoolId, while this backend's chat
			// resolver reads the top-level proxyPoolId.
			if unbindProxyPool {
				delete(dataMap, "proxyPoolId")
				if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok {
					delete(psd, "proxyPoolId")
				}
			} else {
				dataMap["proxyPoolId"] = proxyPoolID
				mergeMapField(dataMap, "providerSpecificData", map[string]any{"proxyPoolId": proxyPoolID})
			}
		}

		if hasAllowPrivate {
			if v, ok := rawBody["allowPrivateNetworking"].(bool); ok && v {
				dataMap["allowPrivateNetworking"] = true
			} else {
				delete(dataMap, "allowPrivateNetworking")
			}
		}

		if hasIgnoreRateLimit {
			// Same shape as allowPrivateNetworking: false removes the field so
			// a cleared toggle does not leave a stale false in the blob.
			if ignoreRateLimitVal {
				dataMap["ignoreRateLimit"] = true
			} else {
				delete(dataMap, "ignoreRateLimit")
			}
		}

		if hasMediaEnabled {
			dataMap["mediaEnabled"] = mediaEnabledVal
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok && psd != nil {
				psd["mediaEnabled"] = mediaEnabledVal
			}
		}

		if hasIsMediaActive {
			dataMap["isMediaActive"] = isMediaActiveVal
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok && psd != nil {
				psd["isMediaActive"] = isMediaActiveVal
			}
		}

		if hasDisabledKinds {
			dataMap["disabledKinds"] = disabledKindsVal
			if psd, ok := dataMap["providerSpecificData"].(map[string]any); ok && psd != nil {
				psd["disabledKinds"] = disabledKindsVal
			}
		}

		if b, err := json.Marshal(dataMap); err == nil {
			dataStr = string(b)
		}
	}

	if err := h.Repo.UpdateProviderConnection(id, name, priority, isActive, dataStr); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// A rename or active-flag change must reach the usage stream immediately,
	// not at the next connNamesTTL window.
	usagetracker.GetTracker().InvalidateConnNames()
	if hasExpiryFields {
		u := db.ConnectionExpiryUpdate{}
		if hasExpiryType {
			u.ExpiryType = &expiryTypeVal
		}
		if hasExpiresAt {
			u.ExpiresAt = &expiresAtVal
		}
		if hasAlertDays {
			u.AlertDays = &alertDaysVal
		}
		if hasNote {
			u.Note = &noteVal
		}
		if err := h.Repo.UpdateConnectionExpiry(r.Context(), id, u); err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if hasIsActive && a {
		chat.ClearCodexQuotaBlock(id)
	}
	// The edit may have changed the node's baseUrl or the credential; the
	// cached catalogue belongs to the previous configuration.
	liveModelsCatalog.invalidate(id)

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"id":            id,
		"isActive":      isActive,
		"mediaEnabled":  models.IsConnectionMediaActive(dataStr),
		"isMediaActive": models.IsConnectionMediaActive(dataStr),
	})
}
