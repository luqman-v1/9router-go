package oauth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// ChatGPT (SIWC) refresh against a fake token endpoint (upstream
// decolua/9router 91c02d64, refreshChatgptToken): the issued client id, the
// resource, the earliest_refresh_at gate and the error-code classification.
func TestRefreshChatGptToken(t *testing.T) {
	oldURL := chatgptRefreshTokenURL
	defer func() { chatgptRefreshTokenURL = oldURL }()

	var gotForm map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		gotForm = map[string]string{
			"grant_type":    r.Form.Get("grant_type"),
			"client_id":     r.Form.Get("client_id"),
			"refresh_token": r.Form.Get("refresh_token"),
			"resource":      r.Form.Get("resource"),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-2","refresh_token":"rt-2","expires_in":3600,"scope":"openid chatgpt.tokens.use.direct","earliest_refresh_at":4102444800}`))
	}))
	defer srv.Close()
	chatgptRefreshTokenURL = srv.URL

	result, err := refreshChatGpt(t.Context(), &Params{
		RefreshToken: "rt-1",
		ProviderSpecificData: map[string]string{
			"clientId": "oaiapp_abc123",
		},
	})
	if err != nil {
		t.Fatalf("refreshChatGpt: %v", err)
	}
	if result.AccessToken != "at-2" || result.RefreshToken != "rt-2" || result.ExpiresIn != 3600 {
		t.Errorf("result = %+v", result)
	}
	if gotForm["client_id"] != "oaiapp_abc123" || gotForm["resource"] != chatgptRefreshResource {
		t.Errorf("form = %+v", gotForm)
	}
	// The rotated provider-specific material rides back so the background
	// refresher merges it into the row.
	psd, _ := result.ProviderSpecificData["earliestRefreshAt"].(float64)
	if psd != 4102444800 {
		t.Errorf("earliestRefreshAt = %v, want 4102444800", result.ProviderSpecificData["earliestRefreshAt"])
	}
	if result.ProviderSpecificData["planScopeGranted"] != true {
		t.Errorf("planScopeGranted = %v, want true", result.ProviderSpecificData["planScopeGranted"])
	}
}

// A connection stored without the issued client id cannot refresh: the
// failure is unrecoverable so the row parks instead of retrying forever.
func TestRefreshChatGptToken_requiresIssuedClientID(t *testing.T) {
	_, err := refreshChatGpt(t.Context(), &Params{
		RefreshToken:         "rt-1",
		ProviderSpecificData: map[string]string{"clientId": "app_EMoamEEZ73f0CkXaXp7hrann"},
	})
	if err == nil {
		t.Fatal("a placeholder client id must not refresh")
	}
	var refreshErr *providers.OAuthRefreshError
	if !errors.As(err, &refreshErr) {
		t.Fatalf("error = %v, want an OAuthRefreshError", err)
	}
	if refreshErr.Status != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", refreshErr.Status)
	}
}

// Before the grant's earliest_refresh_at the current token is passed
// through while it still works; once it does not, the refresh reports a
// temporary failure rather than hammering the endpoint.
func TestRefreshChatGptToken_earliestRefreshGate(t *testing.T) {
	oldURL := chatgptRefreshTokenURL
	defer func() { chatgptRefreshTokenURL = oldURL }()
	chatgptRefreshTokenURL = "http://127.0.0.1:0/should-not-be-dialed"

	future := time.Now().Add(time.Hour)
	result, err := refreshChatGpt(t.Context(), &Params{
		RefreshToken: "rt-1",
		AccessToken:  "at-current",
		ExpiresAt:    future,
		ProviderSpecificData: map[string]string{
			"clientId":          "oaiapp_abc123",
			"earliestRefreshAt": "4102444800",
		},
	})
	if err != nil {
		t.Fatalf("gate with a live token: %v", err)
	}
	if result.AccessToken != "at-current" {
		t.Errorf("accessToken = %q, want the current one passed through", result.AccessToken)
	}

	_, err = refreshChatGpt(t.Context(), &Params{
		RefreshToken: "rt-1",
		AccessToken:  "at-expired",
		ExpiresAt:    time.Now().Add(-time.Minute),
		ProviderSpecificData: map[string]string{
			"clientId":          "oaiapp_abc123",
			"earliestRefreshAt": "4102444800",
		},
	})
	if err == nil {
		t.Fatal("an expired token before earliest_refresh_at must fail temporarily")
	}
	if !strings.Contains(err.Error(), "not refreshable") {
		t.Errorf("unexpected error: %v", err)
	}
}

// An unrecoverable OAuth error code keeps its classification so the row
// parks; anything else is a plain status.
func TestRefreshChatGptToken_classifiesErrorCodes(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantUnrecov bool
	}{
		{"invalid_grant", `{"error":"invalid_grant"}`, true},
		{"temporary 503", `{"error":"temporarily_unavailable"}`, false},
		{"non-json", `<html>proxy error</html>`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldURL := chatgptRefreshTokenURL
			defer func() { chatgptRefreshTokenURL = oldURL }()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			chatgptRefreshTokenURL = srv.URL

			_, err := refreshChatGpt(t.Context(), &Params{
				RefreshToken:         "rt-1",
				ProviderSpecificData: map[string]string{"clientId": "oaiapp_abc123"},
			})
			if err == nil {
				t.Fatal("a refused refresh must fail")
			}
			var refreshErr *providers.OAuthRefreshError
			if !errors.As(err, &refreshErr) {
				t.Fatalf("error = %v, want an OAuthRefreshError", err)
			}
			if got := refreshErr.Body == "invalid_grant"; got != tt.wantUnrecov {
				t.Errorf("unrecoverable = %v, want %v (body %q)", got, tt.wantUnrecov, refreshErr.Body)
			}
		})
	}
}

func TestChatGptEarliestRefreshAt_parsesBothSpellings(t *testing.T) {
	epoch, ok := chatgptEarliestRefreshAt("4102444800")
	if !ok || epoch.Unix() != 4102444800 {
		t.Errorf("epoch spelling = %v (ok=%v)", epoch, ok)
	}
	stamp, ok := chatgptEarliestRefreshAt("2100-01-01T00:00:00Z")
	if !ok || stamp.Year() != 2100 {
		t.Errorf("RFC3339 spelling = %v (ok=%v)", stamp, ok)
	}
	if _, ok := chatgptEarliestRefreshAt(""); ok {
		t.Error("an empty value has no gate")
	}
}
