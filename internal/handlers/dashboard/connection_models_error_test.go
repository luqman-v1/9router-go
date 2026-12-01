package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestConnectionModelsErrorClassification(t *testing.T) {
	tests := []struct {
		name           string
		probeErr       error
		expectedStatus int
		expectedSubstr string
	}{
		{
			name:           "Timeout error returns 504 Gateway Timeout",
			probeErr:       osTimeoutError{},
			expectedStatus: http.StatusGatewayTimeout,
			expectedSubstr: "Request timeout",
		},
		{
			name:           "DeadlineExceeded returns 504 Gateway Timeout",
			probeErr:       context.DeadlineExceeded,
			expectedStatus: http.StatusGatewayTimeout,
			expectedSubstr: "Request timeout",
		},
		{
			name:           "Connection refused returns 502 Bad Gateway",
			probeErr:       syscall.ECONNREFUSED,
			expectedStatus: http.StatusBadGateway,
			expectedSubstr: "Connection refused",
		},
		{
			name:           "DNS error returns 502 Bad Gateway",
			probeErr:       &net.DNSError{Err: "no such host", Name: "example.com"},
			expectedStatus: http.StatusBadGateway,
			expectedSubstr: "DNS lookup failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			origProbe := validateProbeDo
			defer func() { validateProbeDo = origProbe }()

			validateProbeDo = func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
				return 0, nil, tt.probeErr
			}

			repo, cleanup := setupTestDB(t)
			defer cleanup()

			connID := "conn-test"
			if _, err := repo.RawDB().Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
				(?, 'antigravity', 'oauth', 'AG', 1, 1, '{"accessToken":"tok"}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, connID); err != nil {
				t.Fatalf("failed to seed connection: %v", err)
			}

			h := NewDashboardHandler(repo)
			r := chi.NewRouter()
			r.Get("/api/providers/{id}/models", h.HandleGetConnectionModels)

			req := httptest.NewRequest(http.MethodGet, "/api/providers/"+connID+"/models", nil)
			rec := httptest.NewRecorder()

			r.ServeHTTP(rec, req)

			if rec.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d (body: %s)", tt.expectedStatus, rec.Code, rec.Body.String())
			}
			if bodyStr := rec.Body.String(); !contains(bodyStr, tt.expectedSubstr) {
				t.Errorf("expected body to contain %q, got %q", tt.expectedSubstr, bodyStr)
			}
		})
	}
}

// An upstream provider rejecting a connection's credential is not the
// dashboard's session expiry, but it was mirrored as HTTP 401 and the SPA's API
// client navigates to the login screen on any 401 — the operator was thrown off
// the provider page to the endpoint tab by an expired Google token. The
// endpoint must answer a gateway error and keep the upstream status in the
// body; every other status is still mirrored unchanged.
func TestConnectionModels_ProviderRejectionIsNotSessionError(t *testing.T) {
	tests := []struct {
		name           string
		data           string
		probeStatus    int
		wantCode       int
		wantBodySubstr string
	}{
		{
			name:           "upstream 401 becomes 502 and keeps the status in the body",
			data:           `{"accessToken":"ya29.expired"}`,
			probeStatus:    http.StatusUnauthorized,
			wantCode:       http.StatusBadGateway,
			wantBodySubstr: "failed to fetch models: 401",
		},
		{
			name:           "missing token guard is not a session error either",
			data:           `{}`,
			wantCode:       http.StatusBadGateway,
			wantBodySubstr: "no valid token found",
		},
		{
			name:           "other upstream statuses mirror unchanged",
			data:           `{"accessToken":"ya29.expired"}`,
			probeStatus:    http.StatusTooManyRequests,
			wantCode:       http.StatusTooManyRequests,
			wantBodySubstr: "failed to fetch models: 429",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, cleanup := setupTestDB(t)
			defer cleanup()

			connID := "conn-status-" + strings.NewReplacer(" ", "-", ",", "", "(", "", ")", "").Replace(tt.name)
			if _, err := repo.RawDB().Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
				(?, 'antigravity', 'oauth', 'AG', 1, 1, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, connID, tt.data); err != nil {
				t.Fatalf("failed to seed connection: %v", err)
			}

			origProbe := validateProbeDo
			defer func() { validateProbeDo = origProbe }()
			validateProbeDo = func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
				return tt.probeStatus, []byte(`{"error":{}}`), nil
			}

			h := NewDashboardHandler(repo)
			r := chi.NewRouter()
			r.Get("/api/providers/{id}/models", h.HandleGetConnectionModels)

			req := httptest.NewRequest(http.MethodGet, "/api/providers/"+connID+"/models", nil)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code == http.StatusUnauthorized {
				t.Fatalf("401 makes the SPA log the operator out; got %d (%s)", rec.Code, rec.Body.String())
			}
			if rec.Code != tt.wantCode {
				t.Errorf("expected status %d, got %d (body: %s)", tt.wantCode, rec.Code, rec.Body.String())
			}
			if bodyStr := rec.Body.String(); !contains(bodyStr, tt.wantBodySubstr) {
				t.Errorf("expected body to contain %q, got %q", tt.wantBodySubstr, bodyStr)
			}
		})
	}
}

type osTimeoutError struct{}

func (osTimeoutError) Error() string   { return "i/o timeout" }
func (osTimeoutError) Timeout() bool   { return true }
func (osTimeoutError) Temporary() bool { return true }

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 || searchSubstr(s, substr))
}

func searchSubstr(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestConnectionModels_Nous(t *testing.T) {
	origProbe := validateProbeDo
	defer func() { validateProbeDo = origProbe }()

	validateProbeDo = func(_ context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		if rawURL != "https://inference-api.nousresearch.com/v1/models" {
			t.Errorf("expected URL https://inference-api.nousresearch.com/v1/models, got %s", rawURL)
		}
		resp := `{"data":[{"id":"poolside/laguna-s-2.1:free","name":"Laguna S","context_length":262144,"architecture":{"output_modalities":["text"]}},{"id":"vendor/embedding","architecture":{"output_modalities":["embeddings"]}}]}`
		return http.StatusOK, []byte(resp), nil
	}

	repo, cleanup := setupTestDB(t)
	defer cleanup()

	connID := "conn-nous-1"
	if err := repo.CreateProviderConnectionFull(context.Background(), connID, "nous", "apikey", "Nous Test", nil, `{"apiKey":"test-key"}`); err != nil {
		t.Fatalf("failed to create connection: %v", err)
	}

	h := &DashboardHandler{Repo: repo}
	r := chi.NewRouter()
	r.Get("/api/providers/{id}/models", h.HandleGetConnectionModels)

	req := httptest.NewRequest(http.MethodGet, "/api/providers/"+connID+"/models", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Provider     string `json:"provider"`
		ConnectionID string `json:"connectionId"`
		Models       []struct {
			ID              string `json:"id"`
			UpstreamModelID string `json:"upstreamModelId"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if out.Provider != "nous" || out.ConnectionID != connID {
		t.Errorf("unexpected provider/connectionId: %+v", out)
	}
	if len(out.Models) != 1 {
		t.Fatalf("expected 1 model (embeddings filtered), got %d: %+v", len(out.Models), out.Models)
	}
	if out.Models[0].ID != "nous/poolside/laguna-s-2.1:free" {
		t.Errorf("expected routed ID nous/poolside/laguna-s-2.1:free, got %q", out.Models[0].ID)
	}
	if out.Models[0].UpstreamModelID != "poolside/laguna-s-2.1:free" {
		t.Errorf("expected upstreamModelId poolside/laguna-s-2.1:free, got %q", out.Models[0].UpstreamModelID)
	}
}
