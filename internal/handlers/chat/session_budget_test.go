package chat

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
	"9router/proxy/internal/pricing"
	"9router/proxy/internal/translator"
)

// Per-session budget and iteration caps (#2721, LiteLLM's
// max_budget_per_session / max_iterations). The db-level tests pin the
// columns; these pin the gate's verdicts and the wiring that charges the
// settled cost from logUsage.

func sessionGateCtx(ctx context.Context, key *models.APIKey, sessionID string) context.Context {
	ctx = db.WithRequestSettings(ctx)
	if key != nil {
		ctx = context.WithValue(ctx, middleware.ApiKeyContextKey, key)
	}
	return handlerutil.WithSessionID(ctx, sessionID)
}

func sessionGateRequest() *http.Request {
	return httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
}

// TestSessionGateRefusesAtIterationCap pins the 429 shape: a session at its
// iteration ceiling is refused with the insufficient_quota envelope the
// lifetime token quota uses, and the refusal is stable because a refused
// check never charges.
func TestSessionGateRefusesAtIterationCap(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	h := NewChatHandler(repo)
	key := &models.APIKey{ID: "k1", Key: "sk-sesscap...0001", IsActive: 1, MaxIterations: 2}
	ctx := sessionGateCtx(context.Background(), key, "sess-iter")

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		if h.enforceSessionCaps(rec, sessionGateRequest(), ctx) {
			t.Fatalf("admission %d refused, want admitted", i+1)
		}
	}
	rec := httptest.NewRecorder()
	if !h.enforceSessionCaps(rec, sessionGateRequest(), ctx) {
		t.Fatal("session at its iteration cap must refuse the request")
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("X-Session-Iteration-Limit"); got != "2" {
		t.Errorf("X-Session-Iteration-Limit = %q, want 2", got)
	}
	if got := rec.Header().Get("X-Session-Iteration-Used"); got != "2" {
		t.Errorf("X-Session-Iteration-Used = %q, want 2", got)
	}
	if body := rec.Body.String(); !strings.Contains(body, "insufficient_quota") {
		t.Errorf("body = %s, want the insufficient_quota envelope", body)
	}

	// A retry is refused again with the same numbers: the cap did not move.
	retry := httptest.NewRecorder()
	if !h.enforceSessionCaps(retry, sessionGateRequest(), ctx) {
		t.Fatal("retry after refusal must refuse again")
	}
	if retry.Code != http.StatusTooManyRequests {
		t.Errorf("retry status = %d, want 429", retry.Code)
	}
}

// TestSessionGateRefusesAtSpendCap pins the 402 shape: the key budget's
// header vocabulary, with the in-flight holds counted beside the settled
// counter — a hold on the session dimension is spend the ledger has not
// settled yet, exactly as the reservation registry promises.
func TestSessionGateRefusesAtSpendCap(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	h := NewChatHandler(repo)
	key := &models.APIKey{ID: "k1", Key: "sk-sesscap...0002", IsActive: 1, MaxBudgetPerSession: 1_000_000}
	ctx := sessionGateCtx(context.Background(), key, "sess-spend")

	budget.ChargeSession(key.Key, "sess-spend", 600_000)
	dim := budget.SessionDim(key.Key, "sess-spend")
	hold := budget.Reserve([]string{dim}, 500_000) // a turn still in flight
	defer budget.Settle(hold)

	rec := httptest.NewRecorder()
	if !h.enforceSessionCaps(rec, sessionGateRequest(), ctx) {
		t.Fatal("settled 600k + held 500k >= 1M cap must refuse")
	}
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", rec.Code)
	}
	if got := rec.Header().Get("X-Budget-Limit"); got != "1.00" {
		t.Errorf("X-Budget-Limit = %q, want 1.00", got)
	}
	if got := rec.Header().Get("X-Budget-Spent"); got != "0.60" {
		t.Errorf("X-Budget-Spent = %q, want 0.60", got)
	}

	// The hold releases, the next turn is measured on settled spend alone.
	budget.Settle(hold)
	rec = httptest.NewRecorder()
	if h.enforceSessionCaps(rec, sessionGateRequest(), ctx) {
		t.Fatal("600k settled under a 1M cap must be admitted once the hold released")
	}
}

// TestSessionGateInertWithoutCaps pins the pass-through shapes: an
// uncapped key, a capped key with no session identity and a keyless caller
// are all admitted — existing behavior byte-identical for every caller that
// never opted in.
func TestSessionGateInertWithoutCaps(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	h := NewChatHandler(repo)
	uncapped := &models.APIKey{ID: "k1", Key: "sk-sesscap...0003", IsActive: 1}
	capped := &models.APIKey{ID: "k2", Key: "sk-sesscap...0004", IsActive: 1, MaxIterations: 5}

	cases := []struct {
		name string
		key  *models.APIKey
		sess string
	}{
		{"uncapped_key", uncapped, "sess-x"},
		{"capped_key_no_session", capped, ""},
		{"keyless_caller", nil, "sess-x"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		if h.enforceSessionCaps(rec, sessionGateRequest(), sessionGateCtx(context.Background(), tc.key, tc.sess)) {
			t.Errorf("%s: gate refused, want admitted", tc.name)
		}
	}
}

// TestSessionGateRequiresSessionID pins the opt-in attribution toggle
// (LiteLLM's require_trace_id): a key that demands a session id refuses a
// request that carries none with 400, before anything else runs.
func TestSessionGateRequiresSessionID(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	h := NewChatHandler(repo)
	key := &models.APIKey{ID: "k1", Key: "sk-sesscap...0005", IsActive: 1, RequireSessionID: true}

	rec := httptest.NewRecorder()
	if !h.enforceSessionCaps(rec, sessionGateRequest(), sessionGateCtx(context.Background(), key, "")) {
		t.Fatal("a require-session-id key must refuse a sessionless request")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}

	// A request that does carry one passes the toggle.
	rec = httptest.NewRecorder()
	if h.enforceSessionCaps(rec, sessionGateRequest(), sessionGateCtx(context.Background(), key, "sess-ok")) {
		t.Error("a require-session-id key must admit a request that carries one")
	}
}

// TestLogUsageChargesSessionBudget pins the settled-side wiring: a served
// turn's priced cost lands on the session counter of the key the turn was
// attributed to, so the next request's gate measures it.
func TestLogUsageChargesSessionBudget(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	handler := NewChatHandler(db.NewRepo(database))

	key := &models.APIKey{ID: "k1", Key: "sk-" + "livekey000000000000000000", IsActive: 1, MaxBudgetPerSession: 5_000_000}
	ctx := sessionGateCtx(context.Background(), key, "sess-charge")

	want := pricing.EstimateCost("deepseek", "deepseek-chat", pricing.TokenCounts{PromptTokens: 1000, CompletionTokens: 500})
	if want <= 0 {
		t.Fatal("test prerequisite: the fixture model must be priceable")
	}
	handler.LogUsage(ctx,
		&UsageLogInfo{Provider: "deepseek", Model: "deepseek-chat", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 1000, CompletionTokens: 500},
		42, []byte(`{"model":"deepseek-chat","messages":[]}`), nil,
	)

	if got := budget.SessionUsageFor(key.Key, "sess-charge"); got.Micros != int64(math.Round(want*1e6)) {
		t.Errorf("session charge = %d micros, want %d (the turn's priced cost)", got.Micros, int64(math.Round(want*1e6)))
	}
	// An uncapped key charges nothing: the counter only exists for keys that
	// read it.
	other := &models.APIKey{ID: "k2", Key: "sk-" + "otherkey000000000000000000", IsActive: 1}
	handler.LogUsage(sessionGateCtx(context.Background(), other, "sess-charge"),
		&UsageLogInfo{Provider: "deepseek", Model: "deepseek-chat", ConnectionID: "conn-1", Endpoint: "/v1/chat/completions"},
		&translator.OpenAIUsage{PromptTokens: 1000, CompletionTokens: 500},
		42, []byte(`{"model":"deepseek-chat","messages":[]}`), nil,
	)
	if got := budget.SessionUsageFor(other.Key, "sess-charge"); got.Micros != 0 {
		t.Errorf("uncapped key charged %d micros, want 0", got.Micros)
	}
}

// TestSessionIDFromBodyMetadata pins the LiteLLM metadata.session_id source:
// a client-named session id in the body's metadata object is the session
// identity when no header carried one, beside the Claude user_id shape the
// parser already reads.
func TestSessionIDFromBodyMetadata(t *testing.T) {
	if got := claudeSessionIDFromBody([]byte(`{"metadata":{"session_id":"sess-body"}}`)); got != "sess-body" {
		t.Errorf("metadata.session_id = %q, want sess-body", got)
	}
	// The Claude Code shape still parses, and wins nothing over an explicit
	// session_id in the same object.
	if got := claudeSessionIDFromBody([]byte(`{"metadata":{"user_id":"{\"session_id\":\"sess-xyz\"}"}}`)); got != "sess-xyz" {
		t.Errorf("claude user_id session = %q, want sess-xyz", got)
	}
	if got := claudeSessionIDFromBody([]byte(`{"metadata":{"user_id":"user_abc__account__sess-xyz","session_id":"sess-explicit"}}`)); got != "sess-explicit" {
		t.Errorf("explicit session_id = %q, want sess-explicit", got)
	}
	if got := claudeSessionIDFromBody([]byte(`{"metadata":{}}`)); got != "" {
		t.Errorf("no identity = %q, want empty", got)
	}
}
