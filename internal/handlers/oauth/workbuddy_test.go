package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// WorkBuddy device flow against a fake gateway: POST state?platform=CLI
// answers {state, authUrl}, and the poll by state answers 11217 while the
// user signs in and the token once they have (upstream decolua/9router
// 91c02d64, src/lib/oauth/providers/workbuddy.js).
func TestWorkBuddyDeviceFlow(t *testing.T) {
	oldStateURL, oldTokenURL := workbuddyStateURLEndpoint, workbuddyTokenURLEndpoint
	defer func() {
		workbuddyStateURLEndpoint, workbuddyTokenURLEndpoint = oldStateURL, oldTokenURL
	}()

	var gotStatePlatform, gotTokenState, gotIDE string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/state"):
			gotStatePlatform = r.URL.Query().Get("platform")
			gotIDE = r.Header.Get("X-IDE-Type")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"state":"st-1","authUrl":"https://www.workbuddy.ai/auth/xyz"}}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token"):
			gotTokenState = r.URL.Query().Get("state")
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("state") == "st-pending" {
				_, _ = w.Write([]byte(`{"code":11217,"msg":"pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at-1","refreshToken":"rt-1"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	workbuddyStateURLEndpoint = srv.URL + "/v2/plugin/auth/state"
	workbuddyTokenURLEndpoint = srv.URL + "/v2/plugin/auth/token"

	out, err := workbuddyStart(t.Context())
	if err != nil {
		t.Fatalf("workbuddyStart: %v", err)
	}
	if out["device_code"] != "st-1" {
		t.Errorf("device_code = %v, want st-1", out["device_code"])
	}
	if out["verification_uri"] != "https://www.workbuddy.ai/auth/xyz" {
		t.Errorf("verification_uri = %v", out["verification_uri"])
	}
	if gotStatePlatform != "CLI" {
		t.Errorf("state platform = %q, want CLI", gotStatePlatform)
	}
	if gotIDE != "WorkBuddy" {
		t.Errorf("X-IDE-Type = %q, want WorkBuddy", gotIDE)
	}

	tokens, err := workbuddyPoll(t.Context(), "st-1")
	if err != nil {
		t.Fatalf("workbuddyPoll: %v", err)
	}
	if tokens.access != "at-1" || tokens.refresh != "rt-1" {
		t.Errorf("tokens = %+v", tokens)
	}
	if gotTokenState != "st-1" {
		t.Errorf("poll state = %q, want st-1", gotTokenState)
	}
	// The endpoint omits expiresIn; the long-lived default applies rather
	// than a short window that would force a refresh loop.
	if tokens.expiresIn != workbuddyDefaultExpiresIn {
		t.Errorf("expiresIn = %d, want the %d default", tokens.expiresIn, workbuddyDefaultExpiresIn)
	}

	if _, err := workbuddyPoll(t.Context(), "st-pending"); err == nil || !strings.Contains(err.Error(), "authorization_pending") {
		t.Errorf("pending poll error = %v, want authorization_pending", err)
	}
}
