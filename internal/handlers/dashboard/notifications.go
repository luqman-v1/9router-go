package dashboard

import (
	"context"
	"encoding/json"
	"net/http"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// Trust inbox (issue #2664, 9router-pro v0.5.109-pro.38
// src/app/api/notifications/route.js): the durable notification list the
// dashboard bell reads. GET returns the events plus the unread count the
// badge shows; POST mutates it — mark one read, mark all read, clear a
// subject (which re-arms its producer condition), or record a dashboard-side
// event through the deduplicated generic intake.

// trustEventIntakeTitleLimit / trustEventIntakeDetailLimit cap the intake
// strings the way Pro's route does, so one bad caller cannot write a row the
// bell cannot render.
const trustEventIntakeTitleLimit = 200

// notificationActionBody is the POST /api/notifications body: the action and
// the fields that action needs, the same shape Pro's route decodes.
type notificationActionBody struct {
	Action  string `json:"action"`
	ID      *int64 `json:"id"`
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Level   string `json:"level"`
	Title   string `json:"title"`
	Detail  string `json:"detail"`
}

// HandleGetNotifications answers GET /api/notifications?unread=1 with
// {events, unread}. no-store: the badge polls it, and a cached unread count
// would stick after every action.
func (h *DashboardHandler) HandleGetNotifications(w http.ResponseWriter, r *http.Request) {
	events, err := h.Repo.ListTrustEvents(r.Context(), r.URL.Query().Get("unread") == "1", 100)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	unread, err := h.Repo.TrustUnreadCount(r.Context())
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	noStore(w)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "unread": unread})
}

// HandleNotificationActions answers POST /api/notifications with
// action ∈ read | read-all | clear-subject | event.
func (h *DashboardHandler) HandleNotificationActions(w http.ResponseWriter, r *http.Request) {
	var body notificationActionBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON"})
		return
	}
	ctx := r.Context()
	switch body.Action {
	case "read":
		if body.ID == nil {
			handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
			return
		}
		marked, err := h.Repo.MarkTrustEventRead(ctx, *body.ID)
		if err != nil {
			handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		if !marked {
			handlerutil.WriteJSON(w, http.StatusNotFound, map[string]any{"error": "Notification not found"})
			return
		}
		noStore(w)
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "read-all":
		cleared, err := h.Repo.MarkAllTrustEventsRead(ctx)
		if err != nil {
			handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		noStore(w)
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": cleared})
	case "clear-subject":
		if body.Kind == "" || body.Subject == "" {
			handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "kind and subject are required"})
			return
		}
		cleared, err := h.Repo.ClearTrustSubject(ctx, body.Kind, body.Subject)
		if err != nil {
			handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		noStore(w)
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": cleared})
	case "event":
		id, ok := h.recordIntakeEvent(ctx, w, body)
		if !ok {
			return
		}
		noStore(w)
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
	default:
		handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Unknown action"})
	}
}

// recordIntakeEvent validates and records the generic dashboard-side event,
// writing the error response itself. Only the known inbox kinds are accepted,
// so the intake cannot become a free-form spam hole. Pro truncates the title
// to 200 chars and drops over-long details; the repo handles the null shape.
func (h *DashboardHandler) recordIntakeEvent(ctx context.Context, w http.ResponseWriter, body notificationActionBody) (int64, bool) {
	known := false
	for _, k := range db.TrustEventIntakeKinds() {
		if k == body.Kind {
			known = true
			break
		}
	}
	if !known || body.Title == "" {
		handlerutil.WriteJSON(w, http.StatusBadRequest, map[string]any{"error": "Unknown action"})
		return 0, false
	}
	if body.Level == "" {
		body.Level = db.TrustEventLevelInfo
	}
	subject := body.Subject
	var detail *string
	if body.Detail != "" {
		detail = &body.Detail
	}
	id, err := h.Repo.RecordTrustEvent(ctx, db.TrustEvent{
		Kind:    body.Kind,
		Level:   body.Level,
		Subject: &subject,
		Title:   truncateRunes(body.Title, trustEventIntakeTitleLimit),
		Detail:  detail,
	})
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return 0, false
	}
	return id, true
}
