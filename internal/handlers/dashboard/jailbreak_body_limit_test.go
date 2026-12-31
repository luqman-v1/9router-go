package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJailbreakWriteEndpointsRejectOversizeBodiesClearly(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	r := setupTestRouter(repo)

	cases := []struct {
		name   string
		method string
		path   string
		limit  int
	}{
		{"put default", http.MethodPut, "/api/jailbreak", maxJailbreakBodyBytes},
		{"put preset", http.MethodPut, "/api/jailbreak/presets", maxJailbreakBodyBytes},
		{"put excludes", http.MethodPut, "/api/jailbreak/excludes", maxJailbreakBodyBytes},
		{"preview", http.MethodPost, "/api/jailbreak/preview", maxJailbreakBodyBytes},
		{"duplicate", http.MethodPost, "/api/jailbreak/presets/missing/duplicate", 4 * 1024},
		{"reorder", http.MethodPut, "/api/jailbreak/presets/order", 16 * 1024},
		{"delete model", http.MethodDelete, "/api/jailbreak/models", 4 * 1024},
		{"put model", http.MethodPut, "/api/jailbreak/models", 4 * 1024},
		{"put key model", http.MethodPut, "/api/jailbreak/keys/model", 4 * 1024},
		{"delete key model", http.MethodDelete, "/api/jailbreak/keys/model", 4 * 1024},
		{"import", http.MethodPost, "/api/jailbreak/import", 4 * 1024},
		{"sync sources", http.MethodPut, "/api/jailbreak/sync/sources", 64 * 1024},
		{"github token", http.MethodPut, "/api/jailbreak/github/token", 8 * 1024},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := bytes.Repeat([]byte("x"), tc.limit+1)
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "exceeds") {
				t.Errorf("error body = %q, want clear size-limit message", rec.Body.String())
			}
		})
	}
}
