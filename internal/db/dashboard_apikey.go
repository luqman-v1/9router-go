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

func (r *Repo) resolveCreateKeyBudget(p CreateApiKeyParams) (int64, string) {
	if p.LimitMicros != nil {
		return *p.LimitMicros, normalizeBudgetPeriod(p.BudgetPeriod)
	}
	return r.defaultKeyBudget()
}

func (r *Repo) defaultKeyBudget() (int64, string) {
	s, err := r.GetSettings()
	if err != nil || s == nil {
		log.Warn("db", "default key budget: settings read failed", "error", err)
		return 0, ""
	}
	return s.DefaultKeyBudgetMicros, s.DefaultKeyBudgetPeriod
}

func normalizeBudgetPeriod(p *string) string {
	if p == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(*p))
}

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

func (r *Repo) CreateApiKey(id, key, name, machineID string) error {
	return r.CreateApiKeyWithLimits(context.Background(), CreateApiKeyParams{
		ID:        id,
		Key:       key,
		Name:      name,
		MachineID: machineID,
	})
}

func (r *Repo) DeleteApiKey(id string) error {
	// Land any pending request count before the row disappears.
	r.FlushApiKeyUsage(id)
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM apiKeys WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete api key %s: %w", id, err)
	}
	return nil
}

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

func (r *Repo) SetApiKeyRateLimit(keyID string, rpm, tpm, concurrency int) error {
	return r.SetApiKeyRateWindows(keyID, rpm, tpm, 0, 0, concurrency)
}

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
