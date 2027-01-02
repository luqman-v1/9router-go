package db

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

const (
	// oauthLockBaseDelay is the cooldown after the first rejection. Each
	// further consecutive rejection doubles it, capped at oauthLockMaxDelay.
	oauthLockBaseDelay = 5 * time.Minute
	oauthLockMaxDelay  = 24 * time.Hour
	// oauthLockMaxShift bounds the exponent so a corrupted counter cannot
	// overflow the shift in OAuthLockDelay.
	oauthLockMaxShift = 16
)

// OAuthLockDelay returns the cooldown for the nth consecutive OAuth rejection
// (1-based): 5m, 10m, 20m, 40m, ... capped at 24h.
func OAuthLockDelay(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	if failures > oauthLockMaxShift {
		failures = oauthLockMaxShift
	}
	delay := oauthLockBaseDelay << (failures - 1)
	if delay > oauthLockMaxDelay {
		return oauthLockMaxDelay
	}
	return delay
}

var connDataBlobCache = struct {
	mu      sync.RWMutex
	entries map[string]map[string]any
}{entries: make(map[string]map[string]any, 64)}

const connDataBlobCacheMax = 512

func parseConnData(rawData string) (map[string]any, bool) {
	if rawData == "" {
		return nil, false
	}
	connDataBlobCache.mu.RLock()
	raw, ok := connDataBlobCache.entries[rawData]
	connDataBlobCache.mu.RUnlock()
	if ok {
		return raw, true
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rawData), &parsed); err != nil {
		return nil, false
	}
	connDataBlobCache.mu.Lock()
	if len(connDataBlobCache.entries) >= connDataBlobCacheMax {
		connDataBlobCache.entries = make(map[string]map[string]any, connDataBlobCacheMax)
	}
	connDataBlobCache.entries[rawData] = parsed
	connDataBlobCache.mu.Unlock()
	return parsed, true
}

func readTimestampField(raw map[string]any, key string) (time.Time, bool) {
	value, ok := raw[key].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return time.Time{}, false
	}
	stamp, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, false
	}
	return stamp, true
}

// ConnectionOAuthLockUntil reads the OAuth rejection cooldown a connection
// carries in its data blob, failing open on a missing or malformed value.
func ConnectionOAuthLockUntil(rawData string) (time.Time, bool) {
	raw, ok := parseConnData(rawData)
	if !ok {
		return time.Time{}, false
	}
	return readTimestampField(raw, "oauthLockedUntil")
}

// ConnectionRequiresReauth reports whether a connection is stamped
// reauth_required — the marker RecordConnectionOAuthFailure writes for a
// terminal grant rejection (invalid_grant, refresh_token_reused, revoked).
// Such an account is not "cooling down until reset": no wait repairs it, so
// force-fallback and other soonest-reset pickers must never resurrect it.
// Missing or malformed values fail open (false) so a corrupt blob never
// takes routing down.
func ConnectionRequiresReauth(rawData string) bool {
	raw, ok := parseConnData(rawData)
	if !ok {
		return false
	}
	status, _ := raw["testStatus"].(string)
	return status == providers.StatusReauthRequired
}

// ConnectionIgnoresRateLimit reports whether the operator flagged this
// connection to keep serving while it is rate limited (the dashboard
// "ignore rate limit" toggle). It is honoured on exactly one park: the
// account-scoped quota cooldown the selector reads through
// ConnectionAccountCooldownUntil. A model lock, an OAuth reauth park, an
// account-ban lockout and a quota cache stay binding, because waiting those
// out cannot help — the upstream answer is already known.
func ConnectionIgnoresRateLimit(rawData string) bool {
	raw, ok := parseConnData(rawData)
	if !ok {
		return false
	}
	v, ok := raw["ignoreRateLimit"].(bool)
	return ok && v
}

// ConnectionAccountCooldownUntil returns the account-scoped rate-limit
// cooldown only — the field LockConnectionRateLimit writes — so a caller that
// must bypass exactly that park asks a narrower question than
// ConnectionBlockedUntil.
func ConnectionAccountCooldownUntil(rawData string) (time.Time, bool) {
	raw, ok := parseConnData(rawData)
	if !ok {
		return time.Time{}, false
	}
	return readTimestampField(raw, "rateLimitedUntil")
}

// ConnectionBlockedUntil returns the earliest instant the account becomes
// selectable again across the account-scoped cooldowns, so the selector can
// ask one question instead of one per park.
//
// Every park it folds in is answered by waiting it out — the quota window, a
// rejected grant's backoff, an account-ban lockout — so this helper carries no
// operator bypass. A caller that must bypass one of them reads that park's own
// helper instead (ConnectionAccountCooldownUntil for the quota cooldown the
// operator can flag through ignoreRateLimit), which keeps the bypass from
// leaking into callers nobody wrote it for.
func ConnectionBlockedUntil(rawData string) (time.Time, bool) {
	raw, ok := parseConnData(rawData)
	if !ok {
		return time.Time{}, false
	}
	earliest, found := readTimestampField(raw, "rateLimitedUntil")
	if until, ok := readTimestampField(raw, "oauthLockedUntil"); ok && (!found || until.Before(earliest)) {
		return until, true
	}
	if until, ok := readTimestampField(raw, "accountLockedUntil"); ok && (!found || until.Before(earliest)) {
		return until, true
	}
	return earliest, found
}

// ConnectionAccountLockUntil reads the account-ban lockout timestamp a
// connection carries in its data blob, failing open on a missing or malformed
// value.
func ConnectionAccountLockUntil(rawData string) (time.Time, bool) {
	raw, ok := parseConnData(rawData)
	if !ok {
		return time.Time{}, false
	}
	return readTimestampField(raw, "accountLockedUntil")
}

func (r *Repo) connectionOAuthState(connID string) (time.Time, int) {
	if connID == "" {
		return time.Time{}, 0
	}
	var rawData string
	if err := r.db.QueryRowContext(context.Background(), "SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&rawData); err != nil {
		return time.Time{}, 0
	}
	raw, ok := parseConnData(rawData)
	if !ok {
		return time.Time{}, 0
	}
	until, _ := readTimestampField(raw, "oauthLockedUntil")
	failures, ok := raw["oauthFailureCount"].(float64)
	if !ok || failures < 0 {
		return until, 0
	}
	return until, int(failures)
}

func (r *Repo) connectionAccountBanState(connID string) (time.Time, int) {
	if connID == "" {
		return time.Time{}, 0
	}
	var rawData string
	if err := r.db.QueryRowContext(context.Background(), "SELECT data FROM providerConnections WHERE id = ?", connID).Scan(&rawData); err != nil {
		return time.Time{}, 0
	}
	raw, ok := parseConnData(rawData)
	if !ok {
		return time.Time{}, 0
	}
	until, _ := readTimestampField(raw, "accountLockedUntil")
	failures, ok := raw["accountBanFailureCount"].(float64)
	if !ok || failures < 0 {
		return until, 0
	}
	return until, int(failures)
}

func (r *Repo) GetConnectionOAuthFailures(connID string) int {
	_, failures := r.connectionOAuthState(connID)
	return failures
}

func (r *Repo) RecordConnectionOAuthFailure(connID string, status int, err error) (time.Time, int, error) {
	if connID == "" {
		return time.Time{}, 0, nil
	}
	now := time.Now().UTC()
	lockedUntil, failures := r.connectionOAuthState(connID)
	if !lockedUntil.After(now) {
		failures++
	}
	until := now.Add(OAuthLockDelay(failures))
	stamp := now.Format(time.RFC3339)
	deadGrant := providers.IsRefreshGrantDead(err)
	lastError, marshalErr := json.Marshal(map[string]any{
		"status":    status,
		"message":   err.Error(),
		"timestamp": stamp,
	})
	if marshalErr != nil {
		return time.Time{}, 0, fmt.Errorf("marshal last error for %s: %w", connID, marshalErr)
	}

	query := `UPDATE providerConnections
		SET data = json_set(data,
			'$.oauthLockedUntil', ?,
			'$.oauthFailureCount', ?,
			'$.lastError', json(?)),
			updatedAt = ?
		WHERE id = ?`
	args := []any{until.UTC().Format(time.RFC3339), failures, string(lastError), stamp, connID}
	if deadGrant {
		query = `UPDATE providerConnections
			SET data = json_set(data,
				'$.oauthLockedUntil', ?,
				'$.oauthFailureCount', ?,
				'$.testStatus', ?,
				'$.lastError', json(?)),
				updatedAt = ?
			WHERE id = ?`
		args = []any{until.UTC().Format(time.RFC3339), failures, providers.StatusReauthRequired, string(lastError), stamp, connID}
	}
	_, execErr := r.db.ExecContext(context.Background(), query, args...)
	if execErr != nil {
		return time.Time{}, 0, fmt.Errorf("lock connection oauth %s: %w", connID, execErr)
	}
	return until, failures, nil
}

// RecordConnectionOAuthFailureIfUnchanged parks a connection only when its row
// still matches the pre-exchange snapshot, so a dead-grant error from an
// in-flight refresh can never park a concurrently reconnected row
// (GHSA-gchx-v9mh-5rg8).
func (r *Repo) RecordConnectionOAuthFailureIfUnchanged(ctx context.Context, before *models.ProviderConnection, status int, cause error) (time.Time, int, error) {
	if before == nil || before.ID == "" || cause == nil {
		return time.Time{}, 0, nil
	}
	raw, ok := decodeObject(before.Data)
	if !ok {
		return time.Time{}, 0, fmt.Errorf("lock connection oauth %s: decode snapshot", before.ID)
	}
	now := time.Now().UTC()
	lockedUntil, _ := readTimestampField(raw, "oauthLockedUntil")
	failures := 0
	if count, ok := raw["oauthFailureCount"].(float64); ok && count >= 0 {
		failures = int(count)
	}
	if !lockedUntil.After(now) {
		failures++
	}
	until := now.Add(OAuthLockDelay(failures))
	stamp := now.Format(time.RFC3339)
	raw["oauthLockedUntil"] = until.UTC().Format(time.RFC3339)
	raw["oauthFailureCount"] = failures
	raw["lastError"] = map[string]any{
		"status":    status,
		"message":   cause.Error(),
		"timestamp": stamp,
	}
	if providers.IsRefreshGrantDead(cause) {
		raw["testStatus"] = providers.StatusReauthRequired
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("lock connection oauth %s: marshal: %w", before.ID, err)
	}
	if err := r.UpdateOAuthDataIfUnchanged(ctx, before, string(encoded)); err != nil {
		return time.Time{}, 0, err
	}
	return until, failures, nil
}

// ClearOAuthQuarantine drops the OAuth park markers from a credential payload
// in place. Only the reauth_required status is cleared; any other status and
// every unrelated lock field survives.
func ClearOAuthQuarantine(data map[string]any) {
	data["oauthLockedUntil"], data["oauthFailureCount"] = nil, 0
	if data["testStatus"] == providers.StatusReauthRequired {
		data["testStatus"] = nil
	}
}

func (r *Repo) ClearConnectionOAuthLock(connID string) error {
	if connID == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE providerConnections
		SET data = json_set(data,
			'$.oauthLockedUntil', NULL,
			'$.oauthFailureCount', 0,
			'$.testStatus', NULL),
			updatedAt = ?
		WHERE id = ?`,
		now, connID,
	)
	if err != nil {
		return fmt.Errorf("clear connection oauth lock %s: %w", connID, err)
	}
	return nil
}

func (r *Repo) GetConnectionAccountBanFailures(connID string) int {
	_, failures := r.connectionAccountBanState(connID)
	return failures
}

func (r *Repo) RecordConnectionAccountBanFailure(ctx context.Context, connID string) (time.Time, int, error) {
	if connID == "" {
		return time.Time{}, 0, nil
	}
	// Retry when another writer changes the JSON between the read and update.
	// This update never replaces unrelated fields.
	const maxAttempts = 128
	for range maxAttempts {
		var data string
		err := r.db.QueryRowContext(ctx, `SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&data)
		if err != nil {
			return time.Time{}, 0, fmt.Errorf("read connection account ban %s: %w", connID, err)
		}
		failures := 0
		if raw, ok := parseConnData(data); ok {
			if count, ok := raw["accountBanFailureCount"].(float64); ok && count >= 0 {
				failures = int(count)
			}
		}
		failures++
		now := time.Now().UTC()
		until := now.Add(providers.GetEscalatingLockoutCooldown(failures))
		result, err := r.db.ExecContext(ctx,
			`UPDATE providerConnections
			SET data = json_set(data,
				'$.accountLockedUntil', ?,
				'$.accountBanFailureCount', ?),
				updatedAt = ?
			WHERE id = ? AND data = ?`,
			until.Format(time.RFC3339), failures, now.Format(time.RFC3339), connID, data,
		)
		if err != nil {
			return time.Time{}, 0, fmt.Errorf("lock connection account ban %s: %w", connID, err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return time.Time{}, 0, fmt.Errorf("count account ban updates %s: %w", connID, err)
		}
		if rows == 1 {
			return until, failures, nil
		}
	}
	return time.Time{}, 0, fmt.Errorf("lock connection account ban %s: contention exceeded %d attempts", connID, maxAttempts)
}

func (r *Repo) ClearConnectionAccountBanLock(connID string) error {
	if connID == "" {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE providerConnections
		SET data = json_set(data,
			'$.accountLockedUntil', NULL,
			'$.accountBanFailureCount', 0),
			updatedAt = ?
		WHERE id = ?`,
		now, connID,
	)
	if err != nil {
		return fmt.Errorf("clear connection account ban lock %s: %w", connID, err)
	}
	return nil
}
