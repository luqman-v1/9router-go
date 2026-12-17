package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	json "encoding/json/v2"
)

// promptTemplateTables is the Go-only table backing the prompt template
// library (issue #2706): versioned templates addressed by slug, every save
// creating a new content-hash version with the previous ones retained for
// rollback. A table rather than a kv scope because reads happen by slug on
// every template:// chat request and rows must keep per-version history.
var promptTemplateTables = []tableDef{
	{
		name: "prompt_templates",
		columns: [][2]string{
			{"id", "INTEGER PRIMARY KEY"},
			{"slug", "TEXT NOT NULL"},
			{"version", "INTEGER NOT NULL DEFAULT 1"},
			{"content", "TEXT NOT NULL"},
			{"contentHash", "TEXT NOT NULL"},
			{"variables", "TEXT"},
			{"description", "TEXT"},
			{"isActive", "INTEGER NOT NULL DEFAULT 1"},
			{"createdAt", "TEXT NOT NULL"},
		},
		primaryKey: "UNIQUE (slug, version)",
		indexes: []string{
			"CREATE INDEX IF NOT EXISTS idx_pt_slug ON prompt_templates(slug)",
			"CREATE INDEX IF NOT EXISTS idx_pt_active ON prompt_templates(slug, isActive)",
			"CREATE INDEX IF NOT EXISTS idx_pt_hash ON prompt_templates(contentHash)",
		},
	},
}

// EnsurePromptTemplateTables creates the prompt template library table.
// Exported so a test fixture that builds only part of the schema still gets
// the shape the runtime queries.
func EnsurePromptTemplateTables(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("prompt template tables: nil db")
	}
	for _, t := range promptTemplateTables {
		if err := ensureTable(db, t); err != nil {
			return err
		}
	}
	return nil
}

// PromptTemplateRow is one stored template version.
type PromptTemplateRow struct {
	ID          int64    `json:"id"`
	Slug        string   `json:"slug"`
	Version     int64    `json:"version"`
	Content     string   `json:"content"`
	ContentHash string   `json:"contentHash"`
	Variables   []string `json:"variables"`
	Description *string  `json:"description"`
	IsActive    bool     `json:"isActive"`
	CreatedAt   string   `json:"createdAt"`
}

// PromptTemplateSummary is one slug's rollup for the library list view.
type PromptTemplateSummary struct {
	Slug          string `json:"slug"`
	ActiveVersion int64  `json:"activeVersion"`
	TotalVersions int64  `json:"totalVersions"`
}

// SavePromptTemplate stores content under slug with version tracking: an
// identical content hash returns the existing version untouched, a changed
// content deactivates the previous active version and inserts the next one.
// The active mark moves to the new row, older versions stay for rollback.
func (r *Repo) SavePromptTemplate(ctx context.Context, slug, content string, variables []string, description *string) (*PromptTemplateRow, error) {
	if slug == "" {
		return nil, fmt.Errorf("save prompt template: slug is required")
	}
	if content == "" {
		return nil, fmt.Errorf("save prompt template: content is required")
	}
	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])

	var variablesVal, descriptionVal any
	if len(variables) > 0 {
		encoded, err := json.Marshal(variables)
		if err != nil {
			return nil, fmt.Errorf("save prompt template: variables: %w", err)
		}
		variablesVal = string(encoded)
	}
	if description != nil {
		descriptionVal = *description
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("save prompt template: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Identical content dedupes: the existing version stays as-is.
	existing := tx.QueryRowContext(ctx,
		`SELECT id, slug, version, content, contentHash, variables, description, isActive, createdAt
		 FROM prompt_templates WHERE slug = ? AND contentHash = ? LIMIT 1`, slug, hash)
	row, scanErr := scanPromptTemplate(existing)
	if scanErr == nil {
		if commitErr := tx.Commit(); commitErr != nil {
			return nil, fmt.Errorf("save prompt template: %w", commitErr)
		}
		return row, nil
	}
	if !errors.Is(scanErr, sql.ErrNoRows) {
		return nil, fmt.Errorf("save prompt template: %w", scanErr)
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE prompt_templates SET isActive = ? WHERE slug = ? AND isActive = TRUE`, false, slug); err != nil {
		return nil, fmt.Errorf("save prompt template: deactivate previous: %w", err)
	}
	var maxVersion sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT MAX(version) FROM prompt_templates WHERE slug = ?`, slug).Scan(&maxVersion); err != nil {
		return nil, fmt.Errorf("save prompt template: next version: %w", err)
	}
	nextVersion := maxVersion.Int64 + 1
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO prompt_templates (slug, version, content, contentHash, variables, description, isActive, createdAt)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		slug, nextVersion, content, hash, variablesVal, descriptionVal, true, nowUTC()); err != nil {
		return nil, fmt.Errorf("save prompt template: insert: %w", err)
	}
	// The id comes back through the row's own unique key: last_insert_rowid is
	// SQLite-only and pgx does not answer LastInsertId.
	var id int64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM prompt_templates WHERE slug = ? AND version = ?`, slug, nextVersion).Scan(&id); err != nil {
		return nil, fmt.Errorf("save prompt template: id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("save prompt template: %w", err)
	}
	return &PromptTemplateRow{
		ID:          id,
		Slug:        slug,
		Version:     nextVersion,
		Content:     content,
		ContentHash: hash,
		Variables:   variables,
		Description: description,
		IsActive:    true,
		CreatedAt:   nowUTC(),
	}, nil
}

// GetActivePromptTemplate returns the slug's active version, or nil when the
// slug is unknown.
func (r *Repo) GetActivePromptTemplate(ctx context.Context, slug string) (*PromptTemplateRow, error) {
	return r.queryPromptTemplate(ctx,
		`SELECT id, slug, version, content, contentHash, variables, description, isActive, createdAt
		 FROM prompt_templates WHERE slug = ? AND isActive = TRUE LIMIT 1`, slug)
}

// GetPromptTemplateVersion returns one retained version, or nil when absent.
func (r *Repo) GetPromptTemplateVersion(ctx context.Context, slug string, version int64) (*PromptTemplateRow, error) {
	return r.queryPromptTemplate(ctx,
		`SELECT id, slug, version, content, contentHash, variables, description, isActive, createdAt
		 FROM prompt_templates WHERE slug = ? AND version = ? LIMIT 1`, slug, version)
}

// ListPromptTemplateVersions returns every retained version of a slug,
// newest first.
func (r *Repo) ListPromptTemplateVersions(ctx context.Context, slug string) ([]PromptTemplateRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, slug, version, content, contentHash, variables, description, isActive, createdAt
		 FROM prompt_templates WHERE slug = ? ORDER BY version DESC`, slug)
	if err != nil {
		return nil, fmt.Errorf("list prompt template versions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []PromptTemplateRow{}
	for rows.Next() {
		row, scanErr := scanPromptTemplate(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list prompt template versions: %w", scanErr)
		}
		out = append(out, *row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list prompt template versions: %w", err)
	}
	return out, nil
}

// ListPromptTemplates returns one rollup row per slug, ordered by slug.
func (r *Repo) ListPromptTemplates(ctx context.Context) ([]PromptTemplateSummary, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT slug,
		        MAX(CASE WHEN isActive THEN version ELSE 0 END) AS activeVersion,
		        COUNT(*) AS totalVersions
		 FROM prompt_templates
		 GROUP BY slug
		 ORDER BY slug`)
	if err != nil {
		return nil, fmt.Errorf("list prompt templates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []PromptTemplateSummary{}
	for rows.Next() {
		var s PromptTemplateSummary
		if err := rows.Scan(&s.Slug, &s.ActiveVersion, &s.TotalVersions); err != nil {
			return nil, fmt.Errorf("list prompt templates: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list prompt templates: %w", err)
	}
	return out, nil
}

// RollbackPromptTemplate makes version the slug's active one. The version
// must exist; unknown versions error so a dashboard typo cannot silently
// clear the active mark.
func (r *Repo) RollbackPromptTemplate(ctx context.Context, slug string, version int64) (*PromptTemplateRow, error) {
	target, err := r.GetPromptTemplateVersion(ctx, slug, version)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, fmt.Errorf("rollback prompt template %s: version %d does not exist", slug, version)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("rollback prompt template: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`UPDATE prompt_templates SET isActive = ? WHERE slug = ?`, false, slug); err != nil {
		return nil, fmt.Errorf("rollback prompt template: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE prompt_templates SET isActive = ? WHERE slug = ? AND version = ?`, true, slug, version); err != nil {
		return nil, fmt.Errorf("rollback prompt template: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("rollback prompt template: %w", err)
	}
	target.IsActive = true
	return target, nil
}

func (r *Repo) queryPromptTemplate(ctx context.Context, query string, args ...any) (*PromptTemplateRow, error) {
	row, err := scanPromptTemplate(r.db.QueryRowContext(ctx, query, args...))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get prompt template: %w", err)
	}
	return row, nil
}

// scanPromptTemplate reads one row. The variables column is a JSON array of
// slot names (or null); an unparseable value reads as absent rather than
// failing the whole library.
func scanPromptTemplate(scanner interface{ Scan(dest ...any) error }) (*PromptTemplateRow, error) {
	var (
		row         PromptTemplateRow
		variables   sql.NullString
		description sql.NullString
		isActive    any
	)
	if err := scanner.Scan(&row.ID, &row.Slug, &row.Version, &row.Content, &row.ContentHash,
		&variables, &description, &isActive, &row.CreatedAt); err != nil {
		return nil, err
	}
	// SQLite answers an INTEGER, PostgreSQL a BOOLEAN; both read as the truth.
	switch v := isActive.(type) {
	case bool:
		row.IsActive = v
	case int64:
		row.IsActive = v == 1
	case []byte:
		row.IsActive = string(v) == "1" || string(v) == "true"
	}
	if variables.Valid && variables.String != "" {
		var parsed []string
		if err := json.Unmarshal([]byte(variables.String), &parsed); err == nil {
			sort.Strings(parsed)
			row.Variables = parsed
		}
	}
	if description.Valid {
		d := description.String
		row.Description = &d
	}
	return &row, nil
}
