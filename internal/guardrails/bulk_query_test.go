package guardrails

import (
	"context"
	"testing"
)

// bulkCapableStore is a counting store that implements the optional bulk
// capability, so the query count is observable.
type bulkCapableStore struct {
	perScopeCalls int
	bulkCalls     int
	rows          map[scopeKey][]policy
}

func (s *bulkCapableStore) ListGuardrailPolicies(scope, scopeID string) ([]policy, error) {
	s.perScopeCalls++
	return s.rows[scopeKey{Scope: scope, ScopeID: scopeID}], nil
}

func (s *bulkCapableStore) ListAllGuardrailPolicies(ctx context.Context) (map[scopeKey][]policy, error) {
	s.bulkCalls++
	return s.rows, nil
}

func TestResolveUsesOneBulkQueryForTheWholeChain(t *testing.T) {
	store := &bulkCapableStore{rows: map[scopeKey][]policy{
		{Scope: string(ScopeGlobal), ScopeID: ""}:          {policy{Config: `{"detectors":["email"]}`}},
		{Scope: string(ScopeProvider), ScopeID: "mock"}:    {policy{Config: `{"detectors":["ssn"],"action":"block"}`}},
		{Scope: string(ScopeModel), ScopeID: "mock-model"}: {policy{Config: `{"detectors":["phone"],"action":"mask"}`}},
	}}

	target := Target{Provider: "mock", Model: "mock-model", APIKeyID: "key-1"}
	engine, err := Resolve(store, target)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if engine == nil {
		t.Fatalf("no engine resolved for a target with policies")
	}
	if store.bulkCalls != 1 {
		t.Errorf("bulk queries = %d, want 1 for the whole chain", store.bulkCalls)
	}
	if store.perScopeCalls != 0 {
		t.Errorf("per-scope queries = %d, want 0 — the bulk read should answer the whole chain", store.perScopeCalls)
	}
}

// TestResolveWithoutTheBulkCapabilityStillWorks keeps the fallback: a store that
// does not implement the optional interface is resolved one scope at a time,
// which is what the test fakes and any external store get.
type perScopeOnlyStore struct {
	calls int
	rows  map[scopeKey][]policy
}

func (s *perScopeOnlyStore) ListGuardrailPolicies(scope, scopeID string) ([]policy, error) {
	s.calls++
	return s.rows[scopeKey{Scope: scope, ScopeID: scopeID}], nil
}

func TestResolveWithoutTheBulkCapabilityStillWorks(t *testing.T) {
	store := &perScopeOnlyStore{rows: map[scopeKey][]policy{
		{Scope: string(ScopeGlobal), ScopeID: ""}: {policy{Config: `{"detectors":["email"]}`}},
	}}
	engine, err := Resolve(store, Target{Provider: "mock", Model: "mock-model"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if engine == nil {
		t.Fatalf("no engine resolved")
	}
	// global + provider + model: three links in the chain, one query each.
	if store.calls != 3 {
		t.Errorf("per-scope queries = %d, want 3 (the chain's links)", store.calls)
	}
}

// TestBulkResolveMatchesPerScopeResolve is the equivalence proof: for the same
// rows and targets, the bulk path and the per-scope path resolve to the same
// detector set and action. Last-wins down the chain is the rule both must obey.
func TestBulkResolveMatchesPerScopeResolve(t *testing.T) {
	rows := map[scopeKey][]policy{
		{Scope: string(ScopeGlobal), ScopeID: ""}:          {policy{Config: `{"detectors":["email"],"action":"mask"}`}},
		{Scope: string(ScopeProvider), ScopeID: "mock"}:    {policy{Config: `{"detectors":["email","ssn"],"action":"block"}`}},
		{Scope: string(ScopeModel), ScopeID: "mock-model"}: {policy{Config: `{"detectors":["phone"],"action":"allow"}`}},
		// A row for a scope the chain never reaches must not affect resolution.
		{Scope: string(ScopeAPIKey), ScopeID: "other-key"}: {policy{Config: `{"detectors":["never"],"action":"block"}`}},
		// A malformed row must be skipped by both paths, not take the
		// resolution down.
		{Scope: string(ScopeProvider), ScopeID: "broken"}: {policy{Config: `not json`}},
	}

	bulkStore := &bulkCapableStore{rows: rows}
	perScopeStore := &perScopeOnlyStore{rows: rows}

	for _, target := range []Target{
		{},
		{Provider: "mock"},
		{Model: "mock-model"},
		{Provider: "mock", Model: "mock-model"},
		{Provider: "mock", Model: "mock-model", APIKeyID: "key-1"},
		{Provider: "broken"},
		{Provider: "mock", Model: "no-policy-here"},
	} {
		bulkEngine, err := Resolve(bulkStore, target)
		if err != nil {
			t.Fatalf("bulk resolve %+v: %v", target, err)
		}
		perScopeEngine, err := Resolve(perScopeStore, target)
		if err != nil {
			t.Fatalf("per-scope resolve %+v: %v", target, err)
		}
		if (bulkEngine == nil) != (perScopeEngine == nil) {
			t.Errorf("target %+v: bulk engine nil=%v, per-scope engine nil=%v", target, bulkEngine == nil, perScopeEngine == nil)
			continue
		}
		if bulkEngine == nil {
			continue
		}
		bulkDetectors, perScopeDetectors := bulkEngine.detectors, perScopeEngine.detectors
		if len(bulkDetectors) != len(perScopeDetectors) {
			t.Errorf("target %+v: detectors differ: %v vs %v", target, bulkDetectors, perScopeDetectors)
			continue
		}
		for i := range bulkDetectors {
			if bulkDetectors[i] != perScopeDetectors[i] {
				t.Errorf("target %+v: detector %d differs: %q vs %q", target, i, bulkDetectors[i], perScopeDetectors[i])
			}
		}
		if bulkEngine.action != perScopeEngine.action {
			t.Errorf("target %+v: action differs: %v vs %v", target, bulkEngine.action, perScopeEngine.action)
		}
	}
}
