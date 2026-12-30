package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestWebhookEventsGETFlagsOnly pins the pro contract (issue #2665): GET
// /api/settings/webhook-events answers webhookEnabled, webhookConfigured and
// the normalized events object — never the URL, never the secret, and a row
// that never stored maskCredentials reads as masking ON.
func TestWebhookEventsGETFlagsOnly(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{
		"webhookEnabled": true,
		"webhookUrl":     "http://127.0.0.1:9999/hook",
		"webhookSecret":  "s3cret-hmac-key",
		"webhookEvents":  map[string]any{"usage": true},
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	router := setupTestRouter(repo)

	req := httptest.NewRequest(http.MethodGet, "/api/settings/webhook-events", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	var view map[string]any
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if view["webhookEnabled"] != true {
		t.Errorf("webhookEnabled = %v, want true", view["webhookEnabled"])
	}
	if view["webhookConfigured"] != true {
		t.Errorf("webhookConfigured = %v, want true", view["webhookConfigured"])
	}
	events, ok := view["events"].(map[string]any)
	if !ok {
		t.Fatalf("events missing or not an object: %v", view["events"])
	}
	if events["usage"] != true || events["quota"] != false || events["error"] != false {
		t.Errorf("event flags = %v, want usage true, quota/error false", events)
	}
	if events["maskCredentials"] != true {
		t.Errorf("maskCredentials = %v, want true (default with the member absent)", events["maskCredentials"])
	}
	if strings.Contains(body, "s3cret-hmac-key") || strings.Contains(body, "127.0.0.1:9999") {
		t.Errorf("flags-only response leaked URL or secret: %s", body)
	}
	if _, ok := view["webhookUrl"]; ok {
		t.Errorf("response carries webhookUrl: %s", body)
	}
	if _, ok := view["webhookSecret"]; ok {
		t.Errorf("response carries webhookSecret: %s", body)
	}
}

// TestSettingsGETHidesWebhookSecret proves the generic settings GET drops the
// webhook secret the same way it drops the dashboard password.
func TestSettingsGETHidesWebhookSecret(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"webhookSecret": "s3cret-hmac-key"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	router := setupTestRouter(repo)
	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "s3cret-hmac-key") {
		t.Errorf("GET /api/settings leaked the webhook secret: %s", rec.Body.String())
	}
}

// TestWebhookEventsPOSTUnknownFlagRejected pins the closed flag set: an
// unknown event name is a 400 before anything is stored, so a typo cannot
// read back as "configured off".
func TestWebhookEventsPOSTUnknownFlagRejected(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	req := httptest.NewRequest(http.MethodPost, "/api/settings/webhook-events",
		strings.NewReader(`{"events":{"usage":true,"bogus":true}}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}
