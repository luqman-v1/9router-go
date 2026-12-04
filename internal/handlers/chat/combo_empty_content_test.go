package chat

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

// setupEmptyContentCombo seeds one deepseek connection and returns the handler,
// repo and database so a test can assert what the lock path wrote.
func setupEmptyContentCombo(t *testing.T) (*ChatHandler, *db.Repo, *sql.DB, func()) {
	t.Helper()
	database, cleanup := setupChatTestDB(t)
	dropSeededConn(t, database)
	if _, err := database.Exec(`DELETE FROM providerConnections WHERE id = 'conn-2'`); err != nil {
		t.Fatalf("drop seeded groq connection: %v", err)
	}
	seedConnDB(t, database, "deepseek", "conn-ec", "sk-ec", "https://mock.example.com/ec")

	repo := db.NewRepo(database)
	return NewChatHandler(repo), repo, database, cleanup
}

func connectionCooldownSet(t *testing.T, database *sql.DB, connID string) bool {
	t.Helper()
	var raw string
	if err := database.QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&raw); err != nil {
		t.Fatalf("read connection row: %v", err)
	}
	_, ok := db.ConnectionCooldownUntil(raw)
	return ok
}

// OmniRoute open-sse/services/combo/emptyContentRetry.ts (`332e93b95`) keeps a
// classified pre-output upstream fault out of the connection-cooldown path: the
// account never produced a verdict, so it must stay in rotation. A 502 carrying
// `error.code = "empty_content"` is that shape.
func TestComboLockRetryableEmptyContent502LeavesAccountInRotation(t *testing.T) {
	h, repo, database, cleanup := setupEmptyContentCombo(t)
	defer cleanup()

	var excludeIDs []string
	h.comboLockRetryable(context.Background(), &excludeIDs, "conn-ec", "deepseek", "deepseek-chat", &upstreamError{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(`{"error":{"code":"empty_content","message":"upstream produced no content"}}`),
	})

	locked, err := repo.IsConnectionModelLocked(context.Background(), "conn-ec", "deepseek-chat")
	if err != nil {
		t.Fatalf("IsConnectionModelLocked: %v", err)
	}
	if locked {
		t.Error("model locked after a 502 empty_content; the account is healthy and must stay in rotation")
	}
	if connectionCooldownSet(t, database, "conn-ec") {
		t.Error("account cooldown set after a 502 empty_content")
	}
	// The connection is excluded for the rest of this pass (so the turn does not
	// re-dial it), but it is not locked and not cooled: the next request can
	// select it again.
	if len(excludeIDs) != 1 || excludeIDs[0] != "conn-ec" {
		t.Errorf("excludeIDs = %v, want the connection excluded for this pass only", excludeIDs)
	}
}

// The readiness / early-EOF codes are the same class of verdict: the upstream
// accepted the request and then failed before its first token.
func TestComboLockRetryableReadiness502LeavesAccountInRotation(t *testing.T) {
	for _, code := range []string{"STREAM_READINESS_TIMEOUT", "STREAM_EARLY_EOF"} {
		t.Run(code, func(t *testing.T) {
			h, repo, database, cleanup := setupEmptyContentCombo(t)
			defer cleanup()

			var excludeIDs []string
			h.comboLockRetryable(context.Background(), &excludeIDs, "conn-ec", "deepseek", "deepseek-chat", &upstreamError{
				StatusCode: http.StatusBadGateway,
				Body:       []byte(`{"error":{"code":"` + code + `","message":"stream ended early"}}`),
			})

			locked, err := repo.IsConnectionModelLocked(context.Background(), "conn-ec", "deepseek-chat")
			if err != nil {
				t.Fatalf("IsConnectionModelLocked: %v", err)
			}
			if locked {
				t.Errorf("model locked after a 502 %s", code)
			}
			if connectionCooldownSet(t, database, "conn-ec") {
				t.Errorf("account cooldown set after a 502 %s", code)
			}
		})
	}
}

// An ordinary 502 is a verdict on the upstream and keeps its existing cooldown:
// the classification must not become a blanket exemption for the status.
func TestComboLockRetryableOrdinary502StillLocks(t *testing.T) {
	h, repo, database, cleanup := setupEmptyContentCombo(t)
	defer cleanup()

	var excludeIDs []string
	h.comboLockRetryable(context.Background(), &excludeIDs, "conn-ec", "deepseek", "deepseek-chat", &upstreamError{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(`{"error":{"message":"bad gateway","type":"upstream_error"}}`),
	})

	locked, err := repo.IsConnectionModelLocked(context.Background(), "conn-ec", "deepseek-chat")
	if err != nil {
		t.Fatalf("IsConnectionModelLocked: %v", err)
	}
	if !locked {
		t.Error("ordinary 502 no longer locks the model")
	}
	if !connectionCooldownSet(t, database, "conn-ec") {
		t.Error("ordinary 502 no longer sets the account cooldown")
	}
	if len(excludeIDs) != 1 {
		t.Errorf("excludeIDs = %v, want the connection excluded after a lock", excludeIDs)
	}
}

// A local refusal (our own admission control) must keep its existing handling:
// excluded for the pass, never cooled.
func TestComboLockRetryableLocalRefusalStillSkipsCooldown(t *testing.T) {
	h, repo, database, cleanup := setupEmptyContentCombo(t)
	defer cleanup()

	var excludeIDs []string
	h.comboLockRetryable(context.Background(), &excludeIDs, "conn-ec", "deepseek", "deepseek-chat", &upstreamError{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(`{"error":{"code":"empty_content"}}`),
		Local:      true,
	})

	if locked, _ := repo.IsConnectionModelLocked(context.Background(), "conn-ec", "deepseek-chat"); locked {
		t.Error("local refusal locked the model")
	}
	if connectionCooldownSet(t, database, "conn-ec") {
		t.Error("local refusal set the account cooldown")
	}
	if len(excludeIDs) != 1 || excludeIDs[0] != "conn-ec" {
		t.Errorf("excludeIDs = %v, want the connection excluded for this pass", excludeIDs)
	}
}

// The same contract on the single-provider path: a classified pre-output fault
// must not cool the account, while an ordinary 502 still does.
func TestAccountFallbackEmptyContent502LeavesAccountInRotation(t *testing.T) {
	h, repo, database, cleanup := setupEmptyContentCombo(t)
	defer cleanup()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"code":"empty_content","message":"upstream produced no content"}}`))
	}))
	defer upstream.Close()

	if _, err := database.Exec(`UPDATE providerConnections SET data = ? WHERE id = 'conn-ec'`,
		`{"apiKey":"sk-ec","baseUrl":"`+upstream.URL+`"}`); err != nil {
		t.Fatalf("point connection at the fake upstream: %v", err)
	}

	err := h.handleAccountFallback(context.Background(), httptest.NewRecorder(), "deepseek", "deepseek-chat", "", []byte(`{"messages":[{"role":"user","content":"hi"}]}`), false, false, "/v1/chat/completions")
	if err == nil {
		t.Fatal("handleAccountFallback = nil, want the upstream failure")
	}

	if locked, _ := repo.IsConnectionModelLocked(context.Background(), "conn-ec", "deepseek-chat"); locked {
		t.Error("model locked after a 502 empty_content on the single-provider path")
	}
	if connectionCooldownSet(t, database, "conn-ec") {
		t.Error("account cooldown set after a 502 empty_content on the single-provider path")
	}
}

// The repeat pass is the retry budget for a fully-failed combo. A classified
// pre-output fault leaves no Retry-After behind, so the pass must not be
// repeated: the budget is only spent when an upstream named a window.
func TestComboPassRetryWaitEmptyContentDoesNotSpendBudget(t *testing.T) {
	var p passRetry
	p.note(&upstreamError{
		StatusCode: http.StatusBadGateway,
		Body:       []byte(`{"error":{"code":"empty_content","message":"upstream produced no content"}}`),
	})

	if got := p.wait(); got != 0 {
		t.Errorf("pass wait = %v, want 0 (no repeat pass without an upstream window)", got)
	}
	if p.rateLimited {
		t.Error("a 502 empty_content must not be recorded as a rate limit")
	}
}

// A 429 keeps its repeat pass: the classification above is scoped to the
// pre-output 502 shapes and must not touch rate-limit behavior.
func TestComboPassRetryWaitRateLimitStillSpendsBudget(t *testing.T) {
	var p passRetry
	p.note(&upstreamError{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"1"}},
		Body:       []byte(`{"error":{"message":"rate limit exceeded","type":"rate_limit_error"}}`),
	})

	if !p.rateLimited {
		t.Fatal("a 429 must be recorded as a rate limit")
	}
	if got := p.wait(); got <= 0 {
		t.Errorf("pass wait = %v, want a bounded repeat pass", got)
	}
}
