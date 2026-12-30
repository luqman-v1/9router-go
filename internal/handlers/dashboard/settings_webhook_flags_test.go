package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestWebhookEventsPOSTChangesOnlyFlags pins the write scope: only the event
// flags change; the URL, the secret and the enabled switch — owned by the
// settings PUT — are preserved untouched.
func TestWebhookEventsPOSTChangesOnlyFlags(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{
		"webhookEnabled": true,
		"webhookUrl":     "http://127.0.0.1:9999/hook",
		"webhookSecret":  "s3cret-hmac-key",
		"webhookEvents":  map[string]any{"quota": true},
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	router := setupTestRouter(repo)

	req := httptest.NewRequest(http.MethodPost, "/api/settings/webhook-events",
		strings.NewReader(`{"events":{"usage":true,"quota":false,"maskCredentials":false}}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	events := view["events"].(map[string]any)
	if events["usage"] != true || events["quota"] != false {
		t.Errorf("flags after POST = %v, want usage true, quota false", events)
	}
	if events["maskCredentials"] != false {
		t.Errorf("maskCredentials after POST = %v, want false (operator opt-out)", events["maskCredentials"])
	}

	// The stored row kept everything the endpoint does not own.
	s, err := repo.GetSettings()
	if err != nil || s == nil {
		t.Fatalf("read settings back: %v", err)
	}
	if s.WebhookUrl != "http://127.0.0.1:9999/hook" || s.WebhookSecret != "s3cret-hmac-key" || !s.WebhookEnabled {
		t.Errorf("POST disturbed URL/secret/enabled: %q %q %v", s.WebhookUrl, s.WebhookSecret, s.WebhookEnabled)
	}
	if !s.WebhookEvents.Usage || s.WebhookEvents.Quota {
		t.Errorf("stored flags = %+v, want usage true, quota false", s.WebhookEvents)
	}
	if s.WebhookEvents.MaskingEnabled() {
		t.Errorf("stored maskCredentials = on, want the operator's off")
	}
}
