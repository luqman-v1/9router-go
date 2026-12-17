package oauth

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// withOpencodeConsoleServer points the Console flow at an httptest server and
// restores the vendor base afterwards.
func withOpencodeConsoleServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	orig := opencodeConsoleAPIBase
	opencodeConsoleAPIBase = srv.URL
	t.Cleanup(func() {
		opencodeConsoleAPIBase = orig
		srv.Close()
	})
	return srv
}

func TestOpencodeConsoleStart_mapsDeviceGrant(t *testing.T) {
	withOpencodeConsoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != opencodeConsoleUserAgent {
			t.Errorf("User-Agent = %q, want %q", got, opencodeConsoleUserAgent)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		// The request is JSON, not form-encoded, and asks for the org scope.
		if !strings.Contains(string(body), `"client_id":"opencode-cli"`) {
			t.Errorf("start body missing client_id: %s", body)
		}
		if !strings.Contains(string(body), `"supports_org_scope":true`) {
			t.Errorf("start body missing supports_org_scope: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"device_code":"oc-device-1","user_code":"WXYZ-1234","verification_uri":"https://opencode.ai/console/device","verification_uri_complete":"https://opencode.ai/console/device?code=WXYZ-1234","expires_in":900,"interval":3}`))
	})
	out, err := opencodeConsoleStart(t.Context())
	if err != nil {
		t.Fatalf("opencodeConsoleStart: %v", err)
	}
	if out["device_code"] != "oc-device-1" {
		t.Errorf("device_code = %v, want oc-device-1", out["device_code"])
	}
	if out["user_code"] != "WXYZ-1234" {
		t.Errorf("user_code = %v, want WXYZ-1234", out["user_code"])
	}
	if out["verification_uri"] != "https://opencode.ai/console/device" {
		t.Errorf("verification_uri = %v", out["verification_uri"])
	}
	if out["verification_uri_complete"] != "https://opencode.ai/console/device?code=WXYZ-1234" {
		t.Errorf("verification_uri_complete = %v", out["verification_uri_complete"])
	}
	if out["expires_in"] != 900 {
		t.Errorf("expires_in = %v, want 900", out["expires_in"])
	}
	if out["interval"] != 3 {
		t.Errorf("interval = %v, want 3", out["interval"])
	}
	session, _ := out["session"].(map[string]any)
	if session == nil {
		t.Error("session must be present (the modal echoes it on every poll)")
	}
}

// The Console answers a relative verification path; the modal renders
// whatever comes back, so a relative value is resolved against the server.
func TestOpencodeConsoleStart_resolvesRelativeVerificationURI(t *testing.T) {
	withOpencodeConsoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"device_code":"oc-device-1","user_code":"WXYZ-1234","verification_uri":"/console/device","verification_uri_complete":"/console/device?user_code=WXYZ-1234","interval":5,"expires_in":600}`))
	})
	out, err := opencodeConsoleStart(t.Context())
	if err != nil {
		t.Fatalf("opencodeConsoleStart: %v", err)
	}
	want := opencodeConsoleAPIBase + "/console/device"
	if out["verification_uri"] != want {
		t.Errorf("verification_uri = %v, want %s", out["verification_uri"], want)
	}
	if out["verification_uri_complete"] != want+"?user_code=WXYZ-1234" {
		t.Errorf("verification_uri_complete = %v", out["verification_uri_complete"])
	}
}

// Missing fields are an error rather than a modal stuck on an empty code.
func TestOpencodeConsoleStart_rejectsIncompleteResponse(t *testing.T) {
	for _, body := range []string{
		`{"user_code":"WXYZ-1234","verification_uri":"https://opencode.ai/console/device"}`,
		`{"device_code":"oc-device-1","verification_uri":"https://opencode.ai/console/device"}`,
		`{"device_code":"oc-device-1","user_code":"WXYZ-1234"}`,
	} {
		withOpencodeConsoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		})
		if _, err := opencodeConsoleStart(t.Context()); err == nil {
			t.Errorf("expected an error for body %s", body)
		}
	}
}

func TestOpencodeConsoleStart_surfacesHTTPError(t *testing.T) {
	withOpencodeConsoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"device authorization disabled"}}`))
	})
	_, err := opencodeConsoleStart(t.Context())
	if err == nil {
		t.Fatal("expected an error on HTTP 500")
	}
	if !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "device authorization disabled") {
		t.Errorf("error = %v, want the status and the Console detail", err)
	}
}

// Full state machine through the two device endpoints: pending while the user
// is in the browser, then the token pair plus the member and org reads that
// label the connection.
func TestOpencodeConsolePoll_pendingThenAuthorized(t *testing.T) {
	calls := 0
	withOpencodeConsoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != opencodeConsoleUserAgent {
			t.Errorf("User-Agent = %q, want %q", got, opencodeConsoleUserAgent)
		}
		calls++
		switch r.URL.Path {
		case "/auth/device/code":
			_, _ = w.Write([]byte(`{"device_code":"oc-device-1","user_code":"WXYZ-1234","verification_uri":"/console/device","interval":5,"expires_in":600}`))
		case "/auth/device/token":
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if !strings.Contains(string(body), `"grant_type":"urn:ietf:params:oauth:grant-type:device_code"`) {
				t.Errorf("poll body missing the device grant: %s", body)
			}
			if !strings.Contains(string(body), `"device_code":"oc-device-1"`) {
				t.Errorf("poll body missing the device code: %s", body)
			}
			if !strings.Contains(string(body), `"client_id":"opencode-cli"`) {
				t.Errorf("poll body missing the client id: %s", body)
			}
			w.Header().Set("Content-Type", "application/json")
			if calls == 2 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"oc-access-1","refresh_token":"oc-refresh-1","expires_in":3600}`))
		case "/api/user":
			if got := r.Header.Get("Authorization"); got != "Bearer oc-access-1" {
				t.Errorf("Authorization = %q", got)
			}
			_, _ = w.Write([]byte(`{"id":"user-9","email":"dev@example.com"}`))
		case "/api/orgs":
			_, _ = w.Write([]byte(`[{"id":"org-1","name":"Zeta"},{"id":"org-2","name":"Alpha"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})

	started, err := opencodeConsoleStart(t.Context())
	if err != nil {
		t.Fatalf("opencodeConsoleStart: %v", err)
	}

	// First poll answers authorization_pending; the caller keeps polling
	// until the user approves in the browser.
	var tokens deviceTokens
	for i := 0; i < 3; i++ {
		tokens, err = opencodeConsolePoll(t.Context(), started["device_code"].(string))
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "authorization_pending") {
			t.Fatalf("opencodeConsolePoll: %v", err)
		}
	}
	if err != nil {
		t.Fatalf("opencodeConsolePoll: %v", err)
	}
	if tokens.access != "oc-access-1" {
		t.Errorf("access = %q, want oc-access-1", tokens.access)
	}
	if tokens.refresh != "oc-refresh-1" {
		t.Errorf("refresh = %q, want oc-refresh-1", tokens.refresh)
	}
	if tokens.expiresIn != 3600 {
		t.Errorf("expiresIn = %d, want 3600", tokens.expiresIn)
	}
	if tokens.email != "dev@example.com" {
		t.Errorf("email = %q, want dev@example.com", tokens.email)
	}
	if tokens.extra["authMethod"] != "oauth" {
		t.Errorf("authMethod = %v, want oauth", tokens.extra["authMethod"])
	}
	if tokens.extra["accountId"] != "user-9" {
		t.Errorf("accountId = %v, want user-9", tokens.extra["accountId"])
	}
	// No org_id in the token answer: the first org by name (Alpha) wins.
	if tokens.extra["orgId"] != "org-2" || tokens.extra["orgName"] != "Alpha" {
		t.Errorf("org = %v/%v, want org-2/Alpha", tokens.extra["orgId"], tokens.extra["orgName"])
	}
}

// The token answer's org_id pins the workspace even when it is not the first
// by name (upstream pollToken).
func TestOpencodeConsolePoll_orgIDFromTokenAnswer(t *testing.T) {
	withOpencodeConsoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/device/token":
			_, _ = w.Write([]byte(`{"access_token":"oc-access-1","refresh_token":"oc-refresh-1","org_id":"org-9"}`))
		case "/api/user":
			_, _ = w.Write([]byte(`{"id":"user-9","email":"dev@example.com"}`))
		case "/api/orgs":
			_, _ = w.Write([]byte(`[{"id":"org-1","name":"Alpha"},{"id":"org-9","name":"Zeta"}]`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	tokens, err := opencodeConsolePoll(t.Context(), "oc-device-1")
	if err != nil {
		t.Fatalf("opencodeConsolePoll: %v", err)
	}
	if tokens.extra["orgId"] != "org-9" || tokens.extra["orgName"] != "Zeta" {
		t.Errorf("org = %v/%v, want the token answer's org-9/Zeta", tokens.extra["orgId"], tokens.extra["orgName"])
	}
}

// The orgs route is also read when it answers an {"orgs":[…]} envelope.
func TestOpencodeConsolePoll_orgsEnvelope(t *testing.T) {
	withOpencodeConsoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/device/token":
			_, _ = w.Write([]byte(`{"access_token":"oc-access-1"}`))
		case "/api/user":
			_, _ = w.Write([]byte(`{"id":"user-9","email":"dev@example.com"}`))
		case "/api/orgs":
			_, _ = w.Write([]byte(`{"orgs":[{"id":"org-1","name":"Alpha"}]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	tokens, err := opencodeConsolePoll(t.Context(), "oc-device-1")
	if err != nil {
		t.Fatalf("opencodeConsolePoll: %v", err)
	}
	if tokens.extra["orgId"] != "org-1" {
		t.Errorf("orgId = %v, want org-1 from the envelope", tokens.extra["orgId"])
	}
}

// A member read that fails must not discard an otherwise valid sign-in
// (upstream pollToken's comment).
func TestOpencodeConsolePoll_memberFailureKeepsGrant(t *testing.T) {
	withOpencodeConsoleServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"oc-access-1","refresh_token":"oc-refresh-1"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	tokens, err := opencodeConsolePoll(t.Context(), "oc-device-1")
	if err != nil {
		t.Fatalf("opencodeConsolePoll: %v", err)
	}
	if tokens.access != "oc-access-1" {
		t.Errorf("access = %q, want the grant kept", tokens.access)
	}
	if tokens.email != "" || tokens.extra["accountId"] != nil {
		t.Errorf("identity must stay empty when the member read fails: %v %v", tokens.email, tokens.extra["accountId"])
	}
	if _, pinned := tokens.extra["orgId"]; pinned {
		t.Error("no org may be pinned when the orgs read fails")
	}
}

// The grant states that end the sign-in: the modal stops on these instead of
// polling until the code expires.
func TestOpencodeConsolePoll_terminalStates(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"error":"expired_token"}`, "expired_token"},
		{`{"error":"access_denied"}`, "access_denied"},
		{`{"error":"invalid_grant"}`, "invalid_grant"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			withOpencodeConsoleServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := opencodeConsolePoll(t.Context(), "oc-device-1")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
		})
	}
}

// A transport failure mid-poll reads as authorization_pending, not a fatal
// error: the user may already have approved in the browser.
func TestOpencodeConsolePoll_networkFailureStaysPending(t *testing.T) {
	srv := withOpencodeConsoleServer(t, func(w http.ResponseWriter, _ *http.Request) {})
	srv.Close() // nothing is listening at the base any more
	_, err := opencodeConsolePoll(t.Context(), "oc-device-1")
	if err == nil || !strings.Contains(err.Error(), "authorization_pending") {
		t.Fatalf("err = %v, want authorization_pending", err)
	}
}

// End-to-end through the device handlers: start returns the Console grant,
// the approved poll saves the connection with the token pair and the org
// scope, for both lanes that share the one Console account.
func TestHandleDevicePoll_opencodeConsoleSavesConnection(t *testing.T) {
	for _, provider := range []string{"opencode-go", "opencode-zen"} {
		t.Run(provider, func(t *testing.T) {
			database, cleanup := setupTestDB(t)
			defer cleanup()
			repo := db.NewRepo(database)

			withOpencodeConsoleServer(t, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("User-Agent"); got != opencodeConsoleUserAgent {
					t.Errorf("User-Agent = %q, want %q", got, opencodeConsoleUserAgent)
				}
				switch r.URL.Path {
				case "/auth/device/code":
					_, _ = w.Write([]byte(`{"device_code":"oc-device-1","user_code":"WXYZ-1234","verification_uri":"/console/device","interval":5,"expires_in":600}`))
				case "/auth/device/token":
					_, _ = w.Write([]byte(`{"access_token":"oc-access-1","refresh_token":"oc-refresh-1","expires_in":3600}`))
				case "/api/user":
					_, _ = w.Write([]byte(`{"id":"user-9","email":"dev@example.com"}`))
				case "/api/orgs":
					_, _ = w.Write([]byte(`[{"id":"org-1","name":"Alpha"}]`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			})
			handler := NewOAuthHandler(repo)

			start := httptest.NewRequest(http.MethodPost, "/api/oauth/device/start",
				strings.NewReader(`{"provider":"`+provider+`"}`))
			startRec := httptest.NewRecorder()
			handler.HandleDeviceStart(startRec, start)
			if startRec.Code != http.StatusOK {
				t.Fatalf("start: %d %s", startRec.Code, startRec.Body.String())
			}
			var started struct {
				DeviceCode string `json:"device_code"`
				UserCode   string `json:"user_code"`
			}
			if err := json.Unmarshal(startRec.Body.Bytes(), &started); err != nil {
				t.Fatalf("parse start: %v", err)
			}
			if started.DeviceCode == "" || started.UserCode == "" {
				t.Fatalf("start response missing device credentials: %s", startRec.Body.String())
			}

			poll := httptest.NewRequest(http.MethodPost, "/api/oauth/device/poll",
				strings.NewReader(`{"provider":"`+provider+`","device_code":"`+started.DeviceCode+`"}`))
			pollRec := httptest.NewRecorder()
			handler.HandleDevicePoll(pollRec, poll)
			if !strings.Contains(pollRec.Body.String(), `"status":"authorized"`) {
				t.Fatalf("poll: %s", pollRec.Body.String())
			}

			var data struct {
				APIKey               string         `json:"apiKey"`
				AccessToken          string         `json:"accessToken"`
				RefreshToken         string         `json:"refreshToken"`
				ProviderSpecificData map[string]any `json:"providerSpecificData"`
				ExpiresAt            *string        `json:"expiresAt"`
			}
			row := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE provider=?`, provider)
			var raw string
			if err := row.Scan(&raw); err != nil {
				t.Fatalf("read connection: %v", err)
			}
			if err := json.Unmarshal([]byte(raw), &data); err != nil {
				t.Fatalf("parse connection data: %v", err)
			}
			// The Console token is the bearer for both the request path and
			// the usage read; the refresh token keeps the connection alive.
			if data.APIKey != "oc-access-1" || data.AccessToken != "oc-access-1" {
				t.Errorf("credential = %q/%q, want the Console token twice", data.APIKey, data.AccessToken)
			}
			if data.RefreshToken != "oc-refresh-1" {
				t.Errorf("refreshToken = %q, want oc-refresh-1", data.RefreshToken)
			}
			if data.ProviderSpecificData["authMethod"] != "oauth" {
				t.Errorf("psd authMethod = %v, want oauth", data.ProviderSpecificData["authMethod"])
			}
			if data.ProviderSpecificData["orgId"] != "org-1" {
				t.Errorf("psd orgId = %v, want org-1", data.ProviderSpecificData["orgId"])
			}
			if data.ExpiresAt == nil {
				t.Error("expiresAt must be stamped from the token answer")
			}
		})
	}
}
