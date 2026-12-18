package dashboard

import (
	"io"
	"net/http"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// webhookEventFlags is the closed set of event flags the endpoint accepts.
// The pro contract (issue #2665) says exactly these four names; an unknown
// flag is a 400 rather than a silent ignore, so a typo cannot read back as
// "configured off".
var webhookEventFlags = []string{"usage", "quota", "error", "maskCredentials"}

// HandleGetWebhookEvents answers GET /api/settings/webhook-events with the
// event flags only: webhookEnabled, webhookConfigured and the events object.
// The URL and secret never leave the process through this endpoint —
// webhookConfigured is the only URL-derived bit a client gets.
func (h *DashboardHandler) HandleGetWebhookEvents(w http.ResponseWriter, r *http.Request) {
	s := h.webhookSettings()
	handlerutil.WriteJSON(w, http.StatusOK, webhookEventsView(s))
}

// HandleUpdateWebhookEvents answers POST /api/settings/webhook-events. Only
// the event flags change: the webhook URL, secret and enabled switch are
// owned by the settings PUT and are preserved untouched. An unknown event
// flag is refused with 400 before anything is stored.
func (h *DashboardHandler) HandleUpdateWebhookEvents(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()
	var payload struct {
		Events map[string]bool `json:"events"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	for k := range payload.Events {
		known := false
		for _, flag := range webhookEventFlags {
			if k == flag {
				known = true
				break
			}
		}
		if !known {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "unknown event flag "+k)
			return
		}
	}

	s := h.webhookSettings()
	events := s.WebhookEvents
	if v, ok := payload.Events["usage"]; ok {
		events.Usage = v
	}
	if v, ok := payload.Events["quota"]; ok {
		events.Quota = v
	}
	if v, ok := payload.Events["error"]; ok {
		events.Error = v
	}
	if v, ok := payload.Events["maskCredentials"]; ok {
		events.MaskCredentials = &v
	}
	if err := h.Repo.UpdateSettingsRaw(map[string]any{"webhookEvents": events}); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, webhookEventsView(&db.SettingsData{
		WebhookEnabled: s.WebhookEnabled,
		WebhookUrl:     s.WebhookUrl,
		WebhookEvents:  events,
	}))
}

// webhookSettings reads the settings row, falling back to the defaults for a
// fresh install so the endpoints answer before the first save.
func (h *DashboardHandler) webhookSettings() *db.SettingsData {
	s, err := h.Repo.GetSettings()
	if err != nil || s == nil {
		return db.DefaultSettings()
	}
	return s
}

// webhookEventsView renders the flags-only response shape. maskCredentials
// is normalized through MaskingEnabled, so the default (member absent) reads
// as ON in the response.
func webhookEventsView(s *db.SettingsData) map[string]any {
	return map[string]any{
		"webhookEnabled":    s.WebhookEnabled,
		"webhookConfigured": s.WebhookUrl != "",
		"events": map[string]any{
			"usage":           s.WebhookEvents.Usage,
			"quota":           s.WebhookEvents.Quota,
			"error":           s.WebhookEvents.Error,
			"maskCredentials": s.WebhookEvents.MaskingEnabled(),
		},
	}
}
