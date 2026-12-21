package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
)

// GetKVScope retrieves all key-value pairs for a given scope.
func (r *Repo) GetKVScope(scope string) (map[string]string, error) {
	return r.GetKVScopeContext(context.Background(), scope)
}

// GetKVScopeContext retrieves all key-value pairs for a given scope using the
// caller's context, so an abandoned request stops its scan.
func (r *Repo) GetKVScopeContext(ctx context.Context, scope string) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT key, value FROM kv WHERE scope = ?`, scope)
	if err != nil {
		return nil, fmt.Errorf("get kv scope %s: %w", scope, err)
	}
	defer func() { _ = rows.Close() }()

	result := make(map[string]string)
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return nil, fmt.Errorf("scan kv scope %s: %w", scope, err)
		}
		result[key] = val
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate kv scope %s: %w", scope, err)
	}
	return result, nil
}

// GetKV retrieves a single key-value pair for a given scope and key.
// Returns an empty string and nil error if the key does not exist.
func (r *Repo) GetKV(scope, key string) (string, error) {
	return r.GetKVContext(context.Background(), scope, key)
}

// GetKVContext retrieves a single key-value pair with context.
func (r *Repo) GetKVContext(ctx context.Context, scope, key string) (string, error) {
	var val string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE scope = ? AND key = ?`, scope, key).Scan(&val)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("get kv [%s] %s: %w", scope, key, err)
	}
	return val, nil
}

// SetKV inserts or updates a key-value pair for a given scope.
func (r *Repo) SetKVContext(ctx context.Context, scope, key, value string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		scope, key, value,
	)
	if err != nil {
		return fmt.Errorf("set kv [%s] %s: %w", scope, key, err)
	}
	// SetKVContext is a full write path, so it must retire derived caches the
	// other kv writers retire (SetKV, SetKVMany, DeleteKV all do).
	r.invalidateKVScope(scope)
	return nil
}

func (r *Repo) SetKV(scope, key, value string) error {
	_, err := r.db.ExecContext(context.Background(),
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		scope, key, value,
	)
	if err != nil {
		return fmt.Errorf("set kv [%s] %s: %w", scope, key, err)
	}
	r.invalidateKVScope(scope)
	return nil
}

// KVEntry is one key-value pair written by SetKVMany.
type KVEntry struct {
	Key   string
	Value string
}

// SetKVMany writes every entry of one scope in a single transaction.
//
// The bulk custom-model save is one request by design
// (docs/provider-limits-plan.md D9), and a response that reports "8 added" must
// not leave three of them written because the process stopped halfway: either the
// batch lands or none of it does. The per-line reasons in that response explain
// the lines the caller dropped before the write, which is where a genuinely
// rejected line belongs — not in a half-applied table.
func (r *Repo) SetKVMany(ctx context.Context, scope string, entries []KVEntry) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set kv batch [%s]: %w", scope, err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, entry := range entries {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
			scope, entry.Key, entry.Value,
		); err != nil {
			return fmt.Errorf("set kv batch [%s] %s: %w", scope, entry.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set kv batch [%s]: %w", scope, err)
	}
	r.invalidateKVScope(scope)
	return nil
}

// DeleteKV removes a key-value pair for a given scope.
func (r *Repo) DeleteKV(scope, key string) error {
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM kv WHERE scope = ? AND key = ?`, scope, key)
	if err != nil {
		return fmt.Errorf("delete kv [%s] %s: %w", scope, key, err)
	}
	r.invalidateKVScope(scope)
	return nil
}

// invalidateKVScope drops any snapshot built from scope.
func (r *Repo) invalidateKVScope(scope string) {
	if scope == customModelsScope {
		r.InvalidateCustomModelExtraBody()
	}
}

// GetSettingsRaw reads settings row id=1 data JSON into map[string]any.
// Returns an empty map if no settings row exists.
//
// The returned map is a shallow copy: the parse itself is cached on the row's
// raw string and shared with the request-path readers, so a caller that writes
// into what it is handed — the settings writers merge updates into it — cannot
// corrupt the cache every other reader sees.
func (r *Repo) GetSettingsRaw() (map[string]any, error) {
	shared, err := r.readSettingsRawRow()
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(shared))
	for k, v := range shared {
		out[k] = v
	}
	return out, nil
}

// readSettingsRawRow is GetSettingsRaw's body, split out so the per-request
// raw memo (SettingsRawForRequest) and the plain reader share one code path.
// The parse is cached on the row's raw string exactly like the typed settings
// parse, so a caller without a request holder still pays one unmarshal per row
// content, not one per call. What it returns is shared, so a caller that writes
// must go through GetSettingsRaw's copy.
func (r *Repo) readSettingsRawRow() (map[string]any, error) {
	var rawData string
	err := r.db.QueryRowContext(context.Background(), `SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return make(map[string]any), nil
		}
		return nil, fmt.Errorf("get settings raw: %w", err)
	}
	if rawData == "" {
		return make(map[string]any), nil
	}
	if c := r.rawSettingsCache.Load(); c != nil && c.raw == rawData {
		return c.value, nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return nil, fmt.Errorf("unmarshal settings data: %w", err)
	}
	if raw == nil {
		raw = make(map[string]any)
	}
	r.rawSettingsCache.Store(&cachedRawSettings{raw: rawData, value: raw})
	return raw, nil
}

// UpdateSettingsRaw reads settings row id=1 data JSON into map[string]any,
// merges updates into it, re-marshals, and updates settings row id=1.
//
// The merge runs under the settings write lock, and a row that cannot be read
// is not replaced: writing back only the updates would drop every other
// setting the operator had set.
func (r *Repo) UpdateSettingsRaw(updates map[string]any) error {
	return r.updateSettings(func(existing map[string]any) error {
		for k, v := range updates {
			existing[k] = v
		}
		return nil
	})
}
