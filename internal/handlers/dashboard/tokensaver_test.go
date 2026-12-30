package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"
)

func TestDashboard_HandleTestRTK(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	body := []byte(`{"text":"diff --git a/foo.go b/foo.go\n--- a/foo.go\n+++ b/foo.go\n@@ -1 +1 @@\n-old\n+new"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/tokensaver/rtk/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleTestRTK(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got: %d (%s)", rec.Code, rec.Body.String())
	}

	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if cat, _ := res["detectedCategory"].(string); cat != "git" {
		t.Errorf("expected detectedCategory = 'git', got: %v", cat)
	}
	if _, ok := res["originalTokens"]; !ok {
		t.Errorf("expected originalTokens in response")
	}
	if _, ok := res["compressedTokens"]; !ok {
		t.Errorf("expected compressedTokens in response")
	}
}

func TestDashboard_HandleGetRTKFilters(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	req := httptest.NewRequest(http.MethodGet, "/api/tokensaver/rtk/filters", nil)
	rec := httptest.NewRecorder()

	h.HandleGetRTKFilters(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got: %d (%s)", rec.Code, rec.Body.String())
	}

	var res struct {
		Filters []struct {
			ID       string `json:"id"`
			Label    string `json:"label"`
			Category string `json:"category"`
			Enabled  bool   `json:"enabled"`
		} `json:"filters"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(res.Filters) != 69 {
		t.Fatalf("expected 69 filters (60 merged RTK filters + the build-go, build-cpp, build-ninja, test-coverage, kubectl-logs and hexdump filters from the earlier series PRs + the devserver-requests and npm-ls filters from later PRs + the docker-compose filter this PR adds), got: %d", len(res.Filters))
	}
	// The ping filter is pinned by id so its presence in the operator-facing
	// catalog is asserted, not just the count. The build filters and the
	// ts-test filters ride the same dispatch, so pin one of each too.
	found := map[string]bool{}
	for _, f := range res.Filters {
		found[f.ID] = true
	}
	for _, id := range []string{"ping", "build-go", "build-cpp", "build-ninja", "test-coverage", "kubectl-logs", "hexdump"} {
		if !found[id] {
			t.Errorf("%s filter missing from the RTK filter catalog", id)
		}
	}
}

func TestDashboard_HandleTestCaveman_PromptPreview(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	// Mode preview / empty text
	body := []byte(`{"level":"full","language":"id"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/tokensaver/caveman/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleTestCaveman(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got: %d (%s)", rec.Code, rec.Body.String())
	}

	var res TestCavemanResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if !strings.Contains(res.Text, "manusia purba") {
		t.Errorf("expected Indonesian caveman prompt, got: %s", res.Text)
	}
}

func TestDashboard_HandleTestCaveman_InputCompression(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)

	body := []byte(`{"text":"Hello, can you please help me to fix the database bug? Thank you!"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/tokensaver/caveman/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleTestCaveman(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got: %d (%s)", rec.Code, rec.Body.String())
	}

	var res TestCavemanResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if !strings.Contains(res.Text, "fix the database bug?") {
		t.Errorf("expected compressed substance, got: %s", res.Text)
	}
	if res.OriginalTokens <= res.CompressedTokens {
		t.Errorf("expected originalTokens (%d) > compressedTokens (%d)", res.OriginalTokens, res.CompressedTokens)
	}
	if res.SavedPct <= 0 {
		t.Errorf("expected savedPct > 0, got: %f", res.SavedPct)
	}
}
