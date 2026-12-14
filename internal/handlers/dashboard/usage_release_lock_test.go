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

// glmQuotaPayload is a GLM quota read whose single window keeps 100-usedPercent
// of its quota; GLM reports the used share.
func glmQuotaPayload(usedPercent float64) string {
	return fmt.Sprintf(`{"code":200,"msg":"ok","data":{"limits":[{"type":"TOKENS_LIMIT","percentage":%g,"nextResetTime":%d}],"level":"lite"},"success":true}`,
		usedPercent, time.Now().UTC().Add(time.Hour).UnixMilli())
}

// seedLockedGLMConnection writes a connection the chat path parked after an
// error: an account cooldown, a per-model lock and the error that caused them.
// status 0 leaves lastError off the row entirely; 401 stands for a strike that
// came from the credential rather than from the quota.
func seedLockedGLMConnection(t *testing.T, repo *db.Repo, connID string, status int, model string) {
	t.Helper()
	now := time.Now().UTC()
	data := map[string]any{
		"apiKey":             "sk-test",
		"status":             "error",
		"backoffLevel":       2,
		"rateLimitedUntil":   now.Add(2 * time.Hour).Format(time.RFC3339),
		"modelLock_" + model: now.Add(2 * time.Hour).Format(time.RFC3339),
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

// TestGetConnectionUsageReleases429Locks is the parity gate for upstream
// d70dace4: a usage read that proves the quota is back must drop the 429
// cooldown instead of waiting out the stored deadline, and a read that does not
// prove it — exhausted window, credential error, no recorded error — must leave
// every lock exactly where it was.
func TestGetConnectionUsageReleases429Locks(t *testing.T) {
	const model = "glm-5"

	tests := []struct {
		name       string
		errStatus  int
		usedPct    float64
		wantLocked bool
	}{
		{name: "healthy quota releases the 429 lock", errStatus: 429, usedPct: 25, wantLocked: false},
		{name: "exhausted window keeps the lock", errStatus: 429, usedPct: 100, wantLocked: true},
		{name: "credential strike keeps the lock", errStatus: 401, usedPct: 25, wantLocked: true},
		{name: "no recorded error keeps the lock", errStatus: 0, usedPct: 25, wantLocked: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, cleanup := setupTestDB(t)
			defer cleanup()
			router := setupTestRouter(repo)

			seedLockedGLMConnection(t, repo, "conn-glm", tt.errStatus, model)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(glmQuotaPayload(tt.usedPct)))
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
				t.Fatalf("account cooldown = %v, want %v", cooling, tt.wantLocked)
			}
		})
	}
}
