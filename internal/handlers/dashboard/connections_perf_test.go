package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListConnectionQuotaEligibility(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	for _, row := range []struct{ id, provider, data string }{
		{"supported", "kimi", `{}`},
		{"unsupported", "tokenharbor", `{}`},
		{"headers", "tokenharbor", `{"providerSpecificData":{"quotaHeaders":{"limit":"x-limit"}}}`},
	} {
		if err := repo.CreateProviderConnectionFull(t.Context(), row.id, row.provider, "apikey", row.id, nil, row.data); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	NewDashboardHandler(repo).HandleGetConnections(rec, httptest.NewRequest(http.MethodGet, "/api/connections", nil))
	var rows []struct {
		ID       string `json:"id"`
		Eligible *bool  `json:"usageEligible"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 3 {
		t.Fatalf("unexpected list: %d, %v", len(rows), err)
	}
	for _, row := range rows {
		if row.Eligible == nil || *row.Eligible != (row.ID != "unsupported") {
			t.Errorf("wrong quota eligibility for %s", row.ID)
		}
	}
}

func TestStatusOnlyConnectionWrite(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.CreateProviderConnectionFull(t.Context(), "fixture", "tokenharbor", "apikey", "Fixture", nil, `{"apiKey":"synthetic","testStatus":"unknown"}`); err != nil {
		t.Fatal(err)
	}
	router := setupTestRouter(repo)
	for _, tc := range []struct {
		id    string
		value string
		code  int
	}{{"missing", "false", 404}, {"fixture", "false", 200}, {"fixture", "false", 200}, {"fixture", "true", 200}} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/connections/"+tc.id, strings.NewReader(`{"isActive":`+tc.value+`}`)))
		if rec.Code != tc.code {
			t.Fatalf("%s update: got %d want %d", tc.id, rec.Code, tc.code)
		}
		if rec.Code != http.StatusOK {
			continue
		}
		row, err := repo.GetProviderConnectionByID(tc.id)
		if err != nil || row == nil || (row.IsActive == 1) != (tc.value == "true") || !strings.Contains(row.Data, "synthetic") {
			t.Fatalf("unexpected status or credential change; err=%v", err)
		}
	}
}
