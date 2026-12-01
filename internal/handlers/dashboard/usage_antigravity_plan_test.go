package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// antigravityTierServer answers loadCodeAssist with the tier block a test asks
// for and serves one paid-tier model row, so a case is about the plan label and
// the quota gate together.
func antigravityTierServer(t *testing.T, loadCodeAssistBody string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1internal:loadCodeAssist", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(loadCodeAssistBody))
	})
	mux.HandleFunc("/v1internal:fetchAvailableModels", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"models":{"gemini-3.8-flash-high":{"displayName":"Gemini 3.8 Flash","quotaInfo":{"remainingFraction":0.5,"resetTime":"2026-12-02T00:00:00Z"}}}}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// The badge must name the subscription the account actually holds. The generic
// currentTier name ("Antigravity") is what the dashboard drew for Pro, Plus and
// Free alike, so paidTier identity wins and only the verified ids are mapped.
func TestAntigravityPlanLabel(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "verified pro id wins over a generic current tier",
			body: `{"cloudaicompanionProject":"proj","currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-pro-tier","name":"Antigravity"}}`,
			want: "Pro",
		},
		{
			name: "verified ultra id",
			body: `{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-ultra-tier","name":"Antigravity"}}`,
			want: "Ultra",
		},
		{
			name: "ultra lite stays distinct from ultra",
			body: `{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-ultra-lite-tier","name":"Antigravity"}}`,
			want: "Ultra Lite",
		},
		{
			name: "no paid tier and a free current id is ambiguous",
			body: `{"currentTier":{"id":"free-tier","name":"Antigravity"}}`,
			want: "Free/Plus",
		},
		{
			name: "unknown paid id keeps the provider name",
			body: `{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-mystery-tier","name":"Mystery Seat"}}`,
			want: "Mystery Seat",
		},
		{
			name: "unverified plus id is not mapped",
			body: `{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-plus-tier","name":"Antigravity"}}`,
			want: "Antigravity",
		},
		{
			name: "unknown paid id without a name falls back to the current tier",
			body: `{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-mystery-tier"}}`,
			want: "Antigravity",
		},
		{
			name: "a paid tier with no current tier still labels the seat",
			body: `{"paidTier":{"id":"g1-pro-tier","name":"Antigravity"}}`,
			want: "Pro",
		},
		{
			name: "nothing usable yields no label",
			body: `{}`,
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useAntigravityQuotaServer(t, antigravityTierServer(t, tt.body))
			sub := fetchAntigravitySubInfo(context.Background(), "tok")
			if sub.plan != tt.want {
				t.Errorf("plan = %q, want %q", sub.plan, tt.want)
			}
			if sub.ambiguousPlan != (tt.want == "Free/Plus") {
				t.Errorf("ambiguousPlan = %v, want %v", sub.ambiguousPlan, tt.want == "Free/Plus")
			}
		})
	}
}

// The response the card reads carries the ambiguity beside the label: the badge
// must not re-derive it from the display text.
func TestAntigravityPlanAmbiguityReachesResponse(t *testing.T) {
	useAntigravityQuotaServer(t, antigravityTierServer(t,
		`{"currentTier":{"id":"free-tier","name":"Antigravity"}}`))

	res := fetchAntigravityDashboardUsage(context.Background(), "tok", "proj")
	if res.plan != "Free/Plus" {
		t.Fatalf("plan = %q, want Free/Plus", res.plan)
	}
	out := res.toResponse()
	if out["planAmbiguous"] != true {
		t.Errorf("planAmbiguous = %v, want true; body %v", out["planAmbiguous"], out)
	}
}

// The quota read can fail (403/401/other status) while the tier read still
// answers. The badge must keep its explanation in those states, so the
// ambiguity metadata has to survive every early return.
func TestAntigravityPlanAmbiguitySurvivesQuotaErrors(t *testing.T) {
	tests := []struct {
		name       string
		modelsCode int
		wantMsg    string
	}{
		{name: "forbidden", modelsCode: http.StatusForbidden, wantMsg: "forbidden"},
		{name: "unauthorized", modelsCode: http.StatusUnauthorized, wantMsg: "authentication expired"},
		{name: "other status", modelsCode: http.StatusBadGateway, wantMsg: "quota API returned 502"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/v1internal:loadCodeAssist", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"currentTier":{"id":"free-tier","name":"Antigravity"}}`))
			})
			mux.HandleFunc("/v1internal:fetchAvailableModels", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.modelsCode)
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			useAntigravityQuotaServer(t, srv)

			out := fetchAntigravityDashboardUsage(context.Background(), "tok", "proj").toResponse()
			if out["plan"] != "Free/Plus" {
				t.Errorf("plan = %v, want Free/Plus", out["plan"])
			}
			if out["planAmbiguous"] != true {
				t.Errorf("planAmbiguous = %v, want true; body %v", out["planAmbiguous"], out)
			}
			if msg, _ := out["message"].(string); !strings.Contains(msg, tt.wantMsg) {
				t.Errorf("message = %q, want it to contain %q", msg, tt.wantMsg)
			}
		})
	}
}

// paidTier.id is the quota gate and must keep deciding it: an account with no
// paid tier reads no per-model rows even though its label now says Free/Plus.
func TestAntigravityPlanLabelLeavesQuotaGateAlone(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantRows  bool
		wantLabel string
	}{
		{
			name:      "free current id with no paid tier reads no model rows",
			body:      `{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":null}`,
			wantRows:  false,
			wantLabel: "Free/Plus",
		},
		{
			name:      "a verified paid id still reads model rows",
			body:      `{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-pro-tier","name":"Antigravity"}}`,
			wantRows:  true,
			wantLabel: "Pro",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useAntigravityQuotaServer(t, antigravityTierServer(t, tt.body))
			res := fetchAntigravityDashboardUsage(context.Background(), "tok", "proj")
			if res.plan != tt.wantLabel {
				t.Errorf("plan = %q, want %q", res.plan, tt.wantLabel)
			}
			_, hasModels := res.quotas["gemini-3.8-flash-high"]
			if hasModels != tt.wantRows {
				t.Errorf("model rows present = %v, want %v (quotas %v)", hasModels, tt.wantRows, res.quotas)
			}
		})
	}
}

// The end-to-end shape: the handler's JSON is what the Svelte card reads.
func TestHandleGetConnectionUsage_AntigravityPlanLabels(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantPlan   string
		wantAmbigu bool
	}{
		{
			name:       "pro paid tier over a free current tier",
			body:       `{"cloudaicompanionProject":"proj","currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-pro-tier","name":"Antigravity"}}`,
			wantPlan:   "Pro",
			wantAmbigu: false,
		},
		{
			name:       "free or plus with no paid tier",
			body:       `{"cloudaicompanionProject":"proj","currentTier":{"id":"free-tier","name":"Antigravity"}}`,
			wantPlan:   "Free/Plus",
			wantAmbigu: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fastQuotaGate(t)
			useAntigravityQuotaServer(t, antigravityTierServer(t, tt.body))

			repo, cleanup := setupTestDB(t)
			t.Cleanup(cleanup)
			if err := repo.CreateProviderConnectionFull(context.Background(),
				"ag-plan", "antigravity", "oauth", "AG", nil,
				`{"accessToken":"tok","refreshToken":"refresh","projectId":"proj"}`,
			); err != nil {
				t.Fatalf("seed connection: %v", err)
			}

			router := setupTestRouter(repo)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/ag-plan", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			var out struct {
				Plan          string `json:"plan"`
				PlanAmbiguous bool   `json:"planAmbiguous"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode usage response: %v", err)
			}
			if out.Plan != tt.wantPlan || out.PlanAmbiguous != tt.wantAmbigu {
				t.Errorf("response = (%q, %v), want (%q, %v)", out.Plan, out.PlanAmbiguous, tt.wantPlan, tt.wantAmbigu)
			}
		})
	}
}
