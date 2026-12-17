package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/auth"
)

// newLockoutRouter mounts the tests-only dashboard route table so the lockout
// endpoints are exercised the way production dispatches them: through the
// router, not a bare handler call.
func newLockoutRouter(t *testing.T) http.Handler {
	t.Helper()
	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	r := chi.NewRouter()
	RegisterRoutes(r, NewDashboardHandler(repo))
	return r
}

// lockIP drives a bucket into its first lockout (5 failures).
func lockIP(t *testing.T, ip string) {
	t.Helper()
	for range 5 {
		auth.RecordLoginFail(ip)
	}
	if locked, _ := auth.LoginLocked(ip); !locked {
		t.Fatalf("ip %s did not lock after 5 failures", ip)
	}
}

func TestHandleLoginLockoutsListAndUnlock(t *testing.T) {
	auth.ResetLoginLimiter()
	t.Cleanup(auth.ResetLoginLimiter)
	h := newLockoutRouter(t)

	// Empty list first: the positive response carries an empty array, not null.
	req := httptest.NewRequest(http.MethodGet, "/api/security/lockouts", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/security/lockouts got %d, want 200", rec.Code)
	}
	var empty struct {
		Lockouts []map[string]any `json:"lockouts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatalf("decode empty list: %v", err)
	}
	if empty.Lockouts == nil || len(empty.Lockouts) != 0 {
		t.Errorf("empty list = %+v, want non-nil empty array", empty.Lockouts)
	}

	// Two locked clients; the second locks later so it sorts first.
	lockIP(t, "203.0.113.10")
	time.Sleep(10 * time.Millisecond)
	lockIP(t, "203.0.113.11")

	req = httptest.NewRequest(http.MethodGet, "/api/security/lockouts", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/security/lockouts got %d, want 200", rec.Code)
	}
	var listed struct {
		Lockouts []map[string]any `json:"lockouts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed.Lockouts) != 2 {
		t.Fatalf("list = %+v, want 2 rows", listed.Lockouts)
	}
	// Newest lock first (lockUntil DESC).
	if ip := listed.Lockouts[0]["ip"]; ip != "203.0.113.11" {
		t.Errorf("first row ip = %v, want 203.0.113.11 (newest lock first)", ip)
	}
	if ip := listed.Lockouts[1]["ip"]; ip != "203.0.113.10" {
		t.Errorf("second row ip = %v, want 203.0.113.10", ip)
	}
	for _, field := range []string{"ip", "fails", "lockLevel", "lockUntil", "lastFailAt"} {
		if _, ok := listed.Lockouts[0][field]; !ok {
			t.Errorf("row missing Pro contract field %q: %+v", field, listed.Lockouts[0])
		}
	}

	// Unlock exactly one IP; the other stays locked.
	body := []byte(`{"action":"unlock","ip":"203.0.113.10"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/security/lockouts", bytes.NewReader(body))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST unlock got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if locked, _ := auth.LoginLocked("203.0.113.10"); locked {
		t.Error("unlocked IP must not be locked after POST unlock")
	}
	if locked, _ := auth.LoginLocked("203.0.113.11"); !locked {
		t.Error("unlock must not touch other IPs")
	}

	// The list reflects the unlock.
	req = httptest.NewRequest(http.MethodGet, "/api/security/lockouts", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var after struct {
		Lockouts []map[string]any `json:"lockouts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode list after unlock: %v", err)
	}
	if len(after.Lockouts) != 1 || after.Lockouts[0]["ip"] != "203.0.113.11" {
		t.Errorf("list after unlock = %+v, want only 203.0.113.11", after.Lockouts)
	}
}

func TestHandleUnlockLoginLockoutRejects(t *testing.T) {
	auth.ResetLoginLimiter()
	t.Cleanup(auth.ResetLoginLimiter)
	h := newLockoutRouter(t)
	lockIP(t, "203.0.113.20")

	tests := []struct {
		name string
		body string
	}{
		{"unknown action", `{"action":"flush","ip":"203.0.113.20"}`},
		{"missing ip", `{"action":"unlock"}`},
		{"empty ip", `{"action":"unlock","ip":"  "}`},
		{"invalid JSON", `{not json`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/security/lockouts", bytes.NewReader([]byte(tt.body)))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: got %d, want 400: %s", tt.name, rec.Code, rec.Body.String())
			}
		})
	}
	if locked, _ := auth.LoginLocked("203.0.113.20"); !locked {
		t.Error("a rejected unlock must not clear the bucket")
	}
}

func TestHandleUnlockLoginLockoutUnknownIPIsIdempotent(t *testing.T) {
	auth.ResetLoginLimiter()
	t.Cleanup(auth.ResetLoginLimiter)
	h := newLockoutRouter(t)

	req := httptest.NewRequest(http.MethodPost, "/api/security/lockouts", bytes.NewReader([]byte(`{"action":"unlock","ip":"203.0.113.99"}`)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unlock of an unknown IP got %d, want 200 (idempotent): %s", rec.Code, rec.Body.String())
	}
}
