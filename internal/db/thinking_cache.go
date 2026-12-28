package db

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/vault"
)

// thinkingCacheTables backs the encrypted thinking-replay tier (G3094, port of
// upstream decolua/9router 2156c9898 thinkingRepo.js). Claude signed turns and
// Codex reasoning owner records live here so replay survives a restart. Payloads
// are sealed with the credential vault's DEK machinery; with no vault configured
// the row is plaintext, matching the vault's fail-open contract.
var thinkingCacheTables = []tableDef{
	{
		name: "thinkingCache",
		columns: [][2]string{
			{"key", "TEXT PRIMARY KEY"},
			{"kind", "TEXT NOT NULL"},
			{"expiresAt", "TEXT NOT NULL"},
			{"sizeBytes", "INTEGER NOT NULL"},
			{"payload", "TEXT NOT NULL"},
			{"updatedAt", "TEXT NOT NULL"},
		},
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_tc_expires ON thinkingCache(expiresAt)",
		},
	},
}

// Thinking cache bounds, mirroring upstream thinkingRepo.js.
const (
	ThinkingTTL      = 7 * 24 * time.Hour
	ThinkingMaxRows  = 10_000
	ThinkingMaxBytes = 32 << 20
)

// EnsureThinkingCacheTables creates the thinking replay table. Exported so a
// test fixture that builds only part of the schema still gets the shape the
// runtime queries.
func EnsureThinkingCacheTables(dbh *sql.DB) error {
	if dbh == nil {
		return fmt.Errorf("thinking cache tables: nil db")
	}
	for _, t := range thinkingCacheTables {
		if err := ensureTable(dbh, t); err != nil {
			return err
		}
	}
	return nil
}

// thinkingIDKey keys the HMAC that derives record ids. A keyed MAC rather
// than a bare hash: the inputs are client-supplied values (e.g. Codex
// encrypted_content), and the digest is a lookup key, not a password hash.
var thinkingIDKey = []byte("9router/thinkingCache/record-id/v1")

// thinkingCacheKey maps (kind, id) to the row key with HMAC-SHA256, so raw
// ids never sit in the table and one kind cannot collide with another.
func thinkingCacheKey(kind, id string) string {
	mac := hmac.New(sha256.New, thinkingIDKey)
	mac.Write([]byte(kind + "\x00" + id))
	return hex.EncodeToString(mac.Sum(nil))
}

// sealThinking wraps value with the vault when one is attached. Without a
// vault the payload passes through unchanged: an install that never set a
// master key keeps working, exactly like the credential slots.
func (r *Repo) sealThinking(v *vault.Vault, value string) (string, error) {
	if v == nil || !v.Enabled() {
		return value, nil
	}
	wrapped, ciphertext, err := v.Seal(value)
	if err != nil {
		return "", fmt.Errorf("seal thinking: %w", err)
	}
	return wrapped + "|" + ciphertext, nil
}

// sealedThinkingParts identifies a sealed payload by shape rather than by the
// bare "|" separator alone: plaintext values persisted before a vault was
// attached (or with no vault at all) may legitimately contain "|", so only two
// base64 blobs large enough to hold a wrapped DEK and a GCM ciphertext count
// as sealed.
func sealedThinkingParts(payload string) (wrapped, ciphertext string, ok bool) {
	wrapped, ciphertext, ok = strings.Cut(payload, "|")
	if !ok || wrapped == "" || ciphertext == "" {
		return "", "", false
	}
	w, err := base64.StdEncoding.DecodeString(wrapped)
	if err != nil || len(w) < 28 {
		return "", "", false
	}
	c, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil || len(c) < 28 {
		return "", "", false
	}
	return wrapped, ciphertext, true
}

// openThinking reverses sealThinking. A payload without the sealed shape is a
// plaintext row (no vault at write time) and passes through.
func openThinking(v *vault.Vault, payload string) (string, error) {
	wrapped, ciphertext, ok := sealedThinkingParts(payload)
	if !ok {
		return payload, nil
	}
	if v == nil || !v.Enabled() {
		return "", vault.ErrDisabled
	}
	value, err := v.Open(wrapped, ciphertext)
	if err != nil {
		return "", fmt.Errorf("open thinking: %w", err)
	}
	return value, nil
}

// SaveThinking upserts one encrypted entry under (kind, id) with the 7-day TTL
// and prunes expired/over-cap rows on the same write, like upstream
// writeThinking. Null-value deletes go through DeleteThinking.
func (r *Repo) SaveThinking(ctx context.Context, kind, id, value string) error {
	if kind == "" || id == "" || value == "" {
		return fmt.Errorf("save thinking: kind, id and value are required")
	}
	payload, err := r.sealThinking(r.Vault(), value)
	if err != nil {
		return err
	}
	if len(payload) > 3<<20 {
		return fmt.Errorf("save thinking: oversized entry (%d bytes)", len(payload))
	}
	now := time.Now()
	_, err = r.db.ExecContext(
		ctx,
		`INSERT INTO thinkingCache(key, kind, expiresAt, sizeBytes, payload, updatedAt) VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET kind = excluded.kind, expiresAt = excluded.expiresAt,
		     sizeBytes = excluded.sizeBytes, payload = excluded.payload, updatedAt = excluded.updatedAt`,
		thinkingCacheKey(kind, id), kind, now.Add(ThinkingTTL).UTC().Format(time.RFC3339),
		len(payload), payload, nowUTC(),
	)
	if err != nil {
		return fmt.Errorf("save thinking: %w", err)
	}
	if _, err := r.PruneThinking(ctx, now); err != nil {
		return err
	}
	_, err = r.TrimThinking(ctx, ThinkingMaxRows, ThinkingMaxBytes)
	return err
}

// LoadThinking returns the decrypted value stored under (kind, id), or
// ("", false, nil) when absent or expired.
func (r *Repo) LoadThinking(ctx context.Context, kind, id string) (string, bool, error) {
	var (
		payload string
		expires string
	)
	err := r.db.QueryRowContext(
		ctx,
		`SELECT payload, expiresAt FROM thinkingCache WHERE key = ? AND expiresAt > ? LIMIT 1`,
		thinkingCacheKey(kind, id), nowUTC(),
	).Scan(&payload, &expires)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("load thinking: %w", err)
	}
	value, err := openThinking(r.Vault(), payload)
	if err != nil {
		// A row that cannot be decrypted (rotated-away key, corruption) is a
		// miss, not a request failure: replay is best-effort.
		return "", false, nil
	}
	return value, true, nil
}

// LoadThinkingByKind returns up to limit decrypted values of one kind, newest
// write first. Used once at boot to hydrate the in-memory hot cache.
func (r *Repo) LoadThinkingByKind(ctx context.Context, kind string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = ThinkingMaxRows
	}
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT payload FROM thinkingCache WHERE kind = ? AND expiresAt > ? ORDER BY updatedAt DESC, key DESC LIMIT ?`,
		kind, nowUTC(), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("load thinking by kind: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]string, 0, 64)
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, fmt.Errorf("load thinking by kind: %w", err)
		}
		if value, err := openThinking(r.Vault(), payload); err == nil {
			out = append(out, value)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load thinking by kind: %w", err)
	}
	return out, nil
}

// DeleteThinking drops one entry (upstream writeThinking with a null value).
func (r *Repo) DeleteThinking(ctx context.Context, kind, id string) error {
	if _, err := r.db.ExecContext(ctx,
		`DELETE FROM thinkingCache WHERE key = ?`, thinkingCacheKey(kind, id)); err != nil {
		return fmt.Errorf("delete thinking: %w", err)
	}
	return nil
}

// PruneThinking deletes expired rows and reports how many went.
func (r *Repo) PruneThinking(ctx context.Context, now time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM thinkingCache WHERE expiresAt <= ?`, now.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("prune thinking: %w", err)
	}
	return res.RowsAffected()
}

// TrimThinking deletes the oldest rows beyond the row and byte caps. The walk
// runs newest-first (updatedAt, key) and keeps every row until a cap is
// crossed, which stays portable across SQLite and PostgreSQL — no rowid, no
// window functions.
func (r *Repo) TrimThinking(ctx context.Context, maxRows int, maxBytes int64) (int64, error) {
	if maxRows < 0 {
		maxRows = 0
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT key, sizeBytes FROM thinkingCache ORDER BY updatedAt DESC, key DESC`)
	if err != nil {
		return 0, fmt.Errorf("trim thinking: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var doomed []string
	seen := 0
	var bytes int64
	for rows.Next() {
		var key string
		var size int64
		if err := rows.Scan(&key, &size); err != nil {
			return 0, fmt.Errorf("trim thinking: %w", err)
		}
		seen++
		bytes += size
		if seen > maxRows || bytes > maxBytes {
			doomed = append(doomed, key)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("trim thinking: %w", err)
	}

	var trimmed int64
	for _, key := range doomed {
		res, err := r.db.ExecContext(ctx, `DELETE FROM thinkingCache WHERE key = ?`, key)
		if err != nil {
			return trimmed, fmt.Errorf("trim thinking: %w", err)
		}
		n, _ := res.RowsAffected()
		trimmed += n
	}
	return trimmed, nil
}

// ThinkingKind values used by the replay stores.
const (
	ThinkingKindClaude = "claude"
	// ThinkingKindCodexOwner holds Codex reasoning owner records keyed by the
	// digest of the encrypted_content value (upstream "responses-owner").
	ThinkingKindCodexOwner = "responses-owner"
)
