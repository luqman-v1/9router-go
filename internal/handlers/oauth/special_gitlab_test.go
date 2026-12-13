package oauth

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHandleGitlabPAT_RejectsInvalidBaseURL(t *testing.T) {
	h := NewOAuthHandler(nil)
	cases := []struct {
		name    string
		baseURL string
	}{
		{name: "missing_scheme", baseURL: "://invalid"},
		{name: "control_char_in_host", baseURL: "http://bad\x7fhost"},
		{name: "file_scheme", baseURL: "file:///etc/passwd"},
		{name: "empty_host", baseURL: "https://"},
		{name: "ftp_scheme", baseURL: "ftp://gitlab.example"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]string{
				"token":   "glpat-test",
				"baseUrl": tc.baseURL,
			})
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/oauth/gitlab/pat", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.HandleGitlabPAT(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "invalid GitLab baseUrl") {
				t.Fatalf("body = %q, want substring %q", rec.Body.String(), "invalid GitLab baseUrl")
			}
		})
	}
}

func TestHandleGitlabPAT_AllowsValidSelfHostedBaseURL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/api/v4/user" {
			t.Errorf("path = %q, want /api/v4/user", r.URL.Path)
		}
		if r.Header.Get("Private-Token") != "glpat-test" {
			t.Errorf("Private-Token = %q, want glpat-test", r.Header.Get("Private-Token"))
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"401 Unauthorized"}`))
	}))
	defer srv.Close()

	payload, err := json.Marshal(map[string]string{
		"token":   "glpat-test",
		"baseUrl": srv.URL + "/",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/gitlab/pat", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	NewOAuthHandler(nil).HandleGitlabPAT(rec, req)

	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401: %s", rec.Code, rec.Body.String())
	}
}
