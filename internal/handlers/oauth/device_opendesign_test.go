package oauth

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// withOpenDesignServer points the OpenDesign flow at an httptest server and
// restores the vendor base afterwards.
func withOpenDesignServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	orig := openDesignAPIBase
	openDesignAPIBase = srv.URL
	t.Cleanup(func() {
		openDesignAPIBase = orig
		srv.Close()
	})
	return srv
}

func openDesignStartHandler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != openDesignUserAgent {
			t.Errorf("User-Agent = %q, want %q", got, openDesignUserAgent)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		body, _ := readAllString(r)
		if !strings.Contains(body, `"cliVersion":"9router"`) || !strings.Contains(body, `"profile":"prod"`) || !strings.Contains(body, `"host":`) {
			t.Errorf("start body missing the documented fields: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"deviceId":"dev-1","deviceSecret":"secret-1","activationUrl":"https://open-design.ai/activate","userCode":"ABCD-1234","expiresAt":"` + time.Now().Add(10*time.Minute).UTC().Format(time.RFC3339) + `","pollIntervalSeconds":3}`))
	}
}

func readAllString(r *http.Request) (string, error) {
	out, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	return string(out), err
}

func TestOpenDesignStart_mapsDeviceAuthorization(t *testing.T) {
	withOpenDesignServer(t, openDesignStartHandler(t))
	out, err := openDesignStart(t.Context())
	if err != nil {
		t.Fatalf("openDesignStart: %v", err)
	}
	if out["device_code"] != "dev-1" {
		t.Errorf("device_code = %v, want dev-1", out["device_code"])
	}
	if out["user_code"] != "ABCD-1234" {
		t.Errorf("user_code = %v, want ABCD-1234", out["user_code"])
	}
	if out["verification_uri"] != "https://open-design.ai/activate" {
		t.Errorf("verification_uri = %v", out["verification_uri"])
	}
	if out["verification_uri_complete"] != "https://open-design.ai/activate" {
		t.Errorf("verification_uri_complete = %v", out["verification_uri_complete"])
	}
	if out["interval"] != 3 {
		t.Errorf("interval = %v, want 3", out["interval"])
	}
	expires, _ := out["expires_in"].(int)
	if expires < 540 || expires > 600 {
		t.Errorf("expires_in = %v, want ~600 from expiresAt", expires)
	}
	session, _ := out["session"].(map[string]any)
	if session["deviceSecret"] != "secret-1" {
		t.Errorf("session.deviceSecret = %v, want secret-1", session["deviceSecret"])
	}
}

func TestOpenDesignStart_rejectsIncompleteResponse(t *testing.T) {
	withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"deviceId":"dev-1","activationUrl":"https://open-design.ai/activate"}`))
	})
	if _, err := openDesignStart(t.Context()); err == nil {
		t.Fatal("expected an error when deviceSecret is missing")
	}
}

func TestOpenDesignStart_surfacesHTTPError(t *testing.T) {
	withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"device authorization disabled"}}`))
	})
	_, err := openDesignStart(t.Context())
	if err == nil {
		t.Fatal("expected an error on HTTP 500")
	}
	if !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "device authorization disabled") {
		t.Errorf("error = %v, want the status and the vendor detail", err)
	}
}

func TestOpenDesignRuntimeKey_fallbacks(t *testing.T) {
	for _, key := range []string{"runtimeKey", "apiKey", "api_key", "access_token", "accessToken"} {
		t.Run(key, func(t *testing.T) {
			if got := openDesignRuntimeKey(map[string]any{key: "sk-amr-test"}); got != "sk-amr-test" {
				t.Errorf("openDesignRuntimeKey(%s) = %q, want sk-amr-test", key, got)
			}
		})
	}
	t.Run("none", func(t *testing.T) {
		if got := openDesignRuntimeKey(map[string]any{"other": "x"}); got != "" {
			t.Errorf("openDesignRuntimeKey = %q, want empty", got)
		}
	})
}

func TestOpenDesignPoll_pendingThenAuthorized(t *testing.T) {
	calls := 0
	withOpenDesignServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != openDesignUserAgent {
			t.Errorf("User-Agent = %q, want %q", got, openDesignUserAgent)
		}
		body, _ := readAllString(r)
		if strings.HasSuffix(r.URL.Path, "/token") && !strings.Contains(body, `"deviceSecret":"secret-1"`) {
			t.Errorf("poll body missing deviceSecret: %s", body)
		}
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			_, _ = w.Write([]byte(`{"status":"authorization_pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"authorized","runtimeKey":"sk-amr-rt","controlKey":"vela_ctrl_ck","user":{"email":"dev@example.com"}}`))
	})
	// First poll answers authorization_pending; the caller keeps polling
	// until the user approves in the browser.
	var tokens deviceTokens
	var err error
	for i := 0; i < 3; i++ {
		tokens, err = openDesignPoll(t.Context(), map[string]any{"deviceSecret": "secret-1"}, "dev-1")
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "authorization_pending") {
			t.Fatalf("openDesignPoll: %v", err)
		}
	}
	if err != nil {
		t.Fatalf("openDesignPoll: %v", err)
	}
	if tokens.access != "sk-amr-rt" {
		t.Errorf("access = %q, want sk-amr-rt", tokens.access)
	}
	if tokens.extra["controlKey"] != "vela_ctrl_ck" {
		t.Errorf("controlKey = %v, want vela_ctrl_ck", tokens.extra["controlKey"])
	}
	if tokens.extra["authMethod"] != "device" {
		t.Errorf("authMethod = %v, want device", tokens.extra["authMethod"])
	}
	if tokens.email != "dev@example.com" {
		t.Errorf("email = %q, want dev@example.com", tokens.email)
	}
}

func TestOpenDesignPoll_missingSecret(t *testing.T) {
	withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the token endpoint must not be called without a device secret")
	})
	_, err := openDesignPoll(t.Context(), map[string]any{}, "dev-1")
	if err == nil || !strings.Contains(err.Error(), "missing_device_secret") {
		t.Fatalf("err = %v, want missing_device_secret", err)
	}
}

// Every name the vendor's own clients use for the runtime key must complete
// the sign-in (upstream runtimeKeyOf accepts all five).
func TestOpenDesignPoll_runtimeKeyFallbacks(t *testing.T) {
	for _, key := range []string{"runtimeKey", "apiKey", "api_key", "access_token", "accessToken"} {
		t.Run(key, func(t *testing.T) {
			withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"status":"authorized","` + key + `":"sk-amr-` + key + `"}`))
			})
			tokens, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
			if err != nil {
				t.Fatalf("openDesignPoll: %v", err)
			}
			if tokens.access != "sk-amr-"+key {
				t.Errorf("access = %q, want sk-amr-%s", tokens.access, key)
			}
		})
	}
}

func TestOpenDesignPoll_terminalStates(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"status":"expired"}`, "expired_token"},
		{`{"status":"canceled"}`, "expired_token"},
		{`{"status":"cancelled"}`, "expired_token"},
		{`{"status":"denied"}`, "access_denied"},
		{`{"status":"rejected"}`, "access_denied"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
		})
	}
}

// A 401/404/410 without a body state still ends the flow (upstream maps those
// statuses onto expired_token).
func TestOpenDesignPoll_terminalStatuses(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			})
			_, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
			if err == nil || !strings.Contains(err.Error(), "expired_token") {
				t.Fatalf("status %d: err = %v, want expired_token", status, err)
			}
		})
	}
}

// A control key with no runtime key cannot serve a single request, so the
// sign-in fails instead of polling until timeout.
func TestOpenDesignPoll_controlKeyWithoutRuntimeKey(t *testing.T) {
	withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"authorized","controlKey":"vela_ctrl_ck"}`))
	})
	_, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
	if err == nil || !strings.Contains(err.Error(), "no_runtime_key") {
		t.Fatalf("err = %v, want no_runtime_key", err)
	}
}

// 502/503/504/520-524 are retried in place, three attempts with 500ms × n
// backoff (upstream requestJson); the vendor host is one-shot, so a burst
// must not kill a sign-in the user already approved.
func TestOpenDesignPoll_transientRetried(t *testing.T) {
	for _, status := range []int{502, 503, 504, 520, 521, 522, 523, 524} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				if calls < 3 {
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"status":"error"}`))
					return
				}
				_, _ = w.Write([]byte(`{"status":"authorized","runtimeKey":"sk-amr-rt"}`))
			})
			start := time.Now()
			tokens, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("openDesignPoll: %v", err)
			}
			if tokens.access != "sk-amr-rt" {
				t.Errorf("access = %q, want the retried grant's runtime key", tokens.access)
			}
			if calls != 3 {
				t.Errorf("attempts = %d, want 3", calls)
			}
			if elapsed < 1400*time.Millisecond {
				t.Errorf("elapsed = %v, want the 500ms×n backoff (>=1.4s)", elapsed)
			}
		})
	}
}

// A transient status on every attempt still reads as pending rather than a
// fatal error: the caller keeps polling.
func TestOpenDesignPoll_transientExhaustedStaysPending(t *testing.T) {
	calls := 0
	withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
	if err == nil || !strings.Contains(err.Error(), "authorization_pending") {
		t.Fatalf("err = %v, want authorization_pending", err)
	}
	if calls != 3 {
		t.Errorf("attempts = %d, want 3", calls)
	}
}

// A network failure mid-poll reads as authorization_pending, not a fatal
// error: the user may already have approved in the browser.
func TestOpenDesignPoll_networkFailureStaysPending(t *testing.T) {
	srv := withOpenDesignServer(t, func(w http.ResponseWriter, _ *http.Request) {})
	srv.Close() // nothing is listening at the base any more
	start := time.Now()
	_, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "authorization_pending") {
		t.Fatalf("err = %v, want authorization_pending", err)
	}
	if elapsed < 1400*time.Millisecond {
		t.Errorf("elapsed = %v, want the 3 attempts with backoff", elapsed)
	}
}

// The workspace pin: /workspaces/current wins, the list route backs it up,
// several workspaces are refused rather than guessed (the usage reader keeps
// the same rule), and no workspace is not an error.
func TestOpenDesignPoll_workspaceResolution(t *testing.T) {
	t.Run("current", func(t *testing.T) {
		withOpenDesignServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/token") {
				_, _ = w.Write([]byte(`{"status":"authorized","runtimeKey":"sk-amr-rt","controlKey":"vela_ctrl_ck"}`))
				return
			}
			if !strings.HasSuffix(r.URL.Path, "/workspaces/current") {
				t.Errorf("unexpected path %s: /workspaces must not be read when current answers", r.URL.Path)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer vela_ctrl_ck" {
				t.Errorf("Authorization = %q", got)
			}
			_, _ = w.Write([]byte(`{"activeWorkspaceId":"ws-current"}`))
		})
		tokens, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
		if err != nil {
			t.Fatalf("openDesignPoll: %v", err)
		}
		if tokens.extra["opendesignWorkspaceId"] != "ws-current" {
			t.Errorf("opendesignWorkspaceId = %v, want ws-current", tokens.extra["opendesignWorkspaceId"])
		}
	})
	t.Run("single_list", func(t *testing.T) {
		withOpenDesignServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/token") {
				_, _ = w.Write([]byte(`{"status":"authorized","runtimeKey":"sk-amr-rt","controlKey":"vela_ctrl_ck"}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"workspaceId":"ws-only"}]}`))
		})
		tokens, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
		if err != nil {
			t.Fatalf("openDesignPoll: %v", err)
		}
		if tokens.extra["opendesignWorkspaceId"] != "ws-only" {
			t.Errorf("opendesignWorkspaceId = %v, want ws-only", tokens.extra["opendesignWorkspaceId"])
		}
	})
	t.Run("multiple_refused", func(t *testing.T) {
		withOpenDesignServer(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/token") {
				_, _ = w.Write([]byte(`{"status":"authorized","runtimeKey":"sk-amr-rt","controlKey":"vela_ctrl_ck"}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"workspaceId":"ws-a"},{"workspaceId":"ws-b"}]}`))
		})
		tokens, err := openDesignPoll(t.Context(), map[string]any{"deviceSecret": "s"}, "dev-1")
		if err != nil {
			t.Fatalf("openDesignPoll: %v", err)
		}
		if _, pinned := tokens.extra["opendesignWorkspaceId"]; pinned {
			t.Errorf("a key seeing two workspaces must not be pinned: %v", tokens.extra["opendesignWorkspaceId"])
		}
	})
}

// End-to-end through the device handler: the poll saves the connection with
// the runtime key as the credential and the control key sealed in
// providerSpecificData, which is where the usage reader reads it.
func TestHandleDevicePoll_openDesignSavesControlKey(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	calls := 0
	withOpenDesignServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != openDesignUserAgent {
			t.Errorf("User-Agent = %q, want %q", got, openDesignUserAgent)
		}
		calls++
		switch {
		case strings.HasSuffix(r.URL.Path, "/cli/device-authorizations"):
			_, _ = w.Write([]byte(`{"deviceId":"dev-1","deviceSecret":"secret-1","activationUrl":"https://open-design.ai/activate","userCode":"ABCD-1234","pollIntervalSeconds":2}`))
		case strings.HasSuffix(r.URL.Path, "/token"):
			_, _ = w.Write([]byte(`{"status":"authorized","runtimeKey":"sk-amr-rt","controlKey":"vela_ctrl_ck","user":{"email":"dev@example.com"}}`))
		default:
			_, _ = w.Write([]byte(`{"activeWorkspaceId":"ws-current"}`))
		}
	})
	handler := NewOAuthHandler(repo)

	start := httptest.NewRequest("POST", "/api/oauth/device/start",
		strings.NewReader(`{"provider":"opendesign"}`))
	startRec := httptest.NewRecorder()
	handler.HandleDeviceStart(startRec, start)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", startRec.Code, startRec.Body.String())
	}
	var started struct {
		DeviceCode string `json:"device_code"`
		Session    struct {
			DeviceSecret string `json:"deviceSecret"`
		} `json:"session"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &started); err != nil {
		t.Fatalf("parse start: %v", err)
	}
	if started.DeviceCode == "" || started.Session.DeviceSecret == "" {
		t.Fatalf("start response missing device credentials: %s", startRec.Body.String())
	}

	pollBody := `{"provider":"opendesign","device_code":"` + started.DeviceCode + `","session":{"deviceSecret":"` + started.Session.DeviceSecret + `"}}`
	poll := httptest.NewRequest("POST", "/api/oauth/device/poll", strings.NewReader(pollBody))
	pollRec := httptest.NewRecorder()
	handler.HandleDevicePoll(pollRec, poll)
	if !strings.Contains(pollRec.Body.String(), `"status":"authorized"`) {
		t.Fatalf("poll: %s", pollRec.Body.String())
	}

	var data struct {
		APIKey               string         `json:"apiKey"`
		AccessToken          string         `json:"accessToken"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
	}
	row := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE provider='opendesign'`)
	var raw string
	if err := row.Scan(&raw); err != nil {
		t.Fatalf("read connection: %v", err)
	}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatalf("parse connection data: %v", err)
	}
	if data.APIKey != "sk-amr-rt" || data.AccessToken != "sk-amr-rt" {
		t.Errorf("credential = %q/%q, want the runtime key twice", data.APIKey, data.AccessToken)
	}
	if data.ProviderSpecificData["controlKey"] != "vela_ctrl_ck" {
		t.Errorf("psd controlKey = %v, want vela_ctrl_ck", data.ProviderSpecificData["controlKey"])
	}
	if data.ProviderSpecificData["authMethod"] != "device" {
		t.Errorf("psd authMethod = %v, want device", data.ProviderSpecificData["authMethod"])
	}
	if data.ProviderSpecificData["opendesignWorkspaceId"] != "ws-current" {
		t.Errorf("psd opendesignWorkspaceId = %v, want ws-current", data.ProviderSpecificData["opendesignWorkspaceId"])
	}
}

func TestDeviceSupportedOpenDesign(t *testing.T) {
	if !deviceSupported("opendesign") {
		t.Error("deviceSupported(\"opendesign\") = false, want true")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/oauth/device/start", strings.NewReader(`{"provider":"opendesign"}`))
	NewOAuthHandler(nil).HandleDeviceStart(rec, req)
	if rec.Code == http.StatusBadRequest {
		t.Errorf("opendesign must be accepted by the device start gate: %s", rec.Body.String())
	}
}
