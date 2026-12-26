package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/models"
)

func TestFetchProviderUsage_OpenCodeGoDispatchesAndMapsUsage(t *testing.T) {
	var requests []http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Header.Clone())
		if r.URL.Path != "/inference/go/v1/usage" {
			t.Errorf("path = %q, want /inference/go/v1/usage", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"usage":{"rolling":{"status":"ok","percent":12.5,"resetsAt":"2026-12-25T05:00:00Z"},"weekly":{"status":"ok","percent":"40","resetsAt":"2026-12-28T00:00:00Z"},"monthly":{"status":"ok","percent":7,"resetsAt":"2027-01-01T00:00:00Z"}}}`))
	}))
	t.Cleanup(server.Close)
	oldURL := openCodeGoUsageURL
	openCodeGoUsageURL = server.URL + "/inference/go/v1/usage"
	t.Cleanup(func() { openCodeGoUsageURL = oldURL })

	result, handled := fetchProviderUsage(context.Background(), "opencode-go", map[string]any{"apiKey": "sk-go"})
	if !handled {
		t.Fatal("opencode-go usage was not handled")
	}
	if result.plan != "OpenCode Go" || len(result.quotas) != 3 {
		t.Fatalf("result = %+v, want OpenCode Go with three quotas", result)
	}
	rolling, ok := result.quotas["Rolling"].(map[string]any)
	if !ok || rolling["used"] != 12.5 || rolling["remaining"] != 87.5 || rolling["resetAt"] != "2026-12-25T05:00:00Z" {
		t.Errorf("rolling quota = %#v", result.quotas["Rolling"])
	}
	weekly, ok := result.quotas["Weekly"].(map[string]any)
	if !ok || weekly["used"] != 40.0 || weekly["remaining"] != 60.0 {
		t.Errorf("weekly quota = %#v", result.quotas["Weekly"])
	}
	if len(requests) != 1 || requests[0].Get("Authorization") != "Bearer sk-go" {
		t.Fatalf("request headers = %#v, want one bearer request", requests)
	}
}

func TestFetchProviderUsage_OpenCodeGoUsesOAuthToken(t *testing.T) {
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"usage":{"rolling":{"status":"ok","percent":1,"resetsAt":"2026-12-25T05:00:00Z"}}}`))
	}))
	t.Cleanup(server.Close)
	oldURL := openCodeGoUsageURL
	openCodeGoUsageURL = server.URL
	t.Cleanup(func() { openCodeGoUsageURL = oldURL })

	result, handled := fetchProviderUsage(context.Background(), "opencode-go", map[string]any{"accessToken": "oauth-go"})
	if !handled || result.plan != "OpenCode Go" || authorization != "Bearer oauth-go" {
		t.Fatalf("handled = %t, authorization = %q, result = %+v", handled, authorization, result)
	}
}

func TestFetchProviderUsage_OpenCodeGoPrefersAPIKeyOverOAuthToken(t *testing.T) {
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"usage":{"rolling":{"status":"ok","percent":1,"resetsAt":"2026-12-25T05:00:00Z"}}}`))
	}))
	t.Cleanup(server.Close)
	oldURL := openCodeGoUsageURL
	openCodeGoUsageURL = server.URL
	t.Cleanup(func() { openCodeGoUsageURL = oldURL })

	fetchProviderUsage(context.Background(), "opencode-go", map[string]any{"apiKey": "sk-go", "accessToken": "oauth-go"})
	if authorization != "Bearer sk-go" {
		t.Errorf("Authorization = %q, want API key before OAuth token", authorization)
	}
}

func TestFetchProviderUsage_OpenCodeGoSendsOnlyKeyAuth(t *testing.T) {
	var got http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{"usage":{"rolling":{"status":"ok","percent":1,"resetsAt":"2026-12-25T05:00:00Z"}}}`))
	}))
	t.Cleanup(server.Close)
	oldURL := openCodeGoUsageURL
	openCodeGoUsageURL = server.URL
	t.Cleanup(func() { openCodeGoUsageURL = oldURL })

	fetchProviderUsage(context.Background(), "opencode-go", map[string]any{"apiKey": "sk-one"})
	if got.Get("Authorization") != "Bearer sk-one" || got.Get("Accept") != "application/json" {
		t.Errorf("headers = %#v; want Bearer auth and JSON accept", got)
	}
	if got.Get("x-opencode-client") != "" || got.Get("x-opencode-session") != "" {
		t.Errorf("request added unsupported OpenCode client/session identity: %#v", got)
	}
}

func TestFetchProviderUsage_OpenCodeGoReportsSubscriptionRequired(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"type":"EntitlementError"}}`))
	}))
	t.Cleanup(server.Close)
	oldURL := openCodeGoUsageURL
	openCodeGoUsageURL = server.URL
	t.Cleanup(func() { openCodeGoUsageURL = oldURL })

	result, handled := fetchProviderUsage(context.Background(), "opencode-go", map[string]any{"apiKey": "sk-no-plan"})
	if !handled || result.plan != "OpenCode Go" || !strings.Contains(result.message, "OpenCode Go subscription required") {
		t.Fatalf("handled = %t, result = %+v", handled, result)
	}
}

func TestFetchProviderUsage_OpenCodeGoReportsErrors(t *testing.T) {
	tests := []struct {
		name string
		code int
		body string
		want string
	}{
		{"unauthorized", http.StatusUnauthorized, `{}`, "OpenCode Go authentication failed"},
		{"non-entitlement forbidden", http.StatusForbidden, `{"error":{"type":"Nope"}}`, "OpenCode Go access forbidden"},
		{"upstream error", http.StatusBadGateway, `{}`, "OpenCode Go usage API error (502)"},
		{"missing usage", http.StatusOK, `{"ok":true}`, "OpenCode Go usage response did not contain quota data"},
		{"no usable windows", http.StatusOK, `{"usage":{"rolling":{}}}`, "OpenCode Go usage response did not contain valid quota data"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.code)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(server.Close)
			oldURL := openCodeGoUsageURL
			openCodeGoUsageURL = server.URL
			t.Cleanup(func() { openCodeGoUsageURL = oldURL })

			result, handled := fetchProviderUsage(context.Background(), "opencode-go", map[string]any{"apiKey": "sk-go"})
			if !handled || !strings.Contains(result.message, tt.want) {
				t.Fatalf("handled = %t, result = %+v; want message containing %q", handled, result, tt.want)
			}
		})
	}
}

func TestFetchProviderUsage_OpenCodeGoWithoutCredentialDoesNotCallUpstream(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
	}))
	t.Cleanup(server.Close)
	oldURL := openCodeGoUsageURL
	openCodeGoUsageURL = server.URL
	t.Cleanup(func() { openCodeGoUsageURL = oldURL })

	result, handled := fetchProviderUsage(context.Background(), "opencode-go", map[string]any{})
	if !handled || calls != 0 || result.message == "" || len(result.quotas) != 0 {
		t.Fatalf("handled = %t, calls = %d, result = %+v", handled, calls, result)
	}
}

func TestOpenCodeGoIsUsageEligible(t *testing.T) {
	for _, conn := range []*models.ProviderConnection{
		{Provider: "opencode-go", AuthType: "apikey"},
		{Provider: "opencode-go", AuthType: "oauth"},
	} {
		if !isUsageEligibleConnection(conn) {
			t.Errorf("connection %+v is not usage eligible", conn)
		}
	}
}

func TestHandleGetConnectionUsage_OpenCodeGoUsesOfficialResponse(t *testing.T) {
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		if r.URL.Path != "/inference/go/v1/usage" {
			t.Errorf("usage path = %q, want /inference/go/v1/usage", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"usage":{"rolling":{"status":"ok","percent":12.5,"resetsAt":"2026-12-25T05:00:00Z"},"weekly":{"status":"ok","percent":"40","resetsAt":"2026-12-28T00:00:00Z"},"monthly":{"status":"ok","percent":7,"resetsAt":"2027-01-01T00:00:00Z"}}}`))
	}))
	t.Cleanup(server.Close)
	oldURL := openCodeGoUsageURL
	openCodeGoUsageURL = server.URL + "/inference/go/v1/usage"
	t.Cleanup(func() { openCodeGoUsageURL = oldURL })

	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-opencode-go", "opencode-go", "apikey", "OpenCode Go", nil, `{"apiKey":"sk-go"}`); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	rec := httptest.NewRecorder()
	setupTestRouter(repo).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/conn-opencode-go", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/usage = %d: %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Plan   string                    `json:"plan"`
		Quotas map[string]map[string]any `json:"quotas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode usage response: %v", err)
	}
	if response.Plan != "OpenCode Go" || len(response.Quotas) != 3 {
		t.Fatalf("response = %+v", response)
	}
	if authorization != "Bearer sk-go" {
		t.Errorf("authorization = %q, want Bearer sk-go", authorization)
	}
}
