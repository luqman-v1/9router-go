package db

import (
	"context"
	"fmt"
)

// The per-combo fallback trigger override and the methods that read and write
// it.
//
// The global fallback trigger set is providers.RetryableStatusCodes: one
// compile-time map every combo shares. This column lets one combo carry its
// own list (Portkey's per-target on_status_codes) — the codes that move
// traffic to the next member for that combo alone. Like matchRules it lives
// outside the `models` wire contract, so the resolver, /v1/models and the
// capacity adapter stay untouched; unlike matchRules it is read on the hot
// path, by the combo failure loops, so it keeps its own name-keyed getter.

// fallbackCodesColumn is the additive column holding one combo's trigger
// status codes as a JSON array of ints. ” (the column default) means no
// override: the combo uses the global set, which is every combo written
// before this feature.
const fallbackCodesColumn = "fallbackStatusCodes"

// ComboFallbackStatusCodesByName returns the raw override column of the combo
// a request addresses by name. A missing row and a row with no override both
// return "".
func (r *Repo) ComboFallbackStatusCodesByName(ctx context.Context, name string) (string, error) {
	var raw string
	err := r.db.QueryRowContext(ctx,
		`SELECT `+fallbackCodesColumn+` FROM combos WHERE name = ? LIMIT 1`, name,
	).Scan(&raw)
	if isNoRows(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("combo fallback codes %s: %w", name, err)
	}
	return raw, nil
}

// SetComboFallbackCodes replaces the trigger override of one combo. An empty
// raw clears the override, restoring the global trigger set.
func (r *Repo) SetComboFallbackCodes(ctx context.Context, id, raw string) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE combos SET `+fallbackCodesColumn+` = ? WHERE id = ?`, raw, id,
	); err != nil {
		return fmt.Errorf("set combo fallback codes %s: %w", id, err)
	}
	return nil
}
