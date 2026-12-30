package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/autoclawcheckin"
	"9router/proxy/internal/proxy/oauth"
)

func writeAutoClawJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func autoClawCardJSON(claimStatus string, claimed, claimable float64) map[string]any {
	return map[string]any{
		"code": 0,
		"data": map[string]any{
			"biz_date":               "2026-12-13",
			"card_visible":           true,
			"claim_status":           claimStatus,
			"total_claimable_amount": claimable,
			"claimed_amount":         claimed,
			"daily":                  map[string]any{"amount": float64(200)},
		},
	}
}

// withAutoClawCheckinUpstream points the identity gateway at a fake and
// restores it after the test.
func withAutoClawCheckinUpstream(t *testing.T, srv *httptest.Server) {
	t.Helper()
	prev := autoclawUsageOrigin
	autoclawUsageOrigin = srv.URL
	t.Cleanup(func() { autoclawUsageOrigin = prev })
}

func autoClawTestAccount() autoclawcheckin.Account {
	return autoclawcheckin.Account{
		Provider: "autoclaw", ID: "c1", Name: "backupheva@gmail.com",
		Token: "Bearer tok-test", DeviceID: "dev-1", AppKey: "key-1",
	}
}

func TestAutoClawCheckinClaimsUnclaimedCard(t *testing.T) {
	var userInfo, cardReads, claims int
	var sawSign, sawDevice string
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/v1/user-info", func(w http.ResponseWriter, r *http.Request) {
		userInfo++
		sawSign = r.Header.Get("X-Auth-Sign")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sawDevice, _ = body["device_id"].(string)
		writeAutoClawJSON(w, map[string]any{"code": 0, "data": map[string]any{}})
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/card", func(w http.ResponseWriter, r *http.Request) {
		cardReads++
		if r.Header.Get("X-Request-ID") == "" {
			t.Error("card read missing X-Request-ID")
		}
		if cardReads == 1 {
			writeAutoClawJSON(w, autoClawCardJSON("unclaimed", 0, 200))
			return
		}
		writeAutoClawJSON(w, autoClawCardJSON("claimed", 200, 0))
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/claim", func(w http.ResponseWriter, r *http.Request) {
		claims++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if id, _ := body["client_request_id"].(string); id == "" {
			t.Error("claim missing client_request_id")
		}
		writeAutoClawJSON(w, map[string]any{
			"code": 0,
			"data": map[string]any{"result": "success", "claimed_amount": float64(200), "biz_date": "2026-12-13"},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	withAutoClawCheckinUpstream(t, srv)

	h := &DashboardHandler{}
	res := h.CheckAutoClaw(context.Background(), autoClawTestAccount())
	if res.Outcome != autoclawcheckin.OutcomeClaimed || res.Credit != 200 {
		t.Fatalf("got (%q,%v,%q), want (claimed,200)", res.Outcome, res.Credit, res.Message)
	}
	if userInfo != 1 || claims != 1 || cardReads != 2 {
		t.Fatalf("userInfo=%d claims=%d cardReads=%d, want 1/1/2", userInfo, claims, cardReads)
	}
	if sawSign == "" {
		t.Error("user-info carried no X-Auth-Sign")
	}
	if sawDevice != "dev-1" {
		t.Errorf("user-info device_id = %q, want dev-1", sawDevice)
	}
}

func TestAutoClawCheckinAlreadyClaimedSkipsClaim(t *testing.T) {
	var claims int
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/v1/user-info", func(w http.ResponseWriter, r *http.Request) {
		writeAutoClawJSON(w, map[string]any{"code": 0})
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/card", func(w http.ResponseWriter, r *http.Request) {
		writeAutoClawJSON(w, autoClawCardJSON("claimed", 200, 0))
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/claim", func(w http.ResponseWriter, r *http.Request) {
		claims++
		writeAutoClawJSON(w, map[string]any{"code": 0})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	withAutoClawCheckinUpstream(t, srv)

	res := (&DashboardHandler{}).CheckAutoClaw(context.Background(), autoClawTestAccount())
	if res.Outcome != autoclawcheckin.OutcomeDone || res.Credit != 200 || claims != 0 {
		t.Fatalf("got (%q,%v) claims=%d, want (done,200) claims=0", res.Outcome, res.Credit, claims)
	}
}

func TestAutoClawCheckinHiddenCardIsInactive(t *testing.T) {
	var claims int
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/v1/user-info", func(w http.ResponseWriter, r *http.Request) {
		writeAutoClawJSON(w, map[string]any{"code": 0})
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/card", func(w http.ResponseWriter, r *http.Request) {
		writeAutoClawJSON(w, map[string]any{"code": 0, "data": map[string]any{
			"biz_date": "2026-12-13", "card_visible": false, "claim_status": "unclaimed",
		}})
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/claim", func(w http.ResponseWriter, r *http.Request) {
		claims++
		writeAutoClawJSON(w, map[string]any{"code": 0})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	withAutoClawCheckinUpstream(t, srv)

	res := (&DashboardHandler{}).CheckAutoClaw(context.Background(), autoClawTestAccount())
	if res.Outcome != autoclawcheckin.OutcomeInactive || claims != 0 {
		t.Fatalf("got %q claims=%d, want (inactive,0)", res.Outcome, claims)
	}
}

func TestEvaluateAutoClawCheckinClaim(t *testing.T) {
	cases := []struct {
		name    string
		body    map[string]any
		status  int
		outcome autoclawcheckin.Outcome
		credit  float64
		wantErr bool
	}{
		{"success", map[string]any{"code": float64(0), "data": map[string]any{"result": "success", "claimed_amount": float64(200)}}, 200, autoclawcheckin.OutcomeClaimed, 200, false},
		{"partial", map[string]any{"code": float64(0), "data": map[string]any{"result": "partial_success", "claimed_amount": float64(50)}}, 200, autoclawcheckin.OutcomeClaimed, 50, false},
		{"already", map[string]any{"code": float64(650304)}, 200, autoclawcheckin.OutcomeDone, 0, false},
		{"not_eligible", map[string]any{"code": float64(650301)}, 200, autoclawcheckin.OutcomeIneligible, 0, false},
		{"identity", map[string]any{"code": float64(650303)}, 200, autoclawcheckin.OutcomeIneligible, 0, false},
		{"processing", map[string]any{"code": float64(650302)}, 200, autoclawcheckin.OutcomeDone, 0, false},
		{"unauth_code", map[string]any{"code": float64(41004)}, 200, "", 0, true},
		{"http401", map[string]any{"code": float64(0)}, 401, "", 0, true},
		{"nil_body", nil, 200, "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome, credit, err := evaluateAutoClawCheckinClaim(tc.body, tc.status)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if outcome != tc.outcome || credit != tc.credit {
				t.Errorf("got (%q,%v), want (%q,%v)", outcome, credit, tc.outcome, tc.credit)
			}
		})
	}
}

func TestParseAutoClawCard(t *testing.T) {
	if parseAutoClawCard(nil) != nil {
		t.Error("nil data should parse to no card")
	}
	hidden := &autoclawCardData{CardVisible: false, ClaimStatus: "unclaimed"}
	if parseAutoClawCard(hidden) != nil {
		t.Error("hidden card should parse to no card")
	}
	visible := &autoclawCardData{CardVisible: true, ClaimStatus: "weird", TotalClaimable: 200}
	c := parseAutoClawCard(visible)
	if c == nil || c.ClaimStatus != "unclaimed" {
		t.Errorf("unknown status should normalise to unclaimed: %+v", c)
	}
}

func TestAutoClawCheckinRefreshesOn401(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	stored := `{"accessToken":"Bearer tok-stale","apiKey":"rt-old|dev-1|key-1","refreshToken":"rt-old","providerSpecificData":{"deviceId":"dev-1"}}`
	if err := repo.CreateProviderConnectionFull(context.Background(), "c1", "autoclaw", "oauth", "backupheva@gmail.com", nil, stored); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	var refreshCalls int
	registerStubRefresher(t, "autoclaw", func(_ context.Context, p *oauth.Params) (*oauth.TokenResult, error) {
		refreshCalls++
		return &oauth.TokenResult{AccessToken: "Bearer tok-new", RefreshToken: "rt-new", ExpiresIn: 72000}, nil
	})

	var cardReads int
	mux := http.NewServeMux()
	mux.HandleFunc("/userapi/v1/user-info", func(w http.ResponseWriter, r *http.Request) {
		writeAutoClawJSON(w, map[string]any{"code": 0})
	})
	mux.HandleFunc("/asset-operation/api/v1/checkin/card", func(w http.ResponseWriter, r *http.Request) {
		cardReads++
		if r.Header.Get("Authorization") == "Bearer tok-test" {
			w.WriteHeader(http.StatusUnauthorized)
			writeAutoClawJSON(w, map[string]any{"code": 41004})
			return
		}
		writeAutoClawJSON(w, autoClawCardJSON("claimed", 200, 0))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	withAutoClawCheckinUpstream(t, srv)

	h := &DashboardHandler{Repo: repo}
	res := h.CheckAutoClaw(context.Background(), autoClawTestAccount())
	if res.Outcome != autoclawcheckin.OutcomeDone {
		t.Fatalf("got (%q,%q), want done after refresh", res.Outcome, res.Message)
	}
	if refreshCalls != 1 {
		t.Fatalf("refresh called %d times, want 1", refreshCalls)
	}
	if cardReads < 2 {
		t.Fatalf("card read %d times, want at least 2 (before and after refresh)", cardReads)
	}
	// The rotated pair must land in the executor's triple format so the next
	// chat turn spends the new refresh token, not the revoked one.
	conn, err := h.Repo.GetProviderConnectionByID("c1")
	if err != nil || conn == nil {
		t.Fatalf("load connection: %v", err)
	}
	if !strings.Contains(conn.Data, `"rt-new|dev-1|key-1"`) {
		t.Errorf("stored credential not rotated in triple format: %s", conn.Data)
	}
	if !strings.Contains(conn.Data, `"Bearer tok-new"`) {
		t.Errorf("stored access token not rotated: %s", conn.Data)
	}
}
