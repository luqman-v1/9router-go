package db

import (
	"context"
	"fmt"
	"strings"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
)

// Per-period budget spend (F-2).
//
// The lifetime token quota measures from a row-id high-water mark on the key
// row, because a lifetime sum never needs a window. A per-period budget does:
// it is the same ledger read bounded by a timestamp floor instead, which is
// what ResolveWindow produces for daily/weekly/monthly. "total" is the one
// period with no floor, and it reads the whole ledger exactly as the lifetime
// quota does.
//
// The attribution terms are the three the lifetime reader already matches —
// the client key's masked form in clientKey, plus the raw and masked
// spellings in apiKey — so a row written by the upstream Next.js dashboard
// counts here too rather than silently dropping out of the budget.
//
// Cost is converted to integer micros exactly once, here. usageHistory.cost
// is a float in USD; the engine that refuses a request compares integers, so
// no float reaches the decision.

// budgetSpendQuery sums cost and tokens for one key inside a window. The
// predicate is the same OR across clientKey and apiKey the token-quota reader
// uses, which idx_uh_clientkey_tok and idx_uh_apikey_tok answer; the timestamp
// floor is served by idx_uh_ts, so the statement is answered from indexes
// rather than a ledger scan.
const budgetSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?)`

// budgetSpendCarryoverQuery is the no-floor ("total" period) shape of the same
// sum with the ledger-prune carryover terms added (issue #2805): a prune
// deletes usageHistory rows older than retention and banks their spend in
// usageLedgerCarryover, so a total-period budget that read only live rows
// would be refunded by every prune. The carryover is keyed the way
// tokenUsageSince resolves it — by the key secret's own apiKeys row — and the
// micros travel as integers, so no float reaches the decision.
//
// Windowed floors do not take the carryover term. A carryover row is a lump
// covering everything older than the prune's cutoff; a window whose floor sits
// inside that range cannot be served exactly from it, and adding the whole
// lump would bill a daily/weekly/monthly budget for spend older than the
// window. The no-floor read is the one the lump answers exactly.
const budgetSpendCarryoverQuery = `SELECT
  (SELECT COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0)
     FROM usageHistory WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?))
  + COALESCE((SELECT costMicros FROM usageLedgerCarryover
               WHERE keyId = (SELECT id FROM apiKeys WHERE key = ? LIMIT 1)), 0),
  (SELECT COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
     FROM usageHistory WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?))
  + COALESCE((SELECT tokens FROM usageLedgerCarryover
               WHERE keyId = (SELECT id FROM apiKeys WHERE key = ? LIMIT 1)), 0)`

// budgetTagSpendQuery is the tag dimension of the same sum: the identical
// attribution predicate, narrowed to the rows that name the tag in the
// comma-joined normalized tags column. instr matches the exact ,tag, member
// with no wildcard semantics, so a tag spelling containing % or _ still
// measures itself and nothing else.
const budgetTagSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?)
  AND instr(',' || COALESCE(tags, '') || ',', ',' || ? || ',') > 0`

// providerBudgetSpendQuery sums cost and tokens for one provider node inside a
// window (issue #2689). The predicate is one equality on usageHistory.provider,
// which holds the providerNodes id the request resolved to — the same covering
// read idx_uh_prov_tok serves for the lifetime token quota, and the same
// cost-to-micros fold the key reader above performs.
const providerBudgetSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE provider = ?`

// providerBudgetSpendCarryoverQuery is the no-floor shape of the provider sum
// with the prune carryover added, mirroring budgetSpendCarryoverQuery for the
// node dimension: providerLedgerCarryover is keyed by the providerNodes id the
// ledger's provider column already holds, so the term is one primary-key hit.
// Windowed floors stay carryover-free for the lump reason recorded above.
const providerBudgetSpendCarryoverQuery = `SELECT
  (SELECT COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0)
     FROM usageHistory WHERE provider = ?)
  + COALESCE((SELECT costMicros FROM providerLedgerCarryover WHERE providerId = ?), 0),
  (SELECT COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
     FROM usageHistory WHERE provider = ?)
  + COALESCE((SELECT tokens FROM providerLedgerCarryover WHERE providerId = ?), 0)`

// budgetModelSpendQuery is the model dimension of the key sum (issue #2718):
// the identical attribution predicate, narrowed to the rows whose model is
// one of the spellings the request's model is known by. The ledger writes the
// bare resolved model id, while rows written before resolution — or by a
// caller spelling the provider prefix — carry the prefixed form, so both
// spellings pool into one sum and a budget cannot be dodged by respelling.
const budgetModelSpendQuery = `SELECT
  COALESCE(SUM(CAST(ROUND(COALESCE(cost, 0.0) * 1000000) AS INTEGER)), 0),
  COALESCE(SUM(COALESCE(promptTokens,0) + COALESCE(completionTokens,0)), 0)
FROM usageHistory
WHERE (clientKey = ? OR apiKey = ? OR apiKey = ?)`

// SpendForKeySince returns the key's cost and token spend since the given
// timestamp floor. An empty since reads the whole ledger, plus whatever a
// ledger prune carried over for the key — a total-period budget must not be
// refunded by the rows a prune deleted.
//
// A key with no history is zero spend, not an error — that is a fresh key.
func (r *Repo) SpendForKeySince(ctx context.Context, rawKey, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || rawKey == "" {
		return budget.Spend{}, nil
	}
	masked := handlerutil.MaskAPIKey(rawKey)
	query := budgetSpendQuery
	args := []any{masked, rawKey, masked}
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	} else {
		query = budgetSpendCarryoverQuery
		args = []any{masked, rawKey, masked, rawKey, masked, rawKey, masked, rawKey}
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for key: %w", err)
	}
	return s, nil
}

// SpendForProviderSince returns the node's cost and token spend since the
// given timestamp floor. An empty since reads the whole ledger plus the node's
// prune carryover, mirroring SpendForKeySince.
//
// A node with no history is zero spend, not an error — that is a fresh node.
// There is no OR across spellings here, unlike the key reader: a node has
// exactly one name on the wire side of this gateway.
func (r *Repo) SpendForProviderSince(ctx context.Context, provider, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || provider == "" {
		return budget.Spend{}, nil
	}
	query := providerBudgetSpendQuery
	args := []any{provider}
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	} else {
		query = providerBudgetSpendCarryoverQuery
		args = []any{provider, provider, provider, provider}
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for provider %s: %w", provider, err)
	}
	return s, nil
}

// SpendForKeyTagSince returns the key's cost and token spend for one tag
// since the given timestamp floor (#2716). The query tag is normalized the
// way the routing-tags parser normalizes the column's members, so an
// operator-spelled casing cannot silently measure a different tag. An empty
// tag measures nothing instead of matching every row.
func (r *Repo) SpendForKeyTagSince(ctx context.Context, rawKey, tag, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || rawKey == "" || tag == "" {
		return budget.Spend{}, nil
	}
	masked := handlerutil.MaskAPIKey(rawKey)
	query := budgetTagSpendQuery
	args := []any{masked, rawKey, masked, strings.ToLower(strings.TrimSpace(tag))}
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for key tag: %w", err)
	}
	return s, nil
}

// SpendForModelSince returns the key's cost and token spend for one model
// since the given timestamp floor (#2718). models names the ledger spellings
// the request's model is known by; each adds one IN placeholder, so an empty
// slice measures nothing instead of matching every row. No normalization is
// applied here: the caller resolves the entry and hands over the exact
// spellings, so a budget and its ledger read cannot disagree about what they
// measure.
func (r *Repo) SpendForModelSince(ctx context.Context, rawKey string, models []string, since string) (budget.Spend, error) {
	if r == nil || r.db == nil || rawKey == "" || len(models) == 0 {
		return budget.Spend{}, nil
	}
	masked := handlerutil.MaskAPIKey(rawKey)
	query := budgetModelSpendQuery + ` AND model IN (`
	args := []any{masked, rawKey, masked}
	for i, m := range models {
		if i > 0 {
			query += `, `
		}
		query += `?`
		args = append(args, m)
	}
	query += `)`
	if since != "" {
		query += ` AND timestamp >= ?`
		args = append(args, since)
	}
	var s budget.Spend
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&s.Micros, &s.Tokens); err != nil {
		return budget.Spend{}, fmt.Errorf("budget spend for key model: %w", err)
	}
	return s, nil
}
