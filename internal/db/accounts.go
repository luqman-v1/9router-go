package db

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

const modelLockPrefix = "modelLock_"

func modelLockDataKey(model string) string {
	// Quote the path segment so a model containing '.', '"', '[', ']' etc.
	// is treated as a literal key name, not JSON path syntax.
	return "$.\"" + modelLockPrefix + model + "\""
}

func (r *Repo) LockConnectionModel(ctx context.Context, connID, model string, durationSec int, backoffLevel int) error {
	lockedUntil := time.Now().UTC().Add(time.Duration(durationSec) * time.Second).Format(time.RFC3339)
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx,
		`UPDATE providerConnections SET data = json_set(data, ?, ?, '$.backoffLevel', ?), updatedAt = ? WHERE id = ?`,
		modelLockDataKey(model), lockedUntil, backoffLevel, now, connID,
	)
	if err != nil {
		return fmt.Errorf("lock connection model %s/%s: %w", connID, model, err)
	}
	return nil
}

// ConnectionCooldownUntil reads the account-scoped quota cooldown a connection
// carries in its data blob, mirroring upstream filterAvailableAccounts
// (open-sse/services/accountFallback.js:180), which skips any account whose
// rateLimitedUntil is still in the future.
//
// Unlike the model lock this cooldown is not keyed by model, which is what
// catches a quota spent account-wide, and it is the only quota cooldown the
// selector can consult when the request carries no model at all. An account
// parked for a rejected OAuth grant carries its own timestamp instead; read
// both through ConnectionBlockedUntil.
//
// A missing, empty or unparseable value reports "not in cooldown" so a
// malformed field can never take routing down.
func ConnectionCooldownUntil(rawData string) (time.Time, bool) {
	raw, ok := parseConnData(rawData)
	if !ok {
		return time.Time{}, false
	}
	return readTimestampField(raw, "rateLimitedUntil")
}

// ConnectionErrorStatus reports the HTTP status of the error last recorded on a
// connection, and when it landed. The chat path keeps both in lastError
// (LockConnectionRateLimit, RecordConnectionScopedError), so this is how a
// reader tells a 429 park from a credential or request-scoped strike. A missing
// or malformed blob reports 0, which never reads as a rate limit.
func ConnectionErrorStatus(rawData string) (int, time.Time) {
	raw, ok := parseConnData(rawData)
	if !ok {
		return 0, time.Time{}
	}
	last, ok := raw["lastError"].(map[string]any)
	if !ok {
		return 0, time.Time{}
	}
	status, ok := last["status"].(float64)
	if !ok {
		return 0, time.Time{}
	}
	at, _ := readTimestampField(last, "timestamp")
	return int(status), at
}

func (r *Repo) RecordConnectionError(ctx context.Context, connID string, status int, errText string, backoffLevel int) error {
	return r.RecordConnectionScopedError(ctx, connID, "", "", status, errText, backoffLevel)
}

func (r *Repo) RecordConnectionScopedError(ctx context.Context, connID, model, source string, status int, errText string, backoffLevel int) error {
	now := time.Now().UTC().Format(time.RFC3339)
	lastError := map[string]any{
		"status":    status,
		"message":   errText,
		"timestamp": now,
	}
	if model != "" {
		lastError["model"] = model
	}
	if source != "" {
		lastError["source"] = source
	}
	payload, err := json.Marshal(lastError)
	if err != nil {
		return fmt.Errorf("marshal last error for %s: %w", connID, err)
	}
	_, err = r.db.ExecContext(ctx,
		`UPDATE providerConnections SET data = json_set(data,
			'$.backoffLevel', ?,
			'$.lastError', json(?),
			'$.status', 'error'),
			updatedAt = ? WHERE id = ?`,
		backoffLevel, string(payload), now, connID,
	)
	if err != nil {
		return fmt.Errorf("record connection error %s: %w", connID, err)
	}
	return nil
}

// LockConnectionRateLimit stores the account-scoped cooldown and the error
// that caused it, mirroring upstream applyErrorState
// (open-sse/services/accountFallback.js:216). The dashboard already reads
// rateLimitedUntil to render "reset at", but nothing in the Go port ever
// wrote it, so that field was always empty and the selector had no
// account-scoped signal to skip on.
func (r *Repo) LockConnectionRateLimit(ctx context.Context, connID string, until time.Time, backoffLevel, status int, errText string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	lastError := map[string]any{
		"status":    status,
		"message":   errText,
		"timestamp": now,
	}
	payload, err := json.Marshal(lastError)
	if err != nil {
		return fmt.Errorf("marshal last error for %s: %w", connID, err)
	}
	_, err = r.db.ExecContext(ctx,
		`UPDATE providerConnections
		 SET data = json_set(data,
		    '$.rateLimitedUntil', ?,
		    '$.backoffLevel', ?,
		    '$.lastError', json(?),
		    '$.status', 'error'),
		     updatedAt = ?
		 WHERE id = ?`,
		until.UTC().Format(time.RFC3339), backoffLevel, string(payload), now, connID,
	)
	if err != nil {
		return fmt.Errorf("lock connection rate limit %s: %w", connID, err)
	}
	return nil
}

// ClearConnectionRateLimit drops the account-scoped cooldown after a request
// was served, mirroring upstream resetAccountState
// (open-sse/services/accountFallback.js:198). Without it a recovered account
// would stay skipped until the cooldown expired on its own. The per-model
// locks are deliberately left alone: a success on one model must not unlock a
// model that is still in cooldown.
func (r *Repo) ClearConnectionRateLimit(ctx context.Context, connID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx,
		`UPDATE providerConnections
		 SET data = json_set(data,
		   '$.rateLimitedUntil', NULL,
		   '$.lastError', NULL,
		   '$.status', 'active',
		   '$.backoffLevel', 0),
		     updatedAt = ?
		 WHERE id = ?`,
		now, connID,
	)
	if err != nil {
		return fmt.Errorf("clear connection rate limit %s: %w", connID, err)
	}
	return nil
}

func (r *Repo) ClearConnectionModelLocks(ctx context.Context, connID string) error {
	var rawData string
	if err := r.db.QueryRowContext(ctx, "SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&rawData); err != nil {
		return fmt.Errorf("clear connection model locks %s: %w", connID, err)
	}
	var dataMap map[string]any
	if err := json.Unmarshal([]byte(rawData), &dataMap); err != nil {
		return fmt.Errorf("clear connection model locks %s: %w", connID, err)
	}
	changed := false
	for k := range dataMap {
		if strings.HasPrefix(k, modelLockPrefix) && dataMap[k] != nil {
			dataMap[k] = nil
			changed = true
		}
	}
	if !changed {
		return nil
	}
	encoded, err := json.Marshal(dataMap)
	if err != nil {
		return fmt.Errorf("clear connection model locks %s: %w", connID, err)
	}
	return r.UpdateConnectionData(ctx, connID, string(encoded))
}

func (r *Repo) IsConnectionModelLocked(ctx context.Context, connID, model string) (bool, error) {
	var rawData string
	err := r.db.QueryRowContext(ctx, "SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&rawData)
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get connection data %s: %w", connID, err)
	}

	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return false, nil // malformed data — treat as unlocked
	}

	key := modelLockPrefix + model
	val, ok := raw[key]
	if !ok {
		return false, nil
	}
	str, ok := val.(string)
	if !ok || str == "" {
		return false, nil
	}
	t, err := time.Parse(time.RFC3339, str)
	if err != nil {
		return false, nil
	}
	return time.Now().UTC().Before(t), nil
}

func (r *Repo) UnlockConnectionModel(ctx context.Context, connID, model string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx,
		`UPDATE providerConnections SET data = json_set(data, ?, json('null'), '$.backoffLevel', 0), updatedAt = ? WHERE id = ?`,
		modelLockDataKey(model), now, connID,
	)
	if err != nil {
		return fmt.Errorf("unlock connection model %s/%s: %w", connID, model, err)
	}
	return nil
}

// ResetConnectionHealthState clears model locks, error codes, rate limits, and resets backoff
// on a connection when activated or re-validated (parity with #3830 / #7fee56ba).
func (r *Repo) ResetConnectionHealthState(ctx context.Context, connID string) error {
	var rawData string
	err := r.db.QueryRowContext(ctx, "SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&rawData)
	if err != nil {
		return err
	}
	var dataMap map[string]any
	if err := json.Unmarshal([]byte(rawData), &dataMap); err != nil {
		return err
	}

	dataMap["errorCode"] = nil
	dataMap["rateLimitedUntil"] = nil
	dataMap["oauthLockedUntil"] = nil
	dataMap["oauthFailureCount"] = 0
	dataMap["backoffLevel"] = 0

	for k := range dataMap {
		if strings.HasPrefix(k, modelLockPrefix) {
			dataMap[k] = nil
		}
	}

	newBytes, err := json.Marshal(dataMap)
	if err != nil {
		return err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	_, err = r.db.ExecContext(ctx, "UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?", string(newBytes), now, connID)
	return err
}

func (r *Repo) GetConnectionBackoffLevel(ctx context.Context, connID string) int {
	var rawData string
	err := r.db.QueryRowContext(ctx, "SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&rawData)
	if err != nil {
		return 0
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return 0
	}
	level, ok := raw["backoffLevel"].(float64)
	if !ok {
		return 0
	}
	return int(level)
}

// ConnectionModelLockUntilData reports whether a connection's already-loaded
// data blob carries an unexpired modelLock_<model> field and returns its
// expiry timestamp. Semantics mirror IsConnectionModelLocked: missing, empty,
// unparseable, or expired values return (time.Time{}, false).
func ConnectionModelLockUntilData(rawData, model string) (time.Time, bool) {
	if model == "" {
		return time.Time{}, false
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return time.Time{}, false // malformed data - treat as unlocked
	}
	str, ok := raw[modelLockPrefix+model].(string)
	if !ok || str == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, str)
	if err != nil {
		return time.Time{}, false
	}
	if !time.Now().UTC().Before(t) {
		return time.Time{}, false
	}
	return t, true
}

// ConnectionModelLockedData reports whether a connection's already-loaded
// data blob carries an unexpired modelLock_<model> field. Semantics mirror
// IsConnectionModelLocked exactly — missing, empty, unparseable or malformed
// values mean unlocked — without the per-check row fetch: the rotation loop
// and the combo failure loop both hold the blob in memory already, so
// re-reading it from SQLite per connection cost a query and a full-blob
// unmarshal to learn something the request already had.
func ConnectionModelLockedData(rawData, model string) bool {
	_, locked := ConnectionModelLockUntilData(rawData, model)
	return locked
}

func (r *Repo) IsProviderAvailable(ctx context.Context, provider, model string) bool {
	if provider == "" {
		return true
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT data FROM providerConnections WHERE provider = ? AND isActive = TRUE`,
		provider,
	)
	if err != nil {
		return true // fail open, as before
	}
	defer func() { _ = rows.Close() }()
	// "No connections" and "all connections locked" are different answers:
	// an empty pool stays available (the optimistic default for no-auth
	// providers predates model locks), while a pool whose every row is
	// locked for the model is not.
	rowsSeen := false
	for rows.Next() {
		rowsSeen = true
		var rawData string
		if err := rows.Scan(&rawData); err != nil {
			return true // fail open on scan trouble, as before
		}
		if ConnectionIgnoresRateLimit(rawData) || !ConnectionModelLockedData(rawData, model) {
			return true // one usable connection is all the answer needs
		}
	}
	if err := rows.Err(); err != nil {
		return true
	}
	return !rowsSeen
}

func (r *Repo) ResetProviderHealth(ctx context.Context, provider, model string) error {
	if provider == "" && model == "" {
		if err := r.clearAllModelLocks(ctx); err != nil {
			return err
		}
		return r.clearAccountCooldowns(ctx, "SELECT id, data FROM providerConnections")
	}
	if model == "" {
		if err := r.clearProviderModelLocks(ctx, provider); err != nil {
			return err
		}
		return r.clearAccountCooldowns(ctx, "SELECT id, data FROM providerConnections WHERE provider = ?", provider)
	}
	if err := r.clearSpecificModelLock(ctx, provider, model); err != nil {
		return err
	}
	return r.clearAccountCooldowns(ctx, "SELECT id, data FROM providerConnections WHERE provider = ?", provider)
}

func (r *Repo) clearAccountCooldowns(ctx context.Context, query string, args ...any) error {
	pairs, err := r.listConnectionData(query, args...)
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if _, err := r.db.ExecContext(ctx,
			`UPDATE providerConnections SET data = json_set(data,
			   '$.rateLimitedUntil', json('null'),
			   '$.backoffLevel', 0), updatedAt = ? WHERE id = ?`,
			nowUTC(), p.id,
		); err != nil {
			return fmt.Errorf("clear account cooldown on %s: %w", p.id, err)
		}
	}
	return nil
}

func (r *Repo) listConnectionData(query string, args ...any) ([]struct{ id, data string }, error) {
	rows, err := r.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct{ id, data string }
	for rows.Next() {
		var row struct{ id, data string }
		if err := rows.Scan(&row.id, &row.data); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repo) clearAllModelLocks(ctx context.Context) error {
	pairs, err := r.listConnectionData("SELECT id, data FROM providerConnections")
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if err := r.clearConnectionModelLocks(ctx, p.id, p.data); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) clearProviderModelLocks(ctx context.Context, provider string) error {
	pairs, err := r.listConnectionData("SELECT id, data FROM providerConnections WHERE provider = ?", provider)
	if err != nil {
		return err
	}
	for _, p := range pairs {
		if err := r.clearConnectionModelLocks(ctx, p.id, p.data); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) clearSpecificModelLock(ctx context.Context, provider, model string) error {
	key := modelLockDataKey(model)
	pairs, err := r.listConnectionData("SELECT id, data FROM providerConnections WHERE provider = ?", provider)
	if err != nil {
		return err
	}
	for _, p := range pairs {
		locked := checkConnectionModelLock(p.data, model)
		if !locked {
			continue
		}
		if _, err := r.db.ExecContext(ctx,
			`UPDATE providerConnections SET data = json_set(data, ?, json('null'), '$.backoffLevel', 0), updatedAt = ? WHERE id = ?`,
			key, nowUTC(), p.id,
		); err != nil {
			return fmt.Errorf("clear lock %s on %s: %w", key, p.id, err)
		}
	}
	return nil
}

func (r *Repo) clearConnectionModelLocks(ctx context.Context, id, data string) error {
	fields := listModelLockJSONKeys(data)
	if len(fields) == 0 {
		return nil
	}
	q := "UPDATE providerConnections SET data = json_set(data"
	args := make([]any, 0, len(fields)*2+2)
	for _, f := range fields {
		q += ", ?, json('null')"
		args = append(args, "$.\""+f+"\"")
	}
	q += ", '$.backoffLevel', 0), updatedAt = ? WHERE id = ?"
	args = append(args, nowUTC(), id)
	_, err := r.db.ExecContext(ctx, q, args...)
	return err
}

func checkConnectionModelLock(data string, model string) bool {
	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return false
	}
	key := modelLockPrefix + model
	val, ok := raw[key]
	if !ok {
		return false
	}
	str, ok := val.(string)
	if !ok || str == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, str)
	if err != nil {
		return false
	}
	return time.Now().UTC().Before(t)
}

func listModelLockJSONKeys(data string) []string {
	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return nil
	}
	var keys []string
	for k := range raw {
		if len(k) > len(modelLockPrefix) && k[:len(modelLockPrefix)] == modelLockPrefix {
			keys = append(keys, k)
		}
	}
	return keys
}
