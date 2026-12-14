package oauth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

func TestRefreshAutoclawRoundTrip(t *testing.T) {
	// Point the refresher at a fake upstream so no real credential or network
	// is needed.
	oldBase := autoclawBaseURL
	defer func() { autoclawBaseURL = oldBase }()

	var gotPath, gotAuth, gotSourceID, gotDeviceID, gotRefreshToken string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var in map[string]string
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotSourceID = in["source_id"]
		gotDeviceID = in["device_id"]
		gotRefreshToken = in["refresh_token"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"at-2","refresh_token":"rt-2"}}`))
	}))
	defer srv.Close()
	autoclawBaseURL = srv.URL

	result, err := refreshAutoclaw(t.Context(), &Params{
		RefreshToken: "rt-1",
		AccessToken:  "at-1",
		ProviderSpecificData: map[string]string{
			"device_id": "did-1",
		},
	})
	if err != nil {
		t.Fatalf("refreshAutoclaw: %v", err)
	}
	if result.AccessToken != "at-2" {
		t.Errorf("AccessToken = %q, want %q", result.AccessToken, "at-2")
	}
	if result.RefreshToken != "rt-2" {
		t.Errorf("RefreshToken = %q, want %q", result.RefreshToken, "rt-2")
	}
	if gotPath != "/userapi/v1/refresh" {
		t.Errorf("path = %q, want %q", gotPath, "/userapi/v1/refresh")
	}
	if gotSourceID != "autoclaw" {
		t.Errorf("source_id = %q, want %q", gotSourceID, "autoclaw")
	}
	if gotDeviceID != "did-1" {
		t.Errorf("device_id = %q, want %q", gotDeviceID, "did-1")
	}
	if gotRefreshToken != "rt-1" {
		t.Errorf("refresh_token = %q, want %q", gotRefreshToken, "rt-1")
	}
	if gotAuth != "Bearer at-1" {
		t.Errorf("authorization = %q, want %q", gotAuth, "Bearer at-1")
	}
}

// Regression: stored connections key the device id as "deviceId" (camelCase,
// written at login) while the executor passes "device_id" explicitly. The
// background/usage refreshers read the stored blob, so reading only
// "device_id" sent an empty device_id upstream and the vendor answered
// code 400001 ("request data problem"), leaving idle accounts dead while
// chat — which reads the apiKey triple — kept working.
func TestRefreshAutoclawAcceptsCamelCaseDeviceID(t *testing.T) {
	oldBase := autoclawBaseURL
	defer func() { autoclawBaseURL = oldBase }()

	var gotDeviceID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotDeviceID = in["device_id"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"at-2","refresh_token":"rt-2"}}`))
	}))
	defer srv.Close()
	autoclawBaseURL = srv.URL

	// Stored-blob shape: camelCase key only.
	result, err := refreshAutoclaw(t.Context(), &Params{
		RefreshToken:         "rt-1",
		ProviderSpecificData: map[string]string{"deviceId": "did-camel"},
	})
	if err != nil {
		t.Fatalf("refreshAutoclaw: %v", err)
	}
	if result == nil || result.AccessToken != "at-2" {
		t.Fatalf("result = %+v, want access at-2", result)
	}
	if gotDeviceID != "did-camel" {
		t.Errorf("device_id = %q, want %q (camelCase deviceId must be honoured)", gotDeviceID, "did-camel")
	}

	// snake_case still wins when both are present (executor path).
	result, err = refreshAutoclaw(t.Context(), &Params{
		RefreshToken:         "rt-1",
		ProviderSpecificData: map[string]string{"device_id": "did-snake", "deviceId": "did-camel"},
	})
	if err != nil {
		t.Fatalf("refreshAutoclaw (snake precedence): %v", err)
	}
	if result == nil {
		t.Fatal("result = nil, want token")
	}
	if gotDeviceID != "did-snake" {
		t.Errorf("device_id = %q, want %q (snake_case must win)", gotDeviceID, "did-snake")
	}
}

func TestRefreshAutoclawRejectsEmptyRefreshToken(t *testing.T) {
	_, err := refreshAutoclaw(t.Context(), &Params{})
	if err == nil {
		t.Fatal("expected error for empty refresh_token")
	}
	if !strings.Contains(err.Error(), "refresh_token is required") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRefreshAutoclawAgentFallback(t *testing.T) {
	oldBase := autoclawBaseURL
	defer func() { autoclawBaseURL = oldBase }()

	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == autoclawRefreshPath {
			_, _ = w.Write([]byte(`{"code":400002}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"at-agent","refresh_token":"rt-agent"}}`))
	}))
	defer srv.Close()
	autoclawBaseURL = srv.URL

	result, err := refreshAutoclaw(t.Context(), &Params{
		RefreshToken: "rt-1",
		ProviderSpecificData: map[string]string{
			"device_id": "did-1",
		},
	})
	if err != nil {
		t.Fatalf("refreshAutoclaw: %v", err)
	}
	if len(paths) != 2 || paths[0] != autoclawRefreshPath || paths[1] != autoclawAgentRefreshPath {
		t.Fatalf("refresh paths = %v, want primary then agent fallback", paths)
	}
	if result.AccessToken != "at-agent" || result.RefreshToken != "rt-agent" {
		t.Errorf("tokens = %q/%q, want at-agent/rt-agent", result.AccessToken, result.RefreshToken)
	}
}

func TestRefreshAutoclawRequiresRotatedRefreshToken(t *testing.T) {
	oldBase := autoclawBaseURL
	defer func() { autoclawBaseURL = oldBase }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"at-2"}}`))
	}))
	defer srv.Close()
	autoclawBaseURL = srv.URL

	if _, err := refreshAutoclaw(t.Context(), &Params{RefreshToken: "rt-1"}); err == nil {
		t.Fatal("expected error when the upstream omits the rotated refresh token")
	}
}

func TestRefreshAutoclawSendsSigningHeaders(t *testing.T) {
	oldBase := autoclawBaseURL
	defer func() { autoclawBaseURL = oldBase }()

	var gotSign, gotAppID, gotVersion, gotTS string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSign = r.Header.Get("X-Auth-Sign")
		gotAppID = r.Header.Get("X-Auth-Appid")
		gotVersion = r.Header.Get("X-Version")
		gotTS = r.Header.Get("X-Auth-TimeStamp")
		_, _ = w.Write([]byte(`{"code":0,"data":{"access_token":"at-2","refresh_token":"rt-2"}}`))
	}))
	defer srv.Close()
	autoclawBaseURL = srv.URL

	if _, err := refreshAutoclaw(t.Context(), &Params{RefreshToken: "rt-1"}); err != nil {
		t.Fatalf("refreshAutoclaw: %v", err)
	}
	if gotAppID != autoclawAppID {
		t.Errorf("X-Auth-Appid = %q, want %q", gotAppID, autoclawAppID)
	}
	if gotVersion != autoclawClientVer {
		t.Errorf("X-Version = %q, want %q", gotVersion, autoclawClientVer)
	}
	if gotSign != autoclawSign(gotTS) {
		t.Errorf("X-Auth-Sign = %q, want signature over ts %q", gotSign, gotTS)
	}
}

func TestRefreshAutoclawErrorsWhenAgentFallbackRepeats400002(t *testing.T) {
	oldBase := autoclawBaseURL
	defer func() { autoclawBaseURL = oldBase }()

	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":400002}`))
	}))
	defer srv.Close()
	autoclawBaseURL = srv.URL

	res, err := refreshAutoclaw(t.Context(), &Params{RefreshToken: "rt-1"})
	if err == nil {
		t.Fatalf("expected non-nil error when both primary and fallback return code 400002; got res=%+v, err=nil", res)
	}
	if res != nil {
		t.Fatalf("expected nil result on error, got %+v", res)
	}
	if len(paths) != 2 || paths[0] != autoclawRefreshPath || paths[1] != autoclawAgentRefreshPath {
		t.Fatalf("refresh paths = %v, want primary then agent fallback", paths)
	}
}

func TestRefreshAutoclawSurfacesNon2xxAsOAuthRefreshError(t *testing.T) {
	oldBase := autoclawBaseURL
	defer func() { autoclawBaseURL = oldBase }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer srv.Close()
	autoclawBaseURL = srv.URL

	res, err := refreshAutoclaw(t.Context(), &Params{RefreshToken: "rt-1"})
	if err == nil {
		t.Fatalf("expected error on 401 status, got res=%+v", res)
	}
	var refreshErr *providers.OAuthRefreshError
	if !errors.As(err, &refreshErr) {
		t.Fatalf("expected *providers.OAuthRefreshError, got %T: %v", err, err)
	}
	if refreshErr.Status != http.StatusUnauthorized {
		t.Fatalf("OAuthRefreshError.Status = %d, want %d", refreshErr.Status, http.StatusUnauthorized)
	}
}
