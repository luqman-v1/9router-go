package handlers

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

// The daily fold carries each provider's error count in its byProvider
// buckets, but nothing rolled them into the response total: every 7d/30d/all
// window reported totalErrors=0 and a success rate rounded toward 100%.
func TestUsageStats_DailyWindowCountsErrors(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	dailyJSON := `{"byProvider": {"openai": {"requests": 5, "errors": 2}}}`
	if _, err := database.Exec(`INSERT INTO usageDaily (dateKey, data) VALUES ('2026-10-14', ?)`, dailyJSON); err != nil {
		t.Fatalf("seed usageDaily: %v", err)
	}

	rec := httptest.NewRecorder()
	HandleUsageStats(repo)(rec, httptest.NewRequest(http.MethodGet, "/api/usage/stats?period=7d", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp UsageStatsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.TotalErrors != 2 {
		t.Errorf("totalErrors = %d, want 2", resp.TotalErrors)
	}
	if resp.TotalRequests != 7 {
		t.Errorf("totalRequests = %d, want 7 (5 successful + 2 errors)", resp.TotalRequests)
	}
}
