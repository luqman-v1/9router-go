package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"9router/proxy/internal/models"
)

var errNoSuchApiKey = errors.New("no such api key")

func (r *Repo) ValidateApiKey(key string) (bool, error) {
	return r.ValidateApiKeyContext(context.Background(), key)
}

func (r *Repo) ValidateApiKeyContext(ctx context.Context, key string) (bool, error) {
	var active int
	err := r.db.QueryRowContext(ctx, "SELECT isActive FROM apiKeys WHERE key = ? LIMIT 1", key).Scan(&active)
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return active == 1, nil
}

const apiKeyColumns = `SELECT id, key, name, machineId, isActive, createdAt,
	rateLimitRPM, rateLimitTPM, rateLimitConcurrency,
	tokenQuota, queueTimeoutMs, contextLimit,
	keyHash, lookupHash, keyDisplay,
	expiresAt, lastUsedAt, usedCount, metadata, planId,
	limitMicros, limitTokens, budgetPeriod, alertPct, hardCutoff,
	rateLimitRPH, rateLimitRPD, note, defaultTag,
	maxBudgetPerSession, maxIterations, requireSessionID,
	tempBudgetIncreaseMicros, tempBudgetExpiry`

const apiKeyColumnsLegacy = `SELECT id, key, name, machineId, isActive, createdAt,
	rateLimitRPM, rateLimitTPM, rateLimitConcurrency,
	tokenQuota, queueTimeoutMs,
	keyHash, lookupHash, keyDisplay,
	expiresAt, lastUsedAt, usedCount, metadata, planId`

func (r *Repo) additiveColumnsPresent() bool {
	if r == nil || r.db == nil {
		return false
	}
	r.budgetColsOnce.Do(func() {
		hasBudget, hasContextLimit := r.probeAdditiveColumns()
		// A mid-iteration failure would otherwise leave the probe answering
		// "no additive columns" for a database that has them, which silently
		// degrades every key read to the legacy query.
		r.budgetCols = hasBudget && hasContextLimit
	})
	return r.budgetCols
}

func (r *Repo) probeAdditiveColumns() (hasBudget, hasContextLimit bool) {
	if engineOf(r.db) == EnginePostgres {
		return r.probeAdditiveColumnsPG()
	}
	return r.probeAdditiveColumnsSQLite()
}

func (r *Repo) probeAdditiveColumnsSQLite() (hasBudget, hasContextLimit bool) {
	rows, err := r.db.QueryContext(context.Background(), `PRAGMA table_info(apiKeys)`)
	if err != nil {
		return false, false
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return false, false
		}
		switch name {
		case "limitMicros":
			hasBudget = true
		case "contextLimit":
			hasContextLimit = true
		}
	}
	if rows.Err() != nil {
		return false, false
	}
	return hasBudget, hasContextLimit
}

func (r *Repo) probeAdditiveColumnsPG() (hasBudget, hasContextLimit bool) {
	var count int
	err := r.db.QueryRowContext(context.Background(),
		`SELECT COUNT(1) FROM information_schema.columns
		 WHERE lower(table_name) = 'apikeys' AND lower(column_name) IN ('limitmicros', 'contextlimit')`,
	).Scan(&count)
	if err != nil {
		return false, false
	}
	// count is 0, 1, or 2 — both present means budget and contextLimit both exist.
	return count == 2, count == 2
}

func (r *Repo) apiKeyColumnsFor() string {
	if r.additiveColumnsPresent() {
		return apiKeyColumns
	}
	return apiKeyColumnsLegacy
}

func apiKeyScan(k *models.APIKey, withAdditive bool) (dest []any, apply func()) {
	var nameVal, machineVal sql.NullString
	var rateRPM, rateTPM, rateConc sql.NullInt64
	var rateRPH, rateRPD sql.NullInt64
	var tokenQuota, queueTimeout, contextLimit sql.NullInt64
	var keyHash, lookupHash, keyDisplay sql.NullString
	var expiresAt, lastUsedAt, metadata sql.NullString
	var usedCount sql.NullInt64
	var planID sql.NullString
	var defaultTag sql.NullString
	// #2721 per-session caps. maxBudgetPerSession is plain int64 like
	// limitMicros (0 is the meaningful "not set"); the other two are INTEGER
	// 0/1-style columns read as counts/flags.
	var sessBudgetMicros int64
	var sessMaxIters, sessRequireID int
	// #2723 temporary top-up: the same "0 is not set" convention as the
	// session budget, with the expiry stored verbatim RFC3339 ('' = none).
	var tempRaiseMicros int64
	var tempExpiry string
	// F-2 per-period budget. limitMicros and limitTokens are plain int64 on
	// the model rather than pointers: 0 is the meaningful "not set" value, so
	// there is no NULL to preserve.
	var limitMicros, limitTokens int64
	var budgetPeriod string
	var isActive any
	var alertPct, hardCutoff int
	var noteVal sql.NullString
	dest = []any{&k.ID, &k.Key, &nameVal, &machineVal, &isActive, &k.CreatedAt,
		&rateRPM, &rateTPM, &rateConc, &tokenQuota, &queueTimeout}
	if withAdditive {
		dest = append(dest, &contextLimit)
	}
	dest = append(dest, &keyHash, &lookupHash, &keyDisplay,
		&expiresAt, &lastUsedAt, &usedCount, &metadata, &planID)
	if withAdditive {
		dest = append(dest, &limitMicros, &limitTokens, &budgetPeriod, &alertPct, &hardCutoff)
		// The hourly and daily ceilings ride with the budget columns: they are
		// added by the same EnsureAdditiveColumns pass, so a database that has
		// one has all of them. Appending them here keeps the destination count
		// equal to apiKeyColumns' column count.
		dest = append(dest, &rateRPH, &rateRPD)
		// The note column is added by the same pass (issue #2318).
		dest = append(dest, &noteVal)
		// The per-key default tag rides the same additive pass (#2716).
		dest = append(dest, &defaultTag)
		// The per-session caps ride the same additive pass (#2721).
		dest = append(dest, &sessBudgetMicros, &sessMaxIters, &sessRequireID)
		// The temporary top-up rides the same additive pass (#2723).
		dest = append(dest, &tempRaiseMicros, &tempExpiry)
	}
	apply = func() {
		switch v := isActive.(type) {
		case bool:
			if v {
				k.IsActive = 1
			} else {
				k.IsActive = 0
			}
		case int64:
			k.IsActive = int(v)
		}
		applyApiKeyNulls(k, nameVal, machineVal, rateRPM, rateTPM, rateConc, tokenQuota, queueTimeout, usedCount,
			keyHash, lookupHash, keyDisplay, expiresAt, lastUsedAt, metadata, planID)
		if withAdditive {
			if contextLimit.Valid {
				v := int(contextLimit.Int64)
				k.ContextLimit = &v
			}
			if rateRPH.Valid {
				v := int(rateRPH.Int64)
				k.RateLimitRPH = &v
			}
			if rateRPD.Valid {
				v := int(rateRPD.Int64)
				k.RateLimitRPD = &v
			}
			if noteVal.Valid {
				k.Note = &noteVal.String
			}
			k.LimitMicros = limitMicros
			k.LimitTokens = limitTokens
			k.BudgetPeriod = budgetPeriod
			k.AlertPct = alertPct
			k.HardCutoff = hardCutoff != 0
			if defaultTag.Valid {
				k.DefaultTag = defaultTag.String
			}
			k.MaxBudgetPerSession = sessBudgetMicros
			k.MaxIterations = sessMaxIters
			k.RequireSessionID = sessRequireID != 0
			k.TempBudgetIncreaseMicros = tempRaiseMicros
			k.TempBudgetExpiry = tempExpiry
		}
	}
	return dest, apply
}

func applyApiKeyNulls(k *models.APIKey, nameVal, machineVal sql.NullString,
	rateRPM, rateTPM, rateConc, tokenQuota, queueTimeout, usedCount sql.NullInt64,
	keyHash, lookupHash, keyDisplay sql.NullString,
	expiresAt, lastUsedAt, metadata, planID sql.NullString) {
	if nameVal.Valid {
		k.Name = &nameVal.String
	}
	if machineVal.Valid {
		k.MachineID = &machineVal.String
	}
	if rateRPM.Valid {
		v := int(rateRPM.Int64)
		k.RateLimitRPM = &v
	}
	if rateTPM.Valid {
		v := int(rateTPM.Int64)
		k.RateLimitTPM = &v
	}
	if rateConc.Valid {
		v := int(rateConc.Int64)
		k.RateLimitConcurrency = &v
	}
	if tokenQuota.Valid {
		v := int(tokenQuota.Int64)
		k.TokenQuota = &v
	}
	if queueTimeout.Valid {
		v := int(queueTimeout.Int64)
		k.QueueTimeoutMs = &v
	}
	if keyHash.Valid {
		k.KeyHash = &keyHash.String
	}
	if lookupHash.Valid {
		k.LookupHash = &lookupHash.String
	}
	if keyDisplay.Valid {
		k.KeyDisplay = &keyDisplay.String
	}
	if expiresAt.Valid {
		k.ExpiresAt = &expiresAt.String
	}
	if lastUsedAt.Valid {
		k.LastUsedAt = &lastUsedAt.String
	}
	if usedCount.Valid {
		v := int(usedCount.Int64)
		k.UsedCount = &v
	}
	if metadata.Valid {
		k.Metadata = &metadata.String
	}
	if planID.Valid {
		k.PlanID = &planID.String
	}
}

func (r *Repo) GetApiKeyByKey(key string) (*models.APIKey, error) {
	return r.GetApiKeyByKeyContext(context.Background(), key)
}

func (r *Repo) GetApiKeyByKeyContext(ctx context.Context, key string) (*models.APIKey, error) {
	return r.queryApiKeyContext(ctx, "FROM apiKeys WHERE key = ? LIMIT 1", key)
}

func (r *Repo) FindApiKeyByLookup(lookupHash string) (*models.APIKey, error) {
	return r.FindApiKeyByLookupContext(context.Background(), lookupHash)
}

func (r *Repo) FindApiKeyByLookupContext(ctx context.Context, lookupHash string) (*models.APIKey, error) {
	if lookupHash == "" {
		return nil, nil
	}
	return r.queryApiKeyContext(ctx, "FROM apiKeys WHERE lookupHash = ? LIMIT 1", lookupHash)
}

func (r *Repo) queryApiKey(whereClause string, arg string) (*models.APIKey, error) {
	return r.queryApiKeyContext(context.Background(), whereClause, arg)
}

func (r *Repo) queryApiKeyContext(ctx context.Context, whereClause string, arg string) (*models.APIKey, error) {
	var apiKey models.APIKey
	withAdditive := r.additiveColumnsPresent()
	dest, apply := apiKeyScan(&apiKey, withAdditive)
	err := r.db.QueryRowContext(ctx, r.apiKeyColumnsFor()+" "+whereClause, arg).Scan(dest...)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get api key: %w", err)
	}
	apply()
	return &apiKey, nil
}

const hashedKeyPrefix = "\x00argon2id:"

func hashedKeySentinel(lookupHash string) string {
	return hashedKeyPrefix + lookupHash
}

// IsHashedKeyRow reports whether a row is a pre-#199 hashed row: its `key`
// column holds the sentinel rather than a secret, so the plaintext is
// unrecoverable. Such a row still authenticates through its argon2id verifier
// (see middleware.resolveApiKey) but cannot be revealed in the dashboard.
func IsHashedKeyRow(k *models.APIKey) bool {
	return k != nil && strings.HasPrefix(k.Key, hashedKeyPrefix)
}

func (r *Repo) HashApiKeyRow(id, keyHash, lookupHash, keyDisplay string) error {
	res, err := r.db.Exec(
		`UPDATE apiKeys SET key = ?, keyHash = ?, lookupHash = ?, keyDisplay = ? WHERE id = ?`,
		hashedKeySentinel(lookupHash), keyHash, lookupHash, keyDisplay, id,
	)
	if err != nil {
		return fmt.Errorf("hash api key row %s: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("hash api key row %s: %w", id, errNoSuchApiKey)
	}
	return nil
}

func (r *Repo) GetApiKeyByID(id string) (*models.APIKey, error) {
	return r.queryApiKey("FROM apiKeys WHERE id = ? LIMIT 1", id)
}

func (r *Repo) RotateApiKeySecret(id, plaintext, keyDisplay string) error {
	res, err := r.db.Exec(
		`UPDATE apiKeys SET key = ?, keyDisplay = ?, keyHash = '', lookupHash = '' WHERE id = ?`,
		plaintext, keyDisplay, id,
	)
	if err != nil {
		return fmt.Errorf("rotate api key secret %s: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("rotate api key secret %s: %w", id, errNoSuchApiKey)
	}
	return nil
}

func (r *Repo) SetApiKeyDisplay(id, keyDisplay string) error {
	res, err := r.db.Exec(`UPDATE apiKeys SET keyDisplay = ? WHERE id = ?`, keyDisplay, id)
	if err != nil {
		return fmt.Errorf("set api key display %s: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("set api key display %s: %w", id, errNoSuchApiKey)
	}
	return nil
}
