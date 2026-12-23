package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
)

func (r *Repo) GetKVScope(scope string) (map[string]string, error) {
	return r.GetKVScopeContext(context.Background(), scope)
}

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

func (r *Repo) GetKV(scope, key string) (string, error) {
	return r.GetKVContext(context.Background(), scope, key)
}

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

func (r *Repo) DeleteKV(scope, key string) error {
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM kv WHERE scope = ? AND key = ?`, scope, key)
	if err != nil {
		return fmt.Errorf("delete kv [%s] %s: %w", scope, key, err)
	}
	r.invalidateKVScope(scope)
	return nil
}

func (r *Repo) invalidateKVScope(scope string) {
	if scope == customModelsScope {
		r.InvalidateCustomModelExtraBody()
	}
}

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

func (r *Repo) UpdateSettingsRaw(updates map[string]any) error {
	return r.updateSettings(func(existing map[string]any) error {
		for k, v := range updates {
			existing[k] = v
		}
		return nil
	})
}
