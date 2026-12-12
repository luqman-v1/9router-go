package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// TestZcodeClaimable parses the preview envelope into display plans: the
// vendor prefix is dropped, an all-caps plan name is title-cased, and plans
// without a plan_id are skipped because they cannot be claimed.
func TestZcodeClaimable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != zcodePreviewPath {
			t.Errorf("path = %q, want %q", r.URL.Path, zcodePreviewPath)
		}
		if r.URL.Query().Get("app_version") == "" {
			t.Errorf("preview request carried no app_version query")
		}
		if r.Header.Get("X-Device-Mid") == "" {
			t.Errorf("preview request carried no X-Device-Mid")
		}
		if got := r.Header.Get("Authorization"); got != "Bearer plan.jwt" {
			t.Errorf("Authorization = %q, want Bearer plan.jwt", got)
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"plans":[
			{"plan_id":"plan-weekend","name":"ZCODE WEEKEND BUILD","description":"GLM-5.4 quota","priority":10,
			 "entitlements":[{"grant_units":100000000,"allowance_day":0,"period":"ONE_TIME"}]},
			{"plan_id":"","name":"no id"},
			{"plan_id":"plan-daily","name":"ZCode Start Plan",
			 "entitlements":[{"grant_units":1000,"allowance_day":200,"period":"DAILY"}]}
		]}}`))
	}))
	t.Cleanup(srv.Close)
	prev := zcodeBillingOrigin
	zcodeBillingOrigin = srv.URL
	t.Cleanup(func() { zcodeBillingOrigin = prev })

	got, err := zcodeClaimable(context.Background(), "plan.jwt", "")
	if err != nil {
		t.Fatalf("zcodeClaimable: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("plans = %d, want 2 (the id-less plan is skipped): %+v", len(got), got)
	}
	if got[0].PlanID != "plan-weekend" || got[0].Name != "Weekend Build" {
		t.Errorf("plan[0] = %+v, want plan-weekend / Weekend Build", got[0])
	}
	if got[0].TotalTokens != 100000000 {
		t.Errorf("plan[0].TotalTokens = %v, want 1e8", got[0].TotalTokens)
	}
	if got[0].Period != "one_time" {
		t.Errorf("plan[0].Period = %q, want one_time", got[0].Period)
	}
	if got[1].AllowanceDay != 200 || got[1].Period != "daily" {
		t.Errorf("plan[1] = %+v, want allowance 200 daily", got[1])
	}
}

// TestZcodeClaim covers the three answers the POST can bring back: a clean
// success, a business failure code with the server's message, and an expired
// token that has to ask for re-authorization instead of a generic error.
func TestZcodeClaim(t *testing.T) {
	tests := []struct {
		name       string
		handler    func(t *testing.T) http.HandlerFunc
		wantErr    bool
		wantStatus int
		check      func(t *testing.T, res zcodeClaimResult)
	}{
		{
			name: "success marks the plan claimed",
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != zcodeClaimPath {
						t.Errorf("%s %s, want POST %s", r.Method, r.URL.Path, zcodeClaimPath)
					}
					if got := r.Header.Get("X-ZCode-App-Version"); got == "" {
						t.Errorf("claim carried no X-ZCode-App-Version")
					}
					if got := r.Header.Get("X-Platform"); got == "" {
						t.Errorf("claim carried no X-Platform")
					}
					_, _ = w.Write([]byte(`{"code":0,"data":{"plan":{"plan_id":"plan-weekend","ends_at":1793807999}}}`))
				}
			},
			check: func(t *testing.T, res zcodeClaimResult) {
				if !res.Claimed || res.PlanID != "plan-weekend" {
					t.Errorf("res = %+v, want claimed plan-weekend", res)
				}
			},
		},
		{
			name: "business failure keeps the server message and code",
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					_, _ = w.Write([]byte(`{"code":1003,"msg":"plan already claimed"}`))
				}
			},
			wantErr: true,
			check: func(t *testing.T, res zcodeClaimResult) {
				if res.Claimed {
					t.Errorf("claimed = true on a failure answer")
				}
				if res.Code != 1003 || res.Message != "plan already claimed" {
					t.Errorf("res = %+v, want code 1003 / already claimed", res)
				}
			},
		},
		{
			name: "expired token reports unauthorized",
			handler: func(t *testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"code":401,"msg":"unauthorized"}`))
				}
			},
			wantErr:    true,
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler(t))
			t.Cleanup(srv.Close)
			prev := zcodeBillingOrigin
			zcodeBillingOrigin = srv.URL
			t.Cleanup(func() { zcodeBillingOrigin = prev })

			res, status, err := zcodeClaim(context.Background(), "plan.jwt", "", "plan-weekend")
			if tt.wantErr != (err != nil) {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantStatus != 0 && status != tt.wantStatus {
				t.Errorf("status = %d, want %d", status, tt.wantStatus)
			}
			if tt.check != nil {
				tt.check(t, res)
			}
		})
	}
}

// TestHandleZcodeClaimRejectsOtherProviders pins the provider gate: a claim
// against a non-zcode connection is a 400 and never reaches the network.
func TestHandleZcodeClaimRejectsOtherProviders(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	connID := "conn-glm-not-zcode"
	if err := repo.CreateProviderConnectionFull(context.Background(), connID, "glm", "api_key", "GLM", nil, `{"apiKey":"k"}`); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	h := NewDashboardHandler(repo)
	r := chi.NewRouter()
	r.Post("/api/usage/{connectionId}/zcode-claim", h.HandleClaimZcodePlan)

	req := httptest.NewRequest(http.MethodPost, "/api/usage/"+connID+"/zcode-claim",
		strings.NewReader(`{"planId":"p"}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "ZCode") {
		t.Errorf("body = %q, want the ZCode-only message", rec.Body.String())
	}
}
