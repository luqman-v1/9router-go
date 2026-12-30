package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

func spamRankingFixture(t *testing.T) (*DashboardHandler, func()) {
	t.Helper()
	repo, cleanup := setupTestDB(t)
	if err := db.EnsureCoreSchema(repo.RawDB()); err != nil {
		cleanup()
		t.Fatalf("core schema: %v", err)
	}
	now := time.Now().UTC()
	for _, s := range []db.SpamRequestInsert{
		{Ts: now.Add(-time.Hour).UnixMicro(), ClientIP: "203.0.113.10", Country: "US", MaskedKey: "sk-abc…1234", Status: "success", StatusCode: 200},
		{Ts: now.Add(-2 * time.Hour).UnixMicro(), ClientIP: "203.0.113.10", Country: "US", MaskedKey: "sk-abc…1234", Status: "error", StatusCode: 429},
		{Ts: now.Add(-48 * time.Hour).UnixMicro(), ClientIP: "198.51.100.9", Country: "", MaskedKey: "", Status: "success", StatusCode: 200},
	} {
		if err := repo.InsertSpamRequest(s); err != nil {
			cleanup()
			t.Fatalf("seed capture row: %v", err)
		}
	}
	if _, err := repo.BlockIP("203.0.113.10", "US", "spamming", "dashboard"); err != nil {
		cleanup()
		t.Fatalf("seed blocklist: %v", err)
	}
	return NewDashboardHandler(repo), cleanup
}

func TestHandleGetSpamRankingPayload(t *testing.T) {
	h, cleanup := spamRankingFixture(t)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/spam-ranking?period=7d&limit=50", nil)
	rec := httptest.NewRecorder()
	h.HandleGetSpamRanking(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/spam-ranking got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	var body struct {
		Period string `json:"period"`
		ByIP   []struct {
			Rank     int      `json:"rank"`
			IP       string   `json:"ip"`
			Country  string   `json:"country"`
			Flag     string   `json:"flag"`
			Requests int64    `json:"requests"`
			Errors   int64    `json:"errors"`
			Rate429  int64    `json:"rate429"`
			Keys     []string `json:"keys"`
			LastSeen string   `json:"lastSeen"`
		} `json:"byIp"`
		ByKey []struct {
			APIKey string `json:"apiKeyMasked"`
		} `json:"byKey"`
		Totals struct {
			Requests  int64 `json:"requests"`
			UniqueIPs int64 `json:"uniqueIps"`
		} `json:"totals"`
		Recent []struct {
			Timestamp  string `json:"timestamp"`
			ClientIP   string `json:"clientIp"`
			Country    string `json:"country"`
			Flag       string `json:"flag"`
			APIKey     string `json:"apiKeyMasked"`
			Status     string `json:"status"`
			StatusCode int    `json:"statusCode"`
		} `json:"recent"`
		Blocked []db.BlockedIPEntry `json:"blocked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if body.Period != "7d" {
		t.Errorf("period = %q, want 7d", body.Period)
	}
	if len(body.ByIP) != 2 || body.ByIP[0].IP != "203.0.113.10" {
		t.Fatalf("ranking wrong: %+v", body.ByIP)
	}
	top := body.ByIP[0]
	if top.Rank != 1 || top.Requests != 2 || top.Errors != 1 || top.Rate429 != 1 {
		t.Errorf("top row wrong: %+v", top)
	}
	// Country flag: the capture carried US, the response carries the flag.
	if top.Country != "US" || top.Flag == "" {
		t.Errorf("country/flag wrong: %q %q", top.Country, top.Flag)
	}
	// The 48h row lands in the 7d window with the unknown-country placeholder.
	last := body.ByIP[1]
	if last.IP != "198.51.100.9" || last.Country != "unknown" || last.Flag != "" {
		t.Errorf("unknown-country row wrong: %+v", last)
	}
	// Masked keys only: no row may carry a key-looking full value.
	for _, k := range body.ByKey {
		if k.APIKey == "" {
			t.Errorf("byKey lost the no-key placeholder")
		}
	}
	for _, row := range body.Recent {
		if row.APIKey == "" || row.APIKey == "local-no-key" && row.ClientIP != "198.51.100.9" {
			t.Errorf("recent row key wrong: %+v", row)
		}
		if !strings.Contains(row.APIKey, "…") && row.APIKey != "local-no-key" {
			t.Errorf("recent row carries an unmasked key: %q", row.APIKey)
		}
	}
	if len(body.Recent) != 3 {
		t.Errorf("recent log length = %d, want 3", len(body.Recent))
	}
	if len(body.Blocked) != 1 || body.Blocked[0].IP != "203.0.113.10" {
		t.Errorf("blocked list wrong: %+v", body.Blocked)
	}
	if body.Totals.Requests != 3 || body.Totals.UniqueIPs != 2 {
		t.Errorf("totals wrong: %+v", body.Totals)
	}
}

func TestHandleGetSpamRankingDefaults(t *testing.T) {
	h, cleanup := spamRankingFixture(t)
	defer cleanup()

	// No params: period defaults to 7d, and a nonsense period is forgiven.
	req := httptest.NewRequest(http.MethodGet, "/api/spam-ranking", nil)
	rec := httptest.NewRecorder()
	h.HandleGetSpamRanking(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("no-params call got %d", rec.Code)
	}
	var body struct {
		Period string `json:"period"`
		ByIP   []struct {
			IP string `json:"ip"`
		} `json:"byIp"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Period != "7d" {
		t.Errorf("default period = %q, want 7d", body.Period)
	}
	// 7d excludes the 48h row? No: it includes it. Assert the window shape.
	if len(body.ByIP) != 2 {
		t.Errorf("7d ranking wrong: %+v", body.ByIP)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/spam-ranking?period=nonsense&limit=99999", nil)
	rec = httptest.NewRecorder()
	h.HandleGetSpamRanking(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("nonsense-params call got %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Period != "7d" {
		t.Errorf("nonsense period should read as 7d, got %q", body.Period)
	}
}
