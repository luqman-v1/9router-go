package db

import (
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"time"
)

// UpdateProviderConnection updates a provider connection's name, priority, isActive, data, and updatedAt.
// priority is a pointer so a NULL priority stays NULL: coercing it to 0 would
// sort the row ahead of every other account (priority 0 beats every positive
// rank) and silently promote it to the top of the rotation.
func (r *Repo) UpdateProviderConnection(id string, name string, priority *int, isActive bool, data string) error {
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var nameVal any
	if name != "" {
		nameVal = name
	}
	_, err := r.db.Exec(
		`UPDATE providerConnections SET name = ?, priority = ?, isActive = ?, data = ?, updatedAt = ? WHERE id = ?`,
		nameVal, priority, activeInt, data, now, id,
	)
	if err != nil {
		return fmt.Errorf("update provider connection %s: %w", id, err)
	}
	return nil
}

// UpdateConnectionData updates only the data payload and updatedAt.
// Background writers (token refresh, node sync, probe persist) must use this:
// a full-row update writes back the name/isActive/priority they read before the
// write, which reverts a reorder or a toggle the user just performed.
func (r *Repo) UpdateConnectionData(ctx context.Context, id string, data string) error {
	// Seal before the data write so a credential is never briefly readable in
	// `data` after this call returns. A payload with no whitelisted credential
	// (a background writer touching only expiresAt) is stored verbatim and the
	// existing sealed slots are left alone.
	sealed, err := r.sealOnWrite(ctx, id, data)
	if err != nil {
		return err
	}
	now := nowUTC()
	if _, err = r.db.ExecContext(ctx,
		`UPDATE providerConnections SET data = ?, updatedAt = ? WHERE id = ?`,
		sealed, now, id,
	); err != nil {
		return fmt.Errorf("update connection data %s: %w", id, err)
	}
	return nil
}

// DeleteProviderConnection deletes a provider connection by its ID.
func (r *Repo) DeleteProviderConnection(id string) error {
	_, err := r.db.Exec(`DELETE FROM providerConnections WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete provider connection %s: %w", id, err)
	}
	return nil
}

// SetConnectionStatus updates the isActive status and updatedAt of a provider connection.
func (r *Repo) SetConnectionStatus(id string, isActive bool) error {
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.Exec(
		`UPDATE providerConnections SET isActive = ?, updatedAt = ? WHERE id = ?`,
		activeInt, now, id,
	)
	if err != nil {
		return fmt.Errorf("set connection status %s: %w", id, err)
	}
	return nil
}

// SetConnectionPriority updates the priority and updatedAt of a provider connection.
func (r *Repo) SetConnectionPriority(id string, priority int) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.Exec(
		`UPDATE providerConnections SET priority = ?, updatedAt = ? WHERE id = ?`,
		priority, now, id,
	)
	if err != nil {
		return fmt.Errorf("set connection priority %s: %w", id, err)
	}
	return nil
}

// ReorderProviderConnections atomically moves one connection within its
// provider's pool and renumbers the whole pool to a contiguous 1..N sequence.
//
// The dashboard previously reordered with two independent full-row PUTs. That
// has no cross-row transaction, so a partial failure left two rows sharing a
// priority — and a stable sort over tied priorities then made every later swap
// a literal no-op, permanently bricking the pair. Doing the swap plus the
// renumber in one SQLite transaction makes partial failure impossible, and
// normalising to 1..N also repairs any duplicates left behind by older data.
// direction is -1 to move the row up and +1 to move it down.
func (r *Repo) ReorderProviderConnections(provider, id string, direction int) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("reorder %s/%s: begin transaction: %w", provider, id, err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(
		`SELECT id FROM providerConnections WHERE provider = ?
		 ORDER BY CASE WHEN priority IS NULL THEN 999999 ELSE priority END ASC, updatedAt DESC, id ASC`,
		provider,
	)
	if err != nil {
		return fmt.Errorf("reorder %s/%s: read pool: %w", provider, id, err)
	}
	var order []string
	for rows.Next() {
		var rowID string
		if scanErr := rows.Scan(&rowID); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("reorder %s/%s: scan pool: %w", provider, id, scanErr)
		}
		order = append(order, rowID)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("reorder %s/%s: read pool: %w", provider, id, err)
	}
	_ = rows.Close()

	idx := slices.Index(order, id)
	if idx < 0 {
		return fmt.Errorf("reorder %s/%s: connection not found in provider pool", provider, id)
	}
	target := idx + direction
	if target < 0 || target >= len(order) {
		// Already at the edge: still renumber, so a pool carrying stale or
		// duplicate priorities is normalised even on a no-move request.
		target = idx
	} else {
		order[idx], order[target] = order[target], order[idx]
	}

	now := time.Now().UTC().Format(time.RFC3339)
	for i, rowID := range order {
		if _, err = tx.Exec(
			`UPDATE providerConnections SET priority = ?, updatedAt = ? WHERE id = ?`,
			i+1, now, rowID,
		); err != nil {
			return fmt.Errorf("reorder %s/%s: write rank %d: %w", provider, id, i+1, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("reorder %s/%s: commit: %w", provider, id, err)
	}
	return nil
}

// CreateCombo inserts a new combo routing configuration.
func (r *Repo) CreateCombo(id, name, kind, modelsJSON, strategy, customPrompt string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var kindVal any
	if kind != "" {
		kindVal = kind
	}
	_, err := r.db.Exec(
		`INSERT INTO combos (id, name, kind, models, customPrompt, createdAt, updatedAt) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, name, kindVal, modelsJSON, customPrompt, now, now,
	)
	if err != nil {
		return fmt.Errorf("create combo %s: %w", id, err)
	}
	if strategy != "" {
		// Update strategy if column exists in the schema
		_, _ = r.db.Exec(`UPDATE combos SET strategy = ? WHERE id = ?`, strategy, id)
	}
	return nil
}

// UpdateCombo updates an existing combo routing configuration.
func (r *Repo) UpdateCombo(id, name, kind, modelsJSON, strategy, customPrompt string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var kindVal any
	if kind != "" {
		kindVal = kind
	}
	_, err := r.db.Exec(
		`UPDATE combos SET name = ?, kind = ?, models = ?, customPrompt = ?, updatedAt = ? WHERE id = ?`,
		name, kindVal, modelsJSON, customPrompt, now, id,
	)
	if err != nil {
		return fmt.Errorf("update combo %s: %w", id, err)
	}
	if strategy != "" {
		// Update strategy if column exists in the schema
		_, _ = r.db.Exec(`UPDATE combos SET strategy = ? WHERE id = ?`, strategy, id)
	}
	return nil
}

// DeleteCombo deletes a combo configuration by its ID.
func (r *Repo) DeleteCombo(id string) error {
	_, err := r.db.Exec(`DELETE FROM combos WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete combo %s: %w", id, err)
	}
	return nil
}

// GetApiKeys retrieves all client API keys ordered by createdAt DESC.
//
// The read goes through the shared apiKeyColumns/apiKeyScan pair so a new
// governance column is added in exactly one place; a hand-copied SELECT here
// is how a column silently stops being returned to the dashboard.
func (r *Repo) GetApiKeys() ([]*models.APIKey, error) {
	rows, err := r.db.QueryContext(context.Background(), r.apiKeyColumnsFor()+` FROM apiKeys ORDER BY createdAt DESC`)
	if err != nil {
		return nil, fmt.Errorf("get api keys: %w", err)
	}
	defer rows.Close()

	withAdditive := r.additiveColumnsPresent()
	keys := make([]*models.APIKey, 0)
	for rows.Next() {
		var k models.APIKey
		dest, apply := apiKeyScan(&k, withAdditive)
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		apply()
		keys = append(keys, &k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate api keys: %w", err)
	}
	return keys, nil
}

// CreateApiKeyParams holds the initial values for a new client API key.
type CreateApiKeyParams struct {
	ID           string
	Key          string
	Name         string
	MachineID    string
	KeyDisplay   string
	TokenQuota   int
	ContextLimit int
}

// CreateApiKeyWithLimits inserts a new client API key and writes its initial
// ceilings atomically inside a single transaction.
//
// Writing the key and its ceilings in one transaction guarantees that a failure
// while applying the limits never leaves behind an unbounded key in the database.
func (r *Repo) CreateApiKeyWithLimits(ctx context.Context, p CreateApiKeyParams) error {
	now := time.Now().UTC().Format(time.RFC3339)
	var nameVal, machineVal any
	if p.Name != "" {
		nameVal = p.Name
	}
	if p.MachineID != "" {
		machineVal = p.MachineID
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin create api key %s: %w", p.ID, err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx,
		`INSERT INTO apiKeys (id, key, name, machineId, isActive, createdAt) VALUES (?, ?, ?, ?, 1, ?)`,
		p.ID, p.Key, nameVal, machineVal, now,
	)
	if err != nil {
		return fmt.Errorf("insert api key %s: %w", p.ID, err)
	}

	if p.TokenQuota > 0 {
		_, err = tx.ExecContext(ctx,
			`UPDATE apiKeys SET tokenQuota = ?, queueTimeoutMs = 0 WHERE id = ?`,
			p.TokenQuota, p.ID,
		)
		if err != nil {
			return fmt.Errorf("set api key quota %s: %w", p.ID, err)
		}
	}

	if p.ContextLimit > 0 {
		_, err = tx.ExecContext(ctx,
			`UPDATE apiKeys SET contextLimit = ? WHERE id = ?`,
			p.ContextLimit, p.ID,
		)
		if err != nil {
			return fmt.Errorf("set api key context limit %s: %w", p.ID, err)
		}
	}

	if p.KeyDisplay != "" {
		_, err = tx.ExecContext(ctx,
			`UPDATE apiKeys SET keyDisplay = ? WHERE id = ?`,
			p.KeyDisplay, p.ID,
		)
		if err != nil {
			return fmt.Errorf("set api key display %s: %w", p.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create api key %s: %w", p.ID, err)
	}
	return nil
}

// CreateApiKey inserts a new client API key with isActive set to 1.
func (r *Repo) CreateApiKey(id, key, name, machineID string) error {
	return r.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:        id,
		Key:       key,
		Name:      name,
		MachineID: machineID,
	})
}

// DeleteApiKey deletes a client API key by its ID.
func (r *Repo) DeleteApiKey(id string) error {
	// Land any pending request count before the row disappears.
	r.FlushApiKeyUsage(id)
	_, err := r.db.Exec(`DELETE FROM apiKeys WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete api key %s: %w", id, err)
	}
	return nil
}

// SetApiKeyStatus updates the isActive status of a client API key.
func (r *Repo) SetApiKeyStatus(id string, isActive bool) error {
	// Land any pending request count before the status flips, so a key the
	// dashboard disables still reports what it served.
	r.FlushApiKeyUsage(id)
	activeInt := 0
	if isActive {
		activeInt = 1
	}
	_, err := r.db.Exec(`UPDATE apiKeys SET isActive = ? WHERE id = ?`, activeInt, id)
	if err != nil {
		return fmt.Errorf("set api key status %s: %w", id, err)
	}
	return nil
}

// RecordApiKeyUsage counts one served request against a key. The count is
// accumulated in memory and flushed to apiKeys as a single delta at most once
// per apiKeyUsageFlushInterval per key, so a burst of N requests costs one
// UPDATE instead of N — SQLite serialises writes, and the auth middleware runs
// on every request.
//
// The flush happens synchronously when the interval has elapsed, so a flushed
// count is durable as before; only the timing of the dashboard-visible
// usedCount/lastUsedAt moves (by at most the interval). A crash loses at most
// one interval of counts — the same undercount a failed write already
// produces. Best-effort: a failed flush only means the bookkeeping undercounts.
func (r *Repo) RecordApiKeyUsage(keyID string) {
	if keyID == "" {
		return
	}
	now := time.Now()
	r.keyUsageMu.Lock()
	if r.keyUsage == nil {
		r.keyUsage = make(map[string]*keyUsageDelta)
	}
	d, ok := r.keyUsage[keyID]
	if !ok {
		d = &keyUsageDelta{lastFlush: now}
		r.keyUsage[keyID] = d
	}
	d.count++
	d.lastUsedAt = now.UTC().Format(time.RFC3339)
	if now.Sub(d.lastFlush) < apiKeyUsageFlushInterval {
		r.keyUsageMu.Unlock()
		return
	}
	// Due: flush this key's delta while holding the lock. The write is one
	// indexed UPDATE and happens at most once per interval per key, so the
	// critical section other Record calls wait on stays short.
	count, lastUsed := d.count, d.lastUsedAt
	d.count, d.lastFlush = 0, now
	r.keyUsageMu.Unlock()
	if err := r.flushApiKeyUsage(keyID, count, lastUsed); err != nil {
		log.Warn("auth", "api key usage flush failed", "key", keyID, "error", err)
	}
}

// FlushApiKeyUsage persists any pending count for one key now. Deactivate and
// delete call it so the final count lands before the row changes state.
func (r *Repo) FlushApiKeyUsage(keyID string) {
	r.keyUsageMu.Lock()
	d, ok := r.keyUsage[keyID]
	if !ok || d.count == 0 {
		r.keyUsageMu.Unlock()
		return
	}
	count, lastUsed := d.count, d.lastUsedAt
	d.count = 0
	d.lastFlush = time.Now()
	r.keyUsageMu.Unlock()
	if err := r.flushApiKeyUsage(keyID, count, lastUsed); err != nil {
		log.Warn("auth", "api key usage flush failed", "key", keyID, "error", err)
	}
}

// FlushAllApiKeyUsage persists every pending count. Called on shutdown so a
// clean stop loses nothing.
func (r *Repo) FlushAllApiKeyUsage() {
	r.keyUsageMu.Lock()
	pending := r.keyUsage
	r.keyUsage = make(map[string]*keyUsageDelta)
	r.keyUsageMu.Unlock()
	for keyID, d := range pending {
		if d.count == 0 {
			continue
		}
		if err := r.flushApiKeyUsage(keyID, d.count, d.lastUsedAt); err != nil {
			log.Warn("auth", "api key usage flush failed", "key", keyID, "error", err)
		}
	}
}

// flushApiKeyUsage writes one accumulated delta. usedCount grows by the
// delta, so coalescing never loses a count — it only batches the writes.
func (r *Repo) flushApiKeyUsage(keyID string, count int, lastUsedAt string) error {
	_, err := r.db.Exec(
		`UPDATE apiKeys SET lastUsedAt = ?, usedCount = COALESCE(usedCount, 0) + ? WHERE id = ?`,
		lastUsedAt, count, keyID,
	)
	if err != nil {
		return fmt.Errorf("update api key usage %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyRateLimit updates rate limit columns for an API key.
func (r *Repo) SetApiKeyRateLimit(keyID string, rpm, tpm, concurrency int) error {
	return r.SetApiKeyRateWindows(keyID, rpm, tpm, 0, 0, concurrency)
}

// SetApiKeyRateWindows updates every request-rate column, including the hourly
// and daily ceilings. It exists beside SetApiKeyRateLimit so a caller that only
// knows about a minute cap keeps working, while the policy editor writes the
// full set and cannot leave a cleared daily limit stale.
func (r *Repo) SetApiKeyRateWindows(keyID string, rpm, tpm, rph, rpd, concurrency int) error {
	_, err := r.db.Exec(
		`UPDATE apiKeys SET rateLimitRPM = ?, rateLimitTPM = ?, rateLimitRPH = ?, rateLimitRPD = ?, rateLimitConcurrency = ? WHERE id = ?`,
		rpm, tpm, rph, rpd, concurrency, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key rate limit %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyBudget updates the cumulative token quota and the concurrency-queue
// timeout for an API key (F-1b).
//
// Both are whole non-negative counts where 0 means "unset": a quota of 0 is
// unlimited and a queue timeout of 0 falls back to the server default, exactly
// as the dashboard's own columns read them.
func (r *Repo) SetApiKeyBudget(keyID string, tokenQuota, queueTimeoutMs int) error {
	_, err := r.db.Exec(
		`UPDATE apiKeys SET tokenQuota = ?, queueTimeoutMs = ? WHERE id = ?`,
		tokenQuota, queueTimeoutMs, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key budget %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyPeriodBudget updates the per-period spend ceiling for an API key
// (F-2): the cost and token limits, the window they are measured over, the
// alert percentage and whether the ceiling refuses with 402 when reached.
//
// 0 and "" mean "not set" on every column, which leaves the key's plan (or no
// budget) in charge — the same convention rateLimitRPM uses, so a dashboard
// dialog that blanks a field disables that axis rather than setting it to zero.
func (r *Repo) SetApiKeyPeriodBudget(keyID string, limitMicros, limitTokens int64, period string, alertPct int, hardCutoff bool) error {
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE apiKeys SET limitMicros = ?, limitTokens = ?, budgetPeriod = ?, alertPct = ?, hardCutoff = ? WHERE id = ?`,
		limitMicros, limitTokens, period, alertPct, boolToInt(hardCutoff), keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key period budget %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyContextLimit sets the largest context window one request from an
// API key may use, in tokens.
//
// It is a whole non-negative count where 0 means "unset": the model's own
// declared window applies. It bounds one request, where tokenQuota bounds what
// the key may spend over its whole life — the two are separate axes and an
// operator may want either without the other.
func (r *Repo) SetApiKeyContextLimit(ctx context.Context, keyID string, contextLimit int) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE apiKeys SET contextLimit = ? WHERE id = ?`,
		contextLimit, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key context limit %s: %w", keyID, err)
	}
	return nil
}

// GetApiKeyTokenUsage returns the cumulative prompt+completion tokens a key has
// spent since its budget was last reset, which is what tokenQuota is measured
// against. A key that has never been reset spends against its whole life, the
// pre-#365 answer; see ResetApiKeyQuota for why the reset is a baseline stamp
// rather than a counter.
//
// Matching is by the raw key's masked form, because that is what this gateway
// writes into usageHistory (maskAPIKey). The stored value is not uniform across
// a shared database: rows the upstream Next.js dashboard wrote keep the full
// key, so both spellings are matched. A missing or empty history is 0 tokens
// spent, not an error — a fresh key has simply spent nothing.
func (r *Repo) GetApiKeyTokenUsage(rawKey string) (int, error) {
	// The limiter's reader interface predates context, and this method is the
	// one it calls, so the lookup runs on the background context rather than
	// widening a shipped interface from under the middleware package.
	ctx := context.Background()
	mark, err := r.quotaResetIDForKey(ctx, rawKey)
	if err != nil {
		return 0, err
	}
	return r.tokenUsageSince(ctx, rawKey, mark)
}

// SetApiKeyExpiry sets expiresAt for an API key.
func (r *Repo) SetApiKeyExpiry(keyID, expiresAt string) error {
	_, err := r.db.Exec(
		`UPDATE apiKeys SET expiresAt = ? WHERE id = ?`,
		expiresAt, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key expiry %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyMetadata sets metadata JSON for an API key.
func (r *Repo) SetApiKeyMetadata(keyID, metadata string) error {
	_, err := r.db.Exec(
		`UPDATE apiKeys SET metadata = ? WHERE id = ?`,
		metadata, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key metadata %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyName renames an API key. The name is operator-facing only — it never
// reaches the wire — so an empty value clears it and the UI falls back to the
// masked display.
func (r *Repo) SetApiKeyName(keyID, name string) error {
	_, err := r.db.Exec(
		`UPDATE apiKeys SET name = ? WHERE id = ?`,
		name, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key name %s: %w", keyID, err)
	}
	return nil
}

// GetKVScope retrieves all key-value pairs for a given scope.
func (r *Repo) GetKVScope(scope string) (map[string]string, error) {
	rows, err := r.db.Query(`SELECT key, value FROM kv WHERE scope = ?`, scope)
	if err != nil {
		return nil, fmt.Errorf("get kv scope %s: %w", scope, err)
	}
	defer rows.Close()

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
	return nil
}

func (r *Repo) SetKV(scope, key, value string) error {
	_, err := r.db.Exec(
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
	_, err := r.db.Exec(`DELETE FROM kv WHERE scope = ? AND key = ?`, scope, key)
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
	err := r.db.QueryRow(`SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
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
