package guardrails

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

// Target identifies what a request is headed for, used to pick the most
// specific matching policy.
type Target struct {
	Provider string
	Model    string
	APIKeyID string
}

// policy is the subset of a stored policy the resolver needs. Keeping the
// store an interface lets the engine and resolver be tested without a
// database, and keeps this package independent of the repository layer.
type policy struct {
	Config string
}

// PolicyStore is the repository capability the resolver needs.
type PolicyStore interface {
	ListGuardrailPolicies(scope, scopeID string) ([]policy, error)
}

// policyConfig is the JSON shape stored in guardrail_policies.config.
type policyConfig struct {
	Detectors      []string        `json:"detectors"`
	Action         string          `json:"action"`
	CustomPatterns []CustomPattern `json:"customPatterns,omitempty"`
}

// sqlPolicyStore adapts *sql.DB to PolicyStore.
type sqlPolicyStore struct{ db *sql.DB }

// ListGuardrailPolicies implements PolicyStore.
func (s sqlPolicyStore) ListGuardrailPolicies(scope, scopeID string) ([]policy, error) {
	ctx := context.Background()
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT config FROM guardrail_policies
		 WHERE tenant_id = 'default' AND scope = ? AND scope_id = ? AND enabled = ?
		 ORDER BY id`,
		scope, scopeID, true,
	)
	if err != nil {
		return nil, fmt.Errorf("guardrails: list policies: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []policy
	for rows.Next() {
		var p policy
		if err := rows.Scan(&p.Config); err != nil {
			return nil, fmt.Errorf("guardrails: scan policy: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("guardrails: read policies: %w", err)
	}
	return out, nil
}

// NewStore returns a PolicyStore backed directly by the database handle.
func NewStore(db *sql.DB) PolicyStore { return sqlPolicyStore{db: db} }

// scopeKey identifies one row of the scope chain.
type scopeKey struct {
	Scope   string
	ScopeID string
}

// allPolicies is the optional bulk capability a store may implement. Resolving
// one target walks the scope chain, and the per-scope store pays one round-trip
// per link in it — three for a request carrying a provider and a model. The bulk
// shape reads every enabled policy in one statement and answers the same chain
// from memory.
//
// It is optional so the existing stores and the test fakes keep working: a store
// that does not implement it is resolved one scope at a time, exactly as before.
type allPolicies interface {
	ListAllGuardrailPolicies(ctx context.Context) (map[scopeKey][]policy, error)
}

// ListAllGuardrailPolicies reads every enabled policy in one statement, grouped
// by the scope the resolver walks.
func (s sqlPolicyStore) ListAllGuardrailPolicies(ctx context.Context) (map[scopeKey][]policy, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT scope, scope_id, config FROM guardrail_policies
		 WHERE tenant_id = 'default' AND enabled = ?
		 ORDER BY id`,
		true,
	)
	if err != nil {
		return nil, fmt.Errorf("guardrails: list all policies: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[scopeKey][]policy)
	for rows.Next() {
		var key scopeKey
		var p policy
		if err := rows.Scan(&key.Scope, &key.ScopeID, &p.Config); err != nil {
			return nil, fmt.Errorf("guardrails: scan all policies: %w", err)
		}
		out[key] = append(out[key], p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("guardrails: read all policies: %w", err)
	}
	return out, nil
}

// scopeChain lists the scopes to consult, least specific first. The last
// non-empty result wins, which is what "most specific overrides" means in
// practice: a model policy can narrow a global one.
func scopeChain(t Target) []struct {
	Scope   string
	ScopeID string
} {
	chain := []struct {
		Scope   string
		ScopeID string
	}{{string(ScopeGlobal), ""}}
	if t.Provider != "" {
		chain = append(chain, struct {
			Scope   string
			ScopeID string
		}{string(ScopeProvider), t.Provider})
	}
	if t.Model != "" {
		chain = append(chain, struct {
			Scope   string
			ScopeID string
		}{string(ScopeModel), t.Model})
	}
	if t.APIKeyID != "" {
		chain = append(chain, struct {
			Scope   string
			ScopeID string
		}{string(ScopeAPIKey), t.APIKeyID})
	}
	return chain
}

// Resolve returns the engine that applies to this target, or nil when no policy
// enables anything.
//
// Resolution is last-wins down the chain, and a more specific policy replaces a
// broader one outright rather than merging into it — an operator who narrows a
// global policy for one model should not have to restate every detector.
func Resolve(store PolicyStore, t Target) (*Engine, error) {
	return resolve(store, t)
}

// resolveMemoKey types the context key that carries this request's policy
// resolution memo.
type resolveMemoKey struct{}

// resolveMemo caches resolved engines per target for one request. The outbound
// tap resolves once per failover attempt, and every resolution ran one query
// per scope in the chain; the target does not change between attempts of one
// request, so one memo entry per distinct target collapses those to a single
// resolution per request. A fresh request gets a fresh context, so a policy
// the dashboard writes between requests is never served stale.
type resolveMemo struct {
	m map[Target]resolveResult
}

type resolveResult struct {
	engine *Engine
	err    error
}

// WithResolveMemo returns ctx carrying an empty resolution memo. It is
// idempotent: installing it over a context that already carries one returns
// the context unchanged, so the router-level middleware and the chat handler
// share one memo.
func WithResolveMemo(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(resolveMemoKey{}).(*resolveMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, resolveMemoKey{}, &resolveMemo{m: make(map[Target]resolveResult)})
}

// ResolveForRequest is Resolve with a per-request memo: the first call for a
// target queries the store, later calls for the same target in the same request
// reuse the result (including a nil engine — an install with no policies must
// not re-query on every failover attempt). Without a memo on the context it
// behaves exactly like Resolve.
func ResolveForRequest(ctx context.Context, store PolicyStore, t Target) (*Engine, error) {
	memo, ok := ctx.Value(resolveMemoKey{}).(*resolveMemo)
	if !ok || memo == nil {
		return resolve(store, t)
	}
	if res, ok := memo.m[t]; ok {
		return res.engine, res.err
	}
	engine, err := resolve(store, t)
	memo.m[t] = resolveResult{engine: engine, err: err}
	return engine, err
}

// ErrNoPolicyStore is returned when a caller asks for a policy with no store to
// read one from. It is an error rather than a panic so a missing dependency fails
// a request instead of taking the gateway down.
var ErrNoPolicyStore = errors.New("no guardrail policy store is configured")

func resolve(store PolicyStore, t Target) (*Engine, error) {
	// A nil store has no policies, so there is nothing to resolve. Returning the
	// error rather than dereferencing the store keeps a caller that has not
	// wired a store — a test, or a build with the feature off — from taking the
	// whole gateway down over a missing dependency.
	if store == nil {
		return nil, ErrNoPolicyStore
	}
	chain := scopeChain(t)

	// One statement for the whole chain when the store can answer that shape.
	var bulk map[scopeKey][]policy
	if all, ok := store.(allPolicies); ok {
		var err error
		if bulk, err = all.ListAllGuardrailPolicies(context.Background()); err != nil {
			return nil, err
		}
	}
	policiesFor := func(sc struct {
		Scope   string
		ScopeID string
	}) ([]policy, error) {
		if bulk != nil {
			return bulk[scopeKey{Scope: sc.Scope, ScopeID: sc.ScopeID}], nil
		}
		return store.ListGuardrailPolicies(sc.Scope, sc.ScopeID)
	}

	var resolved *policyConfig
	for _, sc := range chain {
		policies, err := policiesFor(sc)
		if err != nil {
			return nil, err
		}
		if len(policies) == 0 {
			continue
		}
		for _, p := range policies {
			cfg, err := parsePolicyConfig(p.Config)
			if err != nil {
				// A malformed row must not take the whole gateway's traffic
				// down with it; skip it and keep the last good resolution.
				continue
			}
			if len(cfg.Detectors) == 0 && len(cfg.CustomPatterns) == 0 {
				continue
			}
			resolved = cfg
		}
	}
	if resolved == nil {
		return nil, nil
	}
	return NewEngineWithCustom(resolved.Detectors, Action(resolved.Action), resolved.CustomPatterns), nil
}

func parsePolicyConfig(raw string) (*policyConfig, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("guardrails: empty policy config")
	}
	var cfg policyConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("guardrails: parse policy config: %w", err)
	}
	return &cfg, nil
}
