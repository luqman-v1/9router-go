package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// The 402 billing hold-out (issue #2330, operator behaviour proven in
// 9router-pro v0.5.109-pro.33): a usage read that proves the balance is
// available again releases the hold-out early — the account "returns
// automatically on first success after a top-up". A read that does not prove
// it leaves every lock exactly where it was, and the 429 lane stays with the
// sibling release hook (releaseRateLimitLocksOnUsage).

// billingQuotaPayload is a GLM quota read whose single window keeps
// 100-usedPercent of its quota; GLM reports the used share.
func billingQuotaPayload(usedPercent float64) string {
	return fmt.Sprintf(`{"code":200,"msg":"ok","data":{"limits":[{"type":"TOKENS_LIMIT","percentage":%g,"nextResetTime":%d}],"level":"lite"},"success":true}`,
		usedPercent, time.Now().UTC().Add(time.Hour).UnixMilli())
}

// seedHeldOutGLMConnection writes a connection the chat path parked after an
// error: an account hold-out, a per-model lock and the error that caused
// them. status 0 leaves lastError off the row entirely.
func seedHeldOutGLMConnection(t *testing.T, repo *db.Repo, connID string, status int, model string) {
	t.Helper()
	now := time.Now().UTC()
	data := map[string]any{
		"apiKey":             "sk-test",
		"status":             "error",
		"backoffLevel":       2,
		"rateLimitedUntil":   now.Add(24 * time.Hour).Format(time.RFC3339),
		"modelLock_" + model: now.Add(24 * time.Hour).Format(time.RFC3339),
	}
	if status != 0 {
		data["lastError"] = map[string]any{
			"status":    status,
			"message":   "upstream refused",
			"timestamp": now.Add(-time.Minute).Format(time.RFC3339),
		}
	}
	blob, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal connection data: %v", err)
	}
	stamp := now.Format(time.RFC3339)
	if _, err := repo.RawDB().Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES (?, 'glm-cn', 'apikey', 'GLM', 1, 1, ?, ?, ?)`,
		connID, string(blob), stamp, stamp,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
}

// TestReleaseBillingHoldoutGate pins the 402 lane's own gate at the unit
// seam: a connection whose last recorded error is not 402 is never touched
// by this lane, even on a healthy quota read. (Since #2342 a healthy read
// also runs the 429-release lane, which is what clears 429 parks at the
// endpoint — composed there, gated here.)
func TestReleaseBillingHoldoutGate(t *testing.T) {
	const model = "glm-5"
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	seedHeldOutGLMConnection(t, repo, "conn-429", 429, model)
	h := NewDashboardHandler(repo)
	healthy := usageResult{quotas: map[string]any{
		"tokens": map[string]any{"remainingPercentage": float64(75)},
	}}
	h.releaseBillingHoldoutOnUsage(t.Context(), "conn-429", healthy, time.Now().Add(-time.Minute))

	ctx := t.Context()
	locked, err := repo.IsConnectionModelLocked(ctx, "conn-429", model)
	if err != nil {
		t.Fatalf("read lock: %v", err)
	}
	if !locked {
		t.Fatal("a 429 park must survive a call to the 402 hold-out lane: the last-error gate is 402-only")
	}
}

func TestGetConnectionUsageReleases402Holdout(t *testing.T) {
	const model = "glm-5"

	tests := []struct {
		name       string
		errStatus  int
		usedPct    float64
		wantLocked bool
	}{
		{name: "healthy quota releases the 402 hold-out", errStatus: 402, usedPct: 25, wantLocked: false},
		{name: "exhausted window keeps the hold-out", errStatus: 402, usedPct: 100, wantLocked: true},
		// Since #2342 the usage read also runs the 429-release lane, so at the
		// endpoint a healthy quota read DOES clear a 429 park — by the 429
		// lane, not this one. The 402 lane's own gate (last recorded error
		// must be 402) is pinned directly in TestReleaseBillingHoldoutGate.
		{name: "429 park is released by the 429 lane, not the 402 lane", errStatus: 429, usedPct: 25, wantLocked: false},
		{name: "no recorded error keeps the hold-out", errStatus: 0, usedPct: 25, wantLocked: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, cleanup := setupTestDB(t)
			defer cleanup()
			router := setupTestRouter(repo)

			seedHeldOutGLMConnection(t, repo, "conn-glm", tt.errStatus, model)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(billingQuotaPayload(tt.usedPct)))
			}))
			defer server.Close()
			old := glmQuotaURLChina
			glmQuotaURLChina = server.URL
			defer func() { glmQuotaURLChina = old }()

			req := httptest.NewRequest(http.MethodGet, "/api/usage/conn-glm", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}

			ctx := context.Background()
			locked, err := repo.IsConnectionModelLocked(ctx, "conn-glm", model)
			if err != nil {
				t.Fatalf("read lock: %v", err)
			}
			if locked != tt.wantLocked {
				t.Fatalf("model locked = %v, want %v", locked, tt.wantLocked)
			}

			conn, err := repo.GetProviderConnectionByID("conn-glm")
			if err != nil || conn == nil {
				t.Fatalf("reload connection: %v", err)
			}
			if _, cooling := db.ConnectionCooldownUntil(conn.Data); cooling != tt.wantLocked {
				t.Fatalf("account hold-out = %v, want %v", cooling, tt.wantLocked)
			}
		})
	}
}
