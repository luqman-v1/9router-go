package db

import (
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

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
	defer func() { _ = rows.Close() }()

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
	// LimitMicros and BudgetPeriod are the key's initial per-period budget
	// (issue #2724). Pointers so "the request set none" stays distinct from
	// an explicit 0: nil copies the configured default budget, while a
	// non-nil value — including 0, "no budget" — is the operator's explicit
	// choice and always wins.
	LimitMicros  *int64
	BudgetPeriod *string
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
		`INSERT INTO apiKeys (id, key, name, machineId, isActive, createdAt) VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.Key, nameVal, machineVal, true, now,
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

	// Copy-on-create budget (issue #2724). Written inside the same
	// transaction as everything above, so a failure leaves no unbounded key.
	micros, period := r.resolveCreateKeyBudget(p)
	if err := applyCreateKeyBudget(ctx, tx, p.ID, micros, period); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create api key %s: %w", p.ID, err)
	}
	return nil
}

// resolveCreateKeyBudget returns the limitMicros/budgetPeriod pair a new key
// is created with (issue #2724). An explicit create-request budget wins —
// including explicit 0, the operator choosing "no budget" — and a request
// that sets none copies the configured default, LiteLLM's
// default_key_generate_params semantics: copy-on-create, so a later edit to
// the default never touches keys that already exist.
func (r *Repo) resolveCreateKeyBudget(p CreateApiKeyParams) (int64, string) {
	if p.LimitMicros != nil {
		return *p.LimitMicros, normalizeBudgetPeriod(p.BudgetPeriod)
	}
	return r.defaultKeyBudget()
}

// defaultKeyBudget reads the copy-on-create budget pair (issue #2724). An
// unreadable settings row yields no default: a failed settings read must not
// block key creation, and "no default" is the pre-feature behaviour.
func (r *Repo) defaultKeyBudget() (int64, string) {
	s, err := r.GetSettings()
	if err != nil || s == nil {
		log.Warn("db", "default key budget: settings read failed", "error", err)
		return 0, ""
	}
	return s.DefaultKeyBudgetMicros, s.DefaultKeyBudgetPeriod
}

// normalizeBudgetPeriod unwraps the optional period, trimmed and lowercased so
// the column carries one canonical spelling, the way SetApiKeyDefaultTag
// normalizes its value.
func normalizeBudgetPeriod(p *string) string {
	if p == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(*p))
}

// applyCreateKeyBudget writes the copy-on-create budget inside the caller's
// transaction (issue #2724): the ceiling and its window land with the key or
// not at all. A zero micros writes nothing — 0 means "no budget", and the
// columns' own defaults are exactly that.
func applyCreateKeyBudget(ctx context.Context, tx *sql.Tx, id string, micros int64, period string) error {
	if micros <= 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE apiKeys SET limitMicros = ?, budgetPeriod = ? WHERE id = ?`,
		micros, period, id,
	); err != nil {
		return fmt.Errorf("set api key default budget %s: %w", id, err)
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
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM apiKeys WHERE id = ?`, id)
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
	_, err := r.db.ExecContext(context.Background(), `UPDATE apiKeys SET isActive = ? WHERE id = ?`, isActive, id)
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
	_, err := r.db.ExecContext(context.Background(),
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
	_, err := r.db.ExecContext(context.Background(),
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
	_, err := r.db.ExecContext(context.Background(),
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

// SetApiKeyDefaultTag sets the tag a key's requests inherit when they name
// none of their own (#2716). Empty clears the inheritance. The value is
// stored normalized (trimmed, lowercased) so the ledger write needs no
// re-normalize and the column carries one canonical spelling.
func (r *Repo) SetApiKeyDefaultTag(keyID, tag string) error {
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE apiKeys SET defaultTag = ? WHERE id = ?`,
		strings.ToLower(strings.TrimSpace(tag)), keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key default tag %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeySessionCaps sets the per-session budget and iteration caps for an
// API key (issue #2721): what one agent session on this key may spend (USD
// micros), how many LLM calls it may make, and whether a request that
// carries no session id is refused outright (LiteLLM's require_trace_id).
//
// 0/false mean "not set", the same convention the period budget uses, so a
// dashboard dialog that blanks a field disables that axis rather than
// setting it to zero.
func (r *Repo) SetApiKeySessionCaps(keyID string, maxBudgetPerSession int64, maxIterations int, requireSessionID bool) error {
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE apiKeys SET maxBudgetPerSession = ?, maxIterations = ?, requireSessionID = ? WHERE id = ?`,
		maxBudgetPerSession, maxIterations, boolToInt(requireSessionID), keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key session caps %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyTempBudget sets the temporary budget top-up for an API key
// (issue #2723, LiteLLM's temp_budget_increase / temp_budget_expiry): a
// bounded one-off raise to the period cap while now < expiry. The base
// limitMicros is never touched by this write.
//
// The write is a REPLACE, not an increment: re-sending a raise substitutes
// the previous one, and 0/"" clears it — an increase can never stack. expiry
// is stored verbatim RFC3339 (” = none); the RFC3339 shape is validated at
// the dashboard boundary, so an unparseable value here means a hand-edited
// database, and the budget engine treats an unparseable expiry as no raise.
func (r *Repo) SetApiKeyTempBudget(keyID string, raiseMicros int64, expiry string) error {
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE apiKeys SET tempBudgetIncreaseMicros = ?, tempBudgetExpiry = ? WHERE id = ?`,
		raiseMicros, expiry, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key temp budget %s: %w", keyID, err)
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
	_, err := r.db.ExecContext(context.Background(),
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
	_, err := r.db.ExecContext(context.Background(),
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
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE apiKeys SET name = ? WHERE id = ?`,
		name, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key name %s: %w", keyID, err)
	}
	return nil
}

// SetApiKeyNote stores the operator-facing note on a key (issue #2318). Like
// the name it never reaches the wire; an empty value clears it.
func (r *Repo) SetApiKeyNote(keyID, note string) error {
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE apiKeys SET note = ? WHERE id = ?`,
		note, keyID,
	)
	if err != nil {
		return fmt.Errorf("set api key note %s: %w", keyID, err)
	}
	return nil
}
