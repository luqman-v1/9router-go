package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
	"github.com/go-chi/chi/v5"
)

// Trust-inbox behavioral tests (issue #2664). Everything is driven through the
// mounted route table and the login handler's own fail path, so the suite
// compiles against a pristine base — where it fails, because
// /api/notifications answers 404 and no producer exists. That failing run is
// the behavioral red for the new repo symbols the feature adds.

// trustInboxBehaviorRepo opens a real schema over a throwaway SQLite file.
// EnsureCoreSchema builds the full runtime shape, trustEvents table included.
func trustInboxBehaviorRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, err := db.OpenDatabase(filepath.Join(t.TempDir(), "trust-inbox.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return db.NewRepo(conn)
}

// notifRouter mounts the dashboard route table over the repo.
func notifRouter(repo *db.Repo) (chi.Router, *DashboardHandler) {
	h := NewDashboardHandler(repo)
	r := chi.NewRouter()
	RegisterRoutes(r, h)
	return r, h
}

// notifEvent is the wire shape the bell reads; decoded locally so the test
// stays a behavioral check of the endpoint rather than of the repo type.
type notifEvent struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Level   string `json:"level"`
	Subject string `json:"subject"`
	Title   string `json:"title"`
	Read    bool   `json:"read"`
}

type notifList struct {
	Events []notifEvent `json:"events"`
	Unread int          `json:"unread"`
}

func getNotifications(t *testing.T, router chi.Router, query string) notifList {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notifications"+query, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/notifications%s = %d, want 200: %s", query, rec.Code, rec.Body.String())
	}
	var list notifList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	return list
}

func postNotification(t *testing.T, router chi.Router, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/notifications",
		bytes.NewBufferString(body)))
	if rec.Code >= 500 {
		t.Fatalf("POST = %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestNotificationsEndpointBehavior(t *testing.T) {
	router, _ := notifRouter(trustInboxBehaviorRepo(t))

	// The inbox starts empty: an explicit empty array, not null, so the bell
	// can iterate it without a nil check.
	list := getNotifications(t, router, "")
	if list.Events == nil || len(list.Events) != 0 || list.Unread != 0 {
		t.Fatalf("fresh inbox = %+v, want empty events and unread 0", list)
	}

	// Generic intake (the dashboard-side producer path) records and the bell
	// count moves.
	code, out := postNotification(t, router,
		`{"action":"event","kind":"job","level":"warn","subject":"run-1","title":"Nightly job finished"}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("intake = %d %v, want 200 ok", code, out)
	}
	firstID := int64(out["id"].(float64))
	if firstID <= 0 {
		t.Fatalf("intake id = %v, want > 0", out["id"])
	}
	list = getNotifications(t, router, "?unread=1")
	if len(list.Events) != 1 || list.Unread != 1 {
		t.Fatalf("after intake = %+v, want one unread event", list)
	}
	ev := list.Events[0]
	if ev.Kind != "job" || ev.Level != "warn" || ev.Title != "Nightly job finished" || ev.Read {
		t.Errorf("event = %+v, want unread job/warn with its title", ev)
	}

	// A repeat of the same condition dedupes into the live unread event.
	code, out = postNotification(t, router,
		`{"action":"event","kind":"job","level":"warn","subject":"run-1","title":"Nightly job finished"}`)
	if code != http.StatusOK || int64(out["id"].(float64)) != firstID {
		t.Fatalf("repeat intake = %d %v, want dedupe onto id %d", code, out, firstID)
	}
	if list := getNotifications(t, router, "?unread=1"); list.Unread != 1 {
		t.Fatalf("repeat intake left unread %d, want 1", list.Unread)
	}

	// The intake is not a free-form spam hole: unknown kinds are refused.
	if code, _ := postNotification(t, router, `{"action":"event","kind":"nope","title":"x"}`); code != http.StatusBadRequest {
		t.Errorf("unknown kind = %d, want 400", code)
	}

	// Mark one read: the unread count follows, an unknown id is a 404.
	if code, out := postNotification(t, router,
		`{"action":"read","id":`+strconv.FormatInt(firstID, 10)+`}`); code != http.StatusOK || out["ok"] != true {
		t.Fatalf("read = %d %v, want 200 ok", code, out)
	}
	if list := getNotifications(t, router, ""); list.Unread != 0 || list.Events[0].Read != true {
		t.Fatalf("after read = %+v, want unread 0 and the event read", list)
	}
	if code, _ := postNotification(t, router, `{"action":"read","id":999999}`); code != http.StatusNotFound {
		t.Errorf("read unknown id = %d, want 404", code)
	}

	// clear-subject marks the subject's unread events read and re-arms the
	// condition: the next event for the same subject is unread again.
	if _, out := postNotification(t, router,
		`{"action":"event","kind":"job","level":"warn","subject":"run-1","title":"Nightly job finished"}`); out["id"] == nil {
		t.Fatal("re-armed intake returned no id")
	}
	code, out = postNotification(t, router, `{"action":"clear-subject","kind":"job","subject":"run-1"}`)
	if code != http.StatusOK || out["cleared"].(float64) != 1 {
		t.Fatalf("clear-subject = %d %v, want 200 cleared 1", code, out)
	}
	if list := getNotifications(t, router, ""); list.Unread != 0 {
		t.Fatalf("after clear-subject unread = %d, want 0", list.Unread)
	}
	postNotification(t, router,
		`{"action":"event","kind":"job","level":"warn","subject":"run-1","title":"Nightly job finished"}`)
	if list := getNotifications(t, router, "?unread=1"); list.Unread != 1 {
		t.Fatalf("post-clear recurrence unread = %d, want 1 (clear must re-arm)", list.Unread)
	}

	// read-all drains the badge.
	code, out = postNotification(t, router, `{"action":"read-all"}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("read-all = %d %v, want 200 ok", code, out)
	}
	if list := getNotifications(t, router, ""); list.Unread != 0 {
		t.Errorf("after read-all unread = %d, want 0", list.Unread)
	}

	// Unknown actions are a 400 with Pro's error string.
	if code, out := postNotification(t, router, `{"action":"nope"}`); code != http.StatusBadRequest || out["error"] != "Unknown action" {
		t.Errorf("unknown action = %d %v, want 400 Unknown action", code, out)
	}
}

// TestLoginFailProducerRecordsSecurityEvent drives the existing per-IP
// login-fail path: the 5th failed sign-in inside the fail window lands a
// security/critical event in the inbox, best-effort (the fail call itself
// returns normally).
func TestLoginFailProducerRecordsSecurityEvent(t *testing.T) {
	router, _ := notifRouter(trustInboxBehaviorRepo(t))
	auth.ResetLoginLimiter()
	t.Cleanup(auth.ResetLoginLimiter)
	const ip = "203.0.113.77"

	for i := 0; i < 4; i++ {
		_ = auth.RecordLoginFail(ip)
	}
	if list := getNotifications(t, router, "?unread=1"); list.Unread != 0 {
		t.Fatalf("4 failed sign-ins recorded %d events, want none below the threshold", list.Unread)
	}

	_ = auth.RecordLoginFail(ip) // the 5th within the window
	list := getNotifications(t, router, "?unread=1")
	if list.Unread != 1 || len(list.Events) != 1 {
		t.Fatalf("after the 5th fail: %+v, want exactly one unread event", list)
	}
	ev := list.Events[0]
	if ev.Kind != "security" || ev.Level != "critical" {
		t.Errorf("event kind/level = %s/%s, want security/critical", ev.Kind, ev.Level)
	}
	if ev.Title != "Repeated failed sign-ins from "+ip {
		t.Errorf("title = %q", ev.Title)
	}
}
