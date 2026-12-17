package dashboard

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"testing"
	"time"
)

// Per-provider spend budget (issue #2689), operator surface: the PUT accepts
// the cost-budget fields with the same merge semantics as the counts, and the
// GET carries the state the dispatch gate enforces so a dashboard that shows
// "approaching" and a gateway that warns cannot disagree.

type nodeCostBudgetView struct {
	CostLimitMicros   int64  `json:"costLimitMicros"`
	CostPeriod        string `json:"costPeriod"`
	CostAlertPct      int    `json:"costAlertPct"`
	CostHardCutoff    bool   `json:"costHardCutoff"`
	BudgetSpendMicros int64  `json:"budgetSpendMicros"`
	BudgetStatus      string `json:"budgetStatus"`
	BudgetResetAt     string `json:"budgetResetAt"`
}

func TestUpdateProviderNodeLimits_CostBudgetRoundTrip(t *testing.T) {
	repo, cleanup := setupNodeTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	seedLimitNode(t, repo, "node-nara")

	// Spend the node 18% into the window first, so the PUT response — which
	// reports the state the dispatch gate enforces — reads "approaching".
	// A raw insert: this fixture's ledger predates the clientKey column the
	// repo writer names.
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, endpoint, promptTokens, completionTokens, cost, status, tokens)
		 VALUES (?, 'node-nara', 'glm-5.3', 'conn-1', 'sk-test', '/v1/chat/completions', 10, 5, 0.9, 'success', '{}')`,
		time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		t.Fatalf("seed ledger row: %v", err)
	}

	rec := nodeLimitsRequest(t, router, "PUT", "/api/provider-nodes/node-nara/limits",
		`{"costLimitMicros":5000000,"costPeriod":"daily","costAlertPct":10,"costHardCutoff":true}`)
	if rec.Code != 200 {
		t.Fatalf("PUT cost budget = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}

	var out struct {
		Limits nodeCostBudgetView `json:"limits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	v := out.Limits
	if v.CostLimitMicros != 5_000_000 || v.CostPeriod != "daily" || v.CostAlertPct != 10 || !v.CostHardCutoff {
		t.Fatalf("PUT response limits = %+v, want the saved cost budget", v)
	}
	if v.BudgetStatus != "approaching" {
		t.Errorf("budgetStatus = %q, want approaching (spend %d of 5000000 at 10%%)", v.BudgetStatus, v.BudgetSpendMicros)
	}
	if v.BudgetSpendMicros != 900_000 {
		t.Errorf("budgetSpendMicros = %d, want 900000", v.BudgetSpendMicros)
	}
	if v.BudgetResetAt == "" {
		t.Error("budgetResetAt is empty; the operator cannot see when the window rolls")
	}

	// The list endpoint carries the same state, so the node page needs no
	// second call to show it.
	rec = nodeLimitsRequest(t, router, "GET", "/api/provider-nodes", "")
	if rec.Code != 200 {
		t.Fatalf("GET nodes = %d (body: %s)", rec.Code, rec.Body.String())
	}
	var list struct {
		Nodes []struct {
			ID     string             `json:"id"`
			Limits nodeCostBudgetView `json:"limits"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	var found bool
	for _, n := range list.Nodes {
		if n.ID != "node-nara" {
			continue
		}
		found = true
		if n.Limits.CostLimitMicros != 5_000_000 || n.Limits.BudgetStatus != "approaching" {
			t.Fatalf("list limits = %+v, want the budget and its enforced state", n.Limits)
		}
	}
	if !found {
		t.Fatal("list response has no node-nara entry")
	}

	// The stored policy reads back through the repo with the same numbers.
	stored, err := repo.GetProviderLimits(context.Background(), "node-nara")
	if err != nil {
		t.Fatalf("GetProviderLimits: %v", err)
	}
	if stored.CostLimitMicros != 5_000_000 || stored.CostPeriod != "daily" || !stored.CostHardCutoff {
		t.Fatalf("stored limits = %+v, want the cost budget persisted", stored)
	}
}

func TestUpdateProviderNodeLimits_CostBudgetMergeAndValidation(t *testing.T) {
	repo, cleanup := setupNodeTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	seedLimitNode(t, repo, "node-nara")

	// An omitted field keeps its stored value; an explicit 0 clears it.
	if rec := nodeLimitsRequest(t, router, "PUT", "/api/provider-nodes/node-nara/limits",
		`{"costLimitMicros":2500000,"costPeriod":"weekly"}`); rec.Code != 200 {
		t.Fatalf("first PUT = %d (body: %s)", rec.Code, rec.Body.String())
	}
	if rec := nodeLimitsRequest(t, router, "PUT", "/api/provider-nodes/node-nara/limits",
		`{"costAlertPct":75}`); rec.Code != 200 {
		t.Fatalf("second PUT = %d (body: %s)", rec.Code, rec.Body.String())
	}
	stored, err := repo.GetProviderLimits(context.Background(), "node-nara")
	if err != nil {
		t.Fatalf("GetProviderLimits: %v", err)
	}
	if stored.CostLimitMicros != 2_500_000 || stored.CostPeriod != "weekly" || stored.CostAlertPct != 75 {
		t.Fatalf("merged limits = %+v, want the earlier ceiling kept", stored)
	}
	if rec := nodeLimitsRequest(t, router, "PUT", "/api/provider-nodes/node-nara/limits",
		`{"costLimitMicros":0,"costPeriod":"","costAlertPct":0}`); rec.Code != 200 {
		t.Fatalf("clearing PUT = %d (body: %s)", rec.Code, rec.Body.String())
	}
	if stored, _ = repo.GetProviderLimits(context.Background(), "node-nara"); stored.CostLimitMicros != 0 || stored.CostPeriod != "" {
		t.Fatalf("cleared limits = %+v, want an unarmed budget", stored)
	}

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"negative ceiling", `{"costLimitMicros":-1}`, "costLimitMicros"},
		{"unknown period", `{"costPeriod":"yearly"}`, "costPeriod"},
		{"alert over 100", `{"costAlertPct":150}`, "costAlertPct"},
	} {
		rec := nodeLimitsRequest(t, router, "PUT", "/api/provider-nodes/node-nara/limits", tc.body)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: PUT = %d %s, want 400 naming %s", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

func TestUpdateProviderNodeLimits_UnarmedBudgetHasNoBudgetState(t *testing.T) {
	repo, cleanup := setupNodeTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)
	seedLimitNode(t, repo, "node-nara")

	rec := nodeLimitsRequest(t, router, "PUT", "/api/provider-nodes/node-nara/limits", `{"rpm":60}`)
	if rec.Code != 200 {
		t.Fatalf("PUT = %d (body: %s)", rec.Code, rec.Body.String())
	}
	var out struct {
		Limits nodeCostBudgetView `json:"limits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Limits.BudgetStatus != "" {
		t.Fatalf("unarmed node budgetStatus = %q, want absent", out.Limits.BudgetStatus)
	}
}
