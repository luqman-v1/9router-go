package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Operator hooks (issue #2715) are URLs the gateway dials around every
// dispatch, so a malformed entry is refused at the boundary: a hook saved
// without a URL could only ever fail its dial, and a hook whose timeout is a
// string would silently read as the default while the settings page showed
// what was typed.

func TestValidateHookSettingsAcceptsWellFormedLists(t *testing.T) {
	updates := map[string]any{
		"preCallHooks":  []any{map[string]any{"url": "http://h1.local/check", "timeoutMs": float64(2500), "blocking": true}},
		"postCallHooks": []any{map[string]any{"url": "http://h2.local/observe"}},
	}
	if err := validateHookSettings(updates); err != nil {
		t.Fatalf("well-formed hook lists rejected: %v", err)
	}
}

func TestValidateHookSettingsIgnoresAbsentKeys(t *testing.T) {
	updates := map[string]any{"rtkEnabled": true}
	if err := validateHookSettings(updates); err != nil {
		t.Fatalf("an update without hook keys was rejected: %v", err)
	}
}

func TestValidateHookSettingsRefusesBadShapes(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
		wantErr string
	}{
		{
			name:    "non-array list",
			payload: map[string]any{"preCallHooks": "http://h.local"},
			wantErr: "preCallHooks must be an array",
		},
		{
			name:    "entry without url",
			payload: map[string]any{"preCallHooks": []any{map[string]any{"timeoutMs": float64(500)}}},
			wantErr: "url is required",
		},
		{
			name:    "entry is not an object",
			payload: map[string]any{"postCallHooks": []any{"http://h.local"}},
			wantErr: "must be an object",
		},
		{
			name:    "timeout is a string",
			payload: map[string]any{"preCallHooks": []any{map[string]any{"url": "http://h.local", "timeoutMs": "500"}}},
			wantErr: "timeoutMs must be a number",
		},
		{
			name:    "blocking is a string",
			payload: map[string]any{"preCallHooks": []any{map[string]any{"url": "http://h.local", "blocking": "yes"}}},
			wantErr: "blocking must be a boolean",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateHookSettings(tc.payload)
			if err == nil {
				t.Fatalf("malformed hook payload accepted: %v", tc.payload)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to name %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestSettingsEndpointPersistsHooks drives the real handler, so the contract
// the dashboard depends on is pinned end to end: PUT stores both hook lists
// and GET returns them.
func TestSettingsEndpointPersistsHooks(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	body := `{"preCallHooks":[{"url":"http://h1.local/check","timeoutMs":2500,"blocking":true}],"postCallHooks":[{"url":"http://h2.local/observe"}]}`
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	get := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	grec := httptest.NewRecorder()
	router.ServeHTTP(grec, get)
	if grec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings status = %d, want 200", grec.Code)
	}
	for _, want := range []string{`"preCallHooks"`, `"url":"http://h1.local/check"`, `"timeoutMs":2500`, `"blocking":true`, `"postCallHooks"`} {
		if !strings.Contains(grec.Body.String(), want) {
			t.Errorf("GET response missing %s; body: %s", want, grec.Body.String())
		}
	}
}

// A malformed write is refused before anything is stored.
func TestSettingsEndpointRefusesMalformedHook(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	body := `{"preCallHooks":[{"timeoutMs":500}]}`
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}
