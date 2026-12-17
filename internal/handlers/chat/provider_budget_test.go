package chat

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// Per-provider spend budget (issue #2689), request side. The budget is the
// third node-state fact beside the contract expiry and the lifetime token
// quota: a hard cutoff excludes the node (402 once no candidate is left), a
// soft ceiling only warns on the response the node serves.

func seedProviderBudgetSpend(t *testing.T, repo *db.Repo, provider string, cost float64, prompt, completion int) {
	t.Helper()
	if err := repo.InsertUsageHistory(
		provider, "glm-5.3", "conn-1", "sk-test", "/v1/chat/completions",
		prompt, completion, cost, "success", prompt+completion, "", "",
	); err != nil {
		t.Fatalf("InsertUsageHistory: %v", err)
	}
}

func TestAcquireProviderAttempt_BudgetHardCutoffRefusesWith402(t *testing.T) {
	handler, repo := newProviderLimitHandler(t)
	seedLimitedProviderNode(t, repo, "node-nara", db.ProviderLimits{
		CostLimitMicros: 1_000_000,
		CostPeriod:      "daily",
		CostHardCutoff:  true,
	})
	seedProviderBudgetSpend(t, repo, "node-nara", 1.0, 10, 5) // at the ceiling
	ctx := withProviderLimitState(context.Background())

	_, err := handler.acquireProviderAttempt(ctx, "node-nara", "glm-5.3", "conn-1", []byte(`{}`))
	if err == nil {
		t.Fatal("a node at its hard-cutoff budget was admitted")
	}
	var ue *upstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("refusal = %T, want something errors.As reads as *upstreamError", err)
	}
	if ue.StatusCode != 402 {
		t.Errorf("refusal status = %d, want 402", ue.StatusCode)
	}
	body := string(ue.Body)
	for _, want := range []string{"node-nara", `"reason":"budget"`, "provider_budget_exhausted", `"limitMicros":1000000`} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal body misses %s: %s", want, body)
		}
	}
	attempt, ok := providerLimitRefusal(err)
	if !ok || attempt.Axis != axisBudget || attempt.LimitMicros != 1_000_000 {
		t.Fatalf("attempt = %+v ok=%v, want the budget axis", attempt, ok)
	}
	if attempt.RetryAfter < 1 {
		t.Errorf("retryAfter = %d, want the seconds until the daily window rolls", attempt.RetryAfter)
	}
}

func TestAcquireProviderAttempt_BudgetSoftCeilingServesWithAlertHeader(t *testing.T) {
	handler, repo := newProviderLimitHandler(t)
	seedLimitedProviderNode(t, repo, "node-nara", db.ProviderLimits{
		CostLimitMicros: 1_000_000,
		CostPeriod:      "daily",
		CostAlertPct:    50,
	})
	seedProviderBudgetSpend(t, repo, "node-nara", 0.6, 10, 5) // 60%: past the threshold, under the ceiling
	ctx := withProviderLimitState(context.Background())

	slot, err := handler.acquireProviderAttempt(ctx, "node-nara", "glm-5.3", "conn-1", []byte(`{}`))
	if err != nil {
		t.Fatalf("a node under its soft ceiling was refused: %v", err)
	}
	if slot != nil {
		slot.Release()
	}

	rec := httptest.NewRecorder()
	writeProviderBudgetAlert(rec, ctx, "node-nara")
	if got := rec.Header().Get("X-Budget-Status"); got != "approaching" {
		t.Errorf("X-Budget-Status = %q, want approaching", got)
	}

	// A provider without an armed budget must not label its response.
	rec = httptest.NewRecorder()
	writeProviderBudgetAlert(rec, ctx, "node-unrelated")
	if rec.Header().Get("X-Budget-Status") != "" {
		t.Errorf("unarmed provider set X-Budget-Status = %q", rec.Header().Get("X-Budget-Status"))
	}
}

func TestAcquireProviderAttempt_BudgetUnderThresholdIsInvisible(t *testing.T) {
	handler, repo := newProviderLimitHandler(t)
	seedLimitedProviderNode(t, repo, "node-nara", db.ProviderLimits{
		CostLimitMicros: 1_000_000,
		CostPeriod:      "daily",
		CostAlertPct:    50,
	})
	seedProviderBudgetSpend(t, repo, "node-nara", 0.1, 10, 5)
	ctx := withProviderLimitState(context.Background())

	slot, err := handler.acquireProviderAttempt(ctx, "node-nara", "glm-5.3", "conn-1", []byte(`{}`))
	if err != nil {
		t.Fatalf("under-threshold node was refused: %v", err)
	}
	if slot != nil {
		slot.Release()
	}
	rec := httptest.NewRecorder()
	writeProviderBudgetAlert(rec, ctx, "node-nara")
	if rec.Header().Get("X-Budget-Status") != "" {
		t.Errorf("under-threshold node set X-Budget-Status = %q", rec.Header().Get("X-Budget-Status"))
	}
}

func TestAcquireProviderAttempt_BudgetReadFailureFailsOpen(t *testing.T) {
	handler, repo := newProviderLimitHandler(t)
	seedLimitedProviderNode(t, repo, "node-nara", db.ProviderLimits{
		CostLimitMicros: 1,
		CostPeriod:      "daily",
		CostHardCutoff:  true,
	})
	// A storage blip must not lock a node out of a service it has always been
	// able to call: with the database unreadable the policy reads as unlimited
	// and the spend reads as zero, so the attempt is admitted.
	if err := repo.RawDB().Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	ctx := withProviderLimitState(context.Background())

	slot, err := handler.acquireProviderAttempt(ctx, "node-nara", "glm-5.3", "conn-1", []byte(`{}`))
	if err != nil {
		t.Fatalf("a failed budget read locked the node out: %v", err)
	}
	if slot != nil {
		slot.Release()
	}
}

func TestProviderNodeVerdict_BudgetWindowFloorsTheRead(t *testing.T) {
	handler, repo := newProviderLimitHandler(t)
	seedLimitedProviderNode(t, repo, "node-nara", db.ProviderLimits{
		CostLimitMicros: 1_000_000,
		CostPeriod:      "daily",
	})
	// Spend recorded outside today's window must not count against it.
	ts := time.Now().UTC().Add(-25 * time.Hour).Format(time.RFC3339)
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
		 VALUES (?, 'node-nara', 'glm-5.3', 'conn-1', 'sk-test', '/v1/chat/completions', 0, 0, 5.0, 'success', '{}')`,
		ts,
	); err != nil {
		t.Fatalf("seed old spend: %v", err)
	}
	ctx := withProviderLimitState(context.Background())

	slot, err := handler.acquireProviderAttempt(ctx, "node-nara", "glm-5.3", "conn-1", []byte(`{}`))
	if err != nil {
		t.Fatalf("yesterday's spend refused today's request: %v", err)
	}
	if slot != nil {
		slot.Release()
	}
}
