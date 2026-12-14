package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// The locks a usage-limit 429 writes on a Claude connection: the per-model
// deadline for the failing model and the account-wide cooldown beside it. Both
// sit in the future here because that is the bug — upstream reset the window
// before the stored deadline.
const (
	claudeRecoveryOpus   = "claude-opus-5-5"
	claudeRecoverySonnet = "claude-sonnet-5-5"
)

func claudeRecoveryLockData() string {
	future := time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	return `{"accessToken":"tok-recovery","status":"error","errorCode":429,` +
		`"lastError":{"status":429,"message":"rate limit"},"rateLimitedUntil":"` + future + `",` +
		`"modelLock_` + claudeRecoveryOpus + `":"` + future + `",` +
		`"modelLock_` + claudeRecoverySonnet + `":"` + future + `"}`
}

// serveClaudeUsage answers both Claude reads the fetcher makes: the usage
// document and the seat profile.
func serveClaudeUsage(t *testing.T, usageBody string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/oauth/profile" {
			_, _ = w.Write([]byte(`{"organization":{"organization_type":"claude_pro"}}`))
			return
		}
		_, _ = w.Write([]byte(usageBody))
	}))
	prevUsage, prevProfile := claudeUsageURL, claudeProfileURL
	claudeUsageURL, claudeProfileURL = srv.URL, srv.URL+"/api/oauth/profile"
	claudeUsageMu.Lock()
	claudeUsageState = map[string]*claudeUsageEntry{}
	claudeUsageMu.Unlock()
	t.Cleanup(func() {
		claudeUsageURL, claudeProfileURL = prevUsage, prevProfile
		srv.Close()
	})
}

func connectionDataMap(t *testing.T, repo *db.Repo, id string) map[string]any {
	t.Helper()
	conn, err := repo.GetProviderConnectionByID(id)
	if err != nil || conn == nil {
		t.Fatalf("read connection %s: %v", id, err)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		t.Fatalf("unmarshal connection data: %v", err)
	}
	return data
}

// A window the live payload reports as reset must release the lock the 429
// stored; a window it still reports as spent must keep it.
func TestClaudeUsageRecoveryReleasesOnlyResetWindows(t *testing.T) {
	const id = "claude-recovery-1"
	cases := []struct {
		name       string
		usageBody  string
		wantOpus   bool // lock still held
		wantSonnet bool
		wantParked bool // account cooldown still held
	}{
		{
			name:      "windows reset upstream",
			usageBody: `{"five_hour":{"utilization":10},"seven_day":{"utilization":15}}`,
		},
		{
			name:       "session window still spent",
			usageBody:  `{"five_hour":{"utilization":100},"seven_day":{"utilization":15}}`,
			wantOpus:   true,
			wantSonnet: true,
			wantParked: true,
		},
		{
			name:       "opus window still spent",
			usageBody:  `{"five_hour":{"utilization":10},"seven_day":{"utilization":15},"seven_day_opus":{"utilization":100}}`,
			wantOpus:   true,
			wantSonnet: false,
			wantParked: false,
		},
		{
			name:       "payload carries no windows",
			usageBody:  `{"message":"nope"}`,
			wantOpus:   true,
			wantSonnet: true,
			wantParked: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, cleanup := setupTestDB(t)
			defer cleanup()
			if err := repo.CreateProviderConnectionFull(context.Background(), id, "claude", "oauth", "Claude", nil, claudeRecoveryLockData()); err != nil {
				t.Fatalf("create connection: %v", err)
			}
			serveClaudeUsage(t, tc.usageBody)

			h := NewDashboardHandler(repo)
			req := httptest.NewRequest(http.MethodGet, "/api/usage/"+id, nil)
			req.SetPathValue("connectionId", id)
			rec := httptest.NewRecorder()
			h.HandleGetConnectionUsage(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("usage status = %d, body = %s", rec.Code, rec.Body.String())
			}

			data := connectionDataMap(t, repo, id)
			for model, wantLocked := range map[string]bool{
				claudeRecoveryOpus:   tc.wantOpus,
				claudeRecoverySonnet: tc.wantSonnet,
			} {
				if held := unexpiredStamp(data, "modelLock_"+model); held != wantLocked {
					t.Errorf("modelLock_%s held = %v, want %v (data %v)", model, held, wantLocked, data)
				}
			}
			if parked := unexpiredStamp(data, "rateLimitedUntil"); parked != tc.wantParked {
				t.Errorf("account cooldown held = %v, want %v", parked, tc.wantParked)
			}
		})
	}
}

// unexpiredStamp reports whether a data blob field still carries a deadline in
// the future, the way the chat selector reads a lock or an account cooldown.
func unexpiredStamp(data map[string]any, key string) bool {
	stamp, ok := data[key].(string)
	if !ok {
		return false
	}
	until, err := time.Parse(time.RFC3339, stamp)
	return err == nil && until.After(time.Now().UTC())
}
