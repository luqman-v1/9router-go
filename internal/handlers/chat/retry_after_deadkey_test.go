package chat

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// A key whose balance is exhausted is not rate-limited: waiting does not
// restore it, so a short lock only re-samples a dead key until the operator
// tops it up. The 402 status already holds the account out on the billing
// window (issue #2330, proven in 9router-pro v0.5.109-pro.33); this file pins
// the 9router-pro v0.5.109-pro.19 (opt80) delta those tests do not cover: the
// unambiguous balance phrases, which arrive on other statuses. The expected
// value is spelled as a literal so this file compiles on a tree without the
// park.
const wantBalanceDeadParkSec = 24 * 60 * 60

func balanceDeadBody(msg string) string {
	return `{"error":{"message":"` + msg + `"}}`
}

// TestRetryableCooldownSec_BalanceDeadPhrasePark pins the multi-hour park a
// balance-dead message earns on a status that carries no 402 of its own.
func TestRetryableCooldownSec_BalanceDeadPhrasePark(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"insufficient credit", http.StatusForbidden, balanceDeadBody("insufficient credit")},
		{"insufficient balance", http.StatusForbidden, balanceDeadBody("Insufficient balance")},
		{"credit balance is too low", http.StatusForbidden, balanceDeadBody("Your credit balance is too low")},
		{"out of credit", http.StatusForbidden, balanceDeadBody("out of credit")},
		// A rate window must not release a dead key: the Retry-After on a
		// balance-dead answer is a throttle window, not a billing cycle.
		{"out of credit on a 429 ignores the rate hint", http.StatusTooManyRequests, balanceDeadBody("out of credit")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header := http.Header{}
			if tt.status == http.StatusTooManyRequests {
				header.Set("Retry-After", "45")
			}
			ue := &upstreamError{StatusCode: tt.status, Body: []byte(tt.body), Header: header}
			if got := retryableCooldownSec(tt.status, 2*time.Second, ue, ""); got != wantBalanceDeadParkSec {
				t.Errorf("retryableCooldownSec(%d, %q) = %ds, want %ds (balance-dead park)", tt.status, tt.body, got, wantBalanceDeadParkSec)
			}
		})
	}
}

// TestRetryableCooldownSec_NonDeadVerdictsUnchanged is the scope guard: only
// unambiguous balance language parks. "quota exceeded" also names a rate
// window, so it keeps the quota cooldown the classifier gave it instead of a
// multi-hour park, and the statuses without a balance meaning keep their own.
func TestRetryableCooldownSec_NonDeadVerdictsUnchanged(t *testing.T) {
	tests := []struct {
		name   string
		status int
		base   time.Duration
		header http.Header
		body   string
		want   int
	}{
		{"quota exceeded stays the quota cooldown", http.StatusTooManyRequests, time.Hour, nil, balanceDeadBody("quota exceeded"), 3600},
		{"monthly limit stays the quota cooldown", http.StatusForbidden, time.Hour, nil, balanceDeadBody("monthly limit reached"), 3600},
		{"401 keeps the classifier base", http.StatusUnauthorized, 2 * time.Minute, nil, balanceDeadBody("invalid api key"), 120},
		{"429 retry-after still wins over the base", http.StatusTooManyRequests, 2 * time.Second, http.Header{"Retry-After": {"45"}}, rateLimitedBody, 45},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ue := &upstreamError{StatusCode: tt.status, Body: []byte(tt.body), Header: tt.header}
			if got := retryableCooldownSec(tt.status, tt.base, ue, ""); got != tt.want {
				t.Errorf("retryableCooldownSec(%d, %q) = %ds, want %ds", tt.status, tt.body, got, tt.want)
			}
		})
	}
}

// blockedFor reads the earliest instant the connection becomes selectable
// again, across every park the turn wrote.
func blockedFor(t *testing.T, database *sql.DB, connID string) time.Time {
	t.Helper()
	var rawData string
	if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&rawData); err != nil {
		t.Fatalf("read connection data: %v", err)
	}
	until, ok := db.ConnectionBlockedUntil(rawData)
	if !ok {
		t.Fatalf("connection %s carries no park after the balance-dead turn", connID)
	}
	return until
}

// TestComboBalanceDeadParkLocksAndReleases drives the real combo loop over a
// balance-dead account and pins both halves of the park: the lock the turn
// writes (~24h out) and the account's own release once the lock expires — a
// topped-up key returns to rotation without manual action.
func TestComboBalanceDeadParkLocksAndReleases(t *testing.T) {
	const okBody = `{"id":"chatcmpl-1","object":"chat.completion","created":0,"model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(balanceDeadBody("insufficient balance")))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(okBody))
	}))
	defer srv.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id IN ('conn-1', 'conn-2')`); err != nil {
		t.Fatalf("clear seeded connections: %v", err)
	}
	seedPooledConns(t, database, 1, srv.URL)

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)

	comboModels := []string{"deepseek/deepseek-chat"}
	modelsJSON, _ := json.Marshal(comboModels)
	comboID := "combo-deadkey"
	if _, err := database.Exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt) VALUES (?, ?, 'fallback', ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, comboID, comboID, string(modelsJSON)); err != nil {
		t.Fatalf("seed combo: %v", err)
	}

	translatedReq := map[string]any{
		"model":      "deepseek-chat",
		"max_tokens": 100,
		"messages":   []map[string]any{{"role": "user", "content": "hi"}},
	}

	// Turn one: the balance-dead answer parks the key and reaches the client.
	rec := httptest.NewRecorder()
	h.handleMessagesComboFallback(context.Background(), rec, translatedReq, comboModels, "fallback", false, comboID, 0)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("client status = %d, want 403 (body %s)", rec.Code, rec.Body.String())
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream received %d requests, want 1", got)
	}

	until := blockedFor(t, database, "conn-pool-1")
	if want := time.Now().Add(time.Duration(wantBalanceDeadParkSec) * time.Second); until.Before(want.Add(-time.Minute)) || until.After(want.Add(time.Minute)) {
		t.Errorf("park lifts at %v, want ~%v", until, want)
	}

	// A second turn while the park holds must not spend the dead account again.
	rec2 := httptest.NewRecorder()
	h.handleMessagesComboFallback(context.Background(), rec2, translatedReq, comboModels, "fallback", false, comboID, 0)
	if got := hits.Load(); got != 1 {
		t.Errorf("upstream received %d requests while the key was parked, want 1", got)
	}

	// Release path: the lock is a parked instant, not a manual action — once
	// it is in the past the account is selectable again and serves the turn.
	ctx := context.Background()
	past := time.Now().Add(-time.Minute)
	if err := repo.LockConnectionModel(ctx, "conn-pool-1", "deepseek-chat", -60, 0); err != nil {
		t.Fatalf("expire model lock: %v", err)
	}
	if err := repo.LockConnectionModel(ctx, "conn-pool-1", "deepseek/deepseek-chat", -60, 0); err != nil {
		t.Fatalf("expire canonical model lock: %v", err)
	}
	if err := repo.LockConnectionRateLimit(ctx, "conn-pool-1", past, 0, 0, ""); err != nil {
		t.Fatalf("expire account cooldown: %v", err)
	}
	if until := blockedFor(t, database, "conn-pool-1"); until.After(time.Now()) {
		t.Fatalf("park still in the future (%v) after the locks were expired", until)
	}

	rec3 := httptest.NewRecorder()
	h.handleMessagesComboFallback(context.Background(), rec3, translatedReq, comboModels, "fallback", false, comboID, 0)
	if rec3.Code != http.StatusOK {
		t.Fatalf("released account served status %d, want 200 (body %s)", rec3.Code, rec3.Body.String())
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("upstream received %d requests after release, want 2", got)
	}
}
