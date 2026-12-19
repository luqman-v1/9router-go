//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/keikey"
)

// The temporary budget top-up (#2723), end to end: a key over its $1 base
// budget is served while the raise is inside its window (the gate sees the
// raised cap through the same resolved policy), and refused with the BASE cap
// in the headers once the expiry has passed — the raise reverts at read time,
// the base budget is stored untouched, and the spend made during the raise
// still counts (the ledger rows are the same ones the base budget sums).
func TestTempBudgetRaiseWindowAndRevert(t *testing.T) {
	env := newEnv(t)
	upstream := env.NewUpstream(t, chatCompletionResponder())
	env.AddConnection(t, "conn-tempbudget", "deepseek", "DeepSeek TempBudget", upstream, "sk-upstream")

	if err := env.Repo.CreateApiKey("tempbudget", "«redacted:sk-…»", "TempBudget Key", ""); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	if err := env.Repo.SetApiKeyPeriodBudget("tempbudget", 1_000_000, 0, "monthly", 0, true); err != nil {
		t.Fatalf("SetApiKeyPeriodBudget: %v", err)
	}
	// $2 already spent against a $1 base ceiling: over the base, under the
	// raised cap of $5.
	if err := env.Repo.InsertUsageHistory("deepseek", "deepseek-chat", "conn-tempbudget",
		"sk-upstream", "/v1/chat/completions", 100000, 50000, 2.0, "success", 150000, "{}", "{}",
		handlerutil.MaskAPIKey("«redacted:sk-…»")); err != nil {
		t.Fatalf("seed usage history: %v", err)
	}
	if err := env.Repo.SetApiKeyTempBudget("tempbudget", 4_000_000,
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatalf("SetApiKeyTempBudget: %v", err)
	}
	// The test writes through the repo, bypassing the dashboard handler that
	// would invalidate the auth cache (5s TTL) on a policy write. Mirror that
	// invalidation so the next request resolves the raise.
	keikey.DefaultAuthCache().InvalidateByID("tempbudget")

	res := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey("«redacted:sk-…»"))
	if res.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200 inside the raise window (body: %s)", res.Status, truncate(res.Body))
	}
	if hits := upstream.Count(); hits != 1 {
		t.Errorf("upstream received %d requests, want 1 inside the raise window", hits)
	}

	// After the expiry the same request is refused by the untouched base
	// ceiling, and the header machinery reports that base cap in force.
	if err := env.Repo.SetApiKeyTempBudget("tempbudget", 4_000_000, "2020-01-01T00:00:00Z"); err != nil {
		t.Fatalf("expire SetApiKeyTempBudget: %v", err)
	}
	keikey.DefaultAuthCache().InvalidateByID("tempbudget")
	res = env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey("«redacted:sk-…»"))
	if res.Status != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402 after the expiry (body: %s)", res.Status, truncate(res.Body))
	}
	// The ledger gained one settled turn during the raise; the refusal reads
	// the spend that still counts.
	if got := res.Header.Get("X-Budget-Limit"); got != "1.00" {
		t.Errorf("X-Budget-Limit = %q, want 1.00 (the base cap is back in force)", got)
	}
}
