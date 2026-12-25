package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/keikey"
	"9router/proxy/internal/models"
)

// ErrApiKeyImportConflict reports an import that cannot be applied without
// changing stored state: the id or the secret already identifies another row,
// the secret is malformed, or it is the operator's reserved environment key.
// The handler maps it to 409.
var ErrApiKeyImportConflict = errors.New("api key import conflict")

// ErrApiKeyImportInvalid reports a body the importer cannot act on: a malformed
// secret or an id that is not a UUID. The handler maps it to 400.
var ErrApiKeyImportInvalid = errors.New("api key import invalid")

var apiKeyImportPattern = regexp.MustCompile(`^sk-[A-Za-z0-9_-]{29,253}$`)

const reservedApiKeyEnv = "9ROUTER_API_KEY"

// ImportApiKeyParams is one import request. ID is optional: an empty one mints
// a UUID. Supplying the same id with the same key is the idempotent retry
// (200 OK); a duplicate secret without a matching id is always a conflict.
type ImportApiKeyParams struct {
	ID   string
	Key  string
	Name string
	// Note is the operator-facing annotation the dashboard edits beside the
	// name (#2626). It travels with the export so a key moved between
	// instances keeps it; empty stores NULL.
	Note          string
	MachineID     string
	AllowedModels []string
}

// ImportApiKeyResult reports whether this call created the row. Created is
// false when an explicit id resolved to the row holding that same key, which
// is the idempotent-retry answer rather than an error.
type ImportApiKeyResult struct {
	Created bool
	Key     *models.APIKey
}

func (r *Repo) ImportApiKey(ctx context.Context, p ImportApiKeyParams) (ImportApiKeyResult, error) {
	if r == nil || r.db == nil {
		return ImportApiKeyResult{}, fmt.Errorf("import api key: nil repo")
	}
	if !apiKeyImportPattern.MatchString(p.Key) {
		return ImportApiKeyResult{}, fmt.Errorf("import api key: %w: key must be 32..256 characters: sk- plus letters, digits, '_' or '-'", ErrApiKeyImportInvalid)
	}
	id := p.ID
	if id == "" {
		id = uuid.NewString()
	} else if _, err := uuid.Parse(id); err != nil {
		return ImportApiKeyResult{}, fmt.Errorf("import api key: %w: id must be a UUID", ErrApiKeyImportInvalid)
	}
	if reserved := os.Getenv(reservedApiKeyEnv); reserved != "" && reserved == p.Key {
		return ImportApiKeyResult{}, fmt.Errorf("import api key: %w: the key is reserved for %s", ErrApiKeyImportConflict, reservedApiKeyEnv)
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ImportApiKeyResult{}, fmt.Errorf("import api key %s: begin transaction: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	result, stored, err := r.importApiKeyTx(ctx, tx, id, p)
	if err != nil {
		return ImportApiKeyResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return ImportApiKeyResult{}, fmt.Errorf("import api key %s: commit: %w", id, err)
	}
	result.Key = stored
	return result, nil
}

func (r *Repo) importApiKeyTx(ctx context.Context, tx *sql.Tx, id string, p ImportApiKeyParams) (ImportApiKeyResult, *models.APIKey, error) {
	// The id decides first: a row already holding it either authenticates the
	// supplied secret, which is the idempotent answer, or it does not, which is
	// a conflict. Nothing is written on either path.
	var existingKey string
	var existingHash, existingLookup sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT key, keyHash, lookupHash FROM apiKeys WHERE id = ?`, id,
	).Scan(&existingKey, &existingHash, &existingLookup)
	switch {
	case err == nil:
		if !importRowHoldsKey(existingKey, existingHash, existingLookup, p.Key) {
			return ImportApiKeyResult{}, nil, fmt.Errorf("import api key: %w: id %s already holds a different key", ErrApiKeyImportConflict, id)
		}
		return r.importExisting(ctx, tx, id)
	case !errors.Is(err, sql.ErrNoRows):
		return ImportApiKeyResult{}, nil, fmt.Errorf("import api key %s: read by id: %w", id, err)
	}

	// The secret decides next. A row that already holds the secret is a
	// duplicate: the caller must resolve it, not get a silent redirect to the
	// other row. The only idempotent-replay answer is the id path above, where
	// an explicit id matched the row holding that same secret (OmniRoute
	// apiKeyImport.ts answers 409 for a duplicate secret; Issue #1557).
	secretID, err := importLookupSecret(ctx, tx, p.Key)
	if err != nil {
		return ImportApiKeyResult{}, nil, err
	}
	if secretID != "" {
		return ImportApiKeyResult{}, nil, fmt.Errorf("import api key: %w: key already belongs to %s", ErrApiKeyImportConflict, secretID)
	}

	stored, err := r.importInsertRow(ctx, tx, id, p)
	if err != nil {
		return ImportApiKeyResult{}, nil, err
	}
	return ImportApiKeyResult{Created: true}, stored, nil
}

func (r *Repo) importExisting(ctx context.Context, tx *sql.Tx, id string) (ImportApiKeyResult, *models.APIKey, error) {
	stored, err := r.importReadBack(ctx, tx, id)
	if err != nil {
		return ImportApiKeyResult{}, nil, err
	}
	return ImportApiKeyResult{Created: false}, stored, nil
}

func importRowHoldsKey(storedKey string, storedHash, storedLookup sql.NullString, key string) bool {
	if storedHash.Valid && storedHash.String != "" {
		return keikey.Verify(key, storedHash.String)
	}
	if storedKey == key {
		return true
	}
	return storedLookup.Valid && storedLookup.String != "" && storedLookup.String == keikey.LookupHash(key)
}

func importLookupSecret(ctx context.Context, tx *sql.Tx, key string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM apiKeys WHERE lookupHash = ? OR key = ? LIMIT 1`,
		keikey.LookupHash(key), key,
	).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("import api key: read by secret: %w", err)
	}
	return "", nil
}

func (r *Repo) importInsertRow(ctx context.Context, tx *sql.Tx, id string, p ImportApiKeyParams) (*models.APIKey, error) {
	verifier, err := keikey.Hash(p.Key)
	if err != nil {
		return nil, fmt.Errorf("import api key %s: hash secret: %w", id, err)
	}
	lookup := keikey.LookupHash(p.Key)
	now := time.Now().UTC().Format(time.RFC3339)

	var nameVal, machineVal, noteVal any
	if p.Name != "" {
		nameVal = p.Name
	}
	if p.MachineID != "" {
		machineVal = p.MachineID
	}
	if p.Note != "" {
		noteVal = p.Note
	}
	// isActive is a `?` bound to true rather than a literal 1: apiKeys.isActive
	// is INTEGER on SQLite and BOOLEAN on PostgreSQL, and the literal 1 is an
	// integer expression PostgreSQL refuses to coerce to boolean. The binding
	// stores 1 on SQLite and TRUE on PostgreSQL.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO apiKeys (id, key, name, note, machineId, isActive, createdAt, keyHash, lookupHash, keyDisplay)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, hashedKeySentinel(lookup), nameVal, noteVal, machineVal, true, now, verifier, lookup, keikey.Mask(p.Key),
	); err != nil {
		return nil, fmt.Errorf("import api key %s: insert: %w", id, err)
	}
	if err := importInsertAllowlist(ctx, tx, id, p.AllowedModels, now); err != nil {
		return nil, err
	}
	// Copy-on-create default budget (issue #2724): an import carries no
	// budget fields, so it takes the configured default exactly like a
	// dashboard-created key — an import must not be the bypass around it.
	// The idempotent-retry path above returns the stored row untouched, so a
	// re-import never rewrites a budget the operator has since changed.
	micros, period := r.defaultKeyBudget()
	if err := applyCreateKeyBudget(ctx, tx, id, micros, period); err != nil {
		return nil, err
	}
	return r.importReadBack(ctx, tx, id)
}

func importInsertAllowlist(ctx context.Context, tx *sql.Tx, id string, allowed []string, now string) error {
	seen := make(map[string]bool, len(allowed))
	for _, m := range allowed {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO `+modelAccessTable+` (api_key_id, model, created_at) VALUES (?, ?, ?)`,
			id, m, now,
		); err != nil {
			return fmt.Errorf("import api key %s: insert allowlist %q: %w", id, m, err)
		}
	}
	return nil
}

func (r *Repo) importReadBack(ctx context.Context, tx *sql.Tx, id string) (*models.APIKey, error) {
	var k models.APIKey
	withAdditive := r.additiveColumnsPresent()
	dest, apply := apiKeyScan(&k, withAdditive)
	err := tx.QueryRowContext(ctx, r.apiKeyColumnsFor()+` FROM apiKeys WHERE id = ? LIMIT 1`, id).Scan(dest...)
	if err != nil {
		return nil, fmt.Errorf("import api key %s: read back: %w", id, err)
	}
	apply()
	return &k, nil
}
