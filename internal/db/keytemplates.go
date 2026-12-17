package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Key Templates (issue #2707): named, reusable API-key policy snapshots.
//
// A template is one JSON document (Policy) holding the governance axes
// HandleUpdateApiKey edits — rate limits, quota, budget, context ceiling,
// expiry, plan reference, model allowlist. The document is opaque here: the
// dashboard handler validates and normalizes it, so adding an axis to the
// policy shape needs no migration, only a handler change. source_key_id
// records where a snapshot came from ("": hand-written template).

// ErrKeyTemplateNameConflict reports that a template already uses the name,
// case-insensitively (OmniRoute KeyTemplateNameConflictError → 409).
var ErrKeyTemplateNameConflict = errors.New("key templates: name already exists")

// KeyTemplate is one stored policy template.
type KeyTemplate struct {
	ID          string
	Name        string
	Description string
	// Policy is the raw JSON document. Not parsed here: the storage layer
	// treats it as bytes, so a corrupt document is readable (and reported
	// unreadable by the dashboard) instead of hiding the whole list.
	Policy      string
	SourceKeyID string
	CreatedAt   string
	UpdatedAt   string
}

// CreateKeyTemplate inserts a template, refusing a name that already exists
// case-insensitively. The unique index is the backstop; the explicit check
// turns the race into the typed 409-class error both engines understand.
func (r *Repo) CreateKeyTemplate(tpl KeyTemplate) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("key templates: create: nil repo")
	}
	taken, err := r.keyTemplateNameTaken(tpl.Name, tpl.ID)
	if err != nil {
		return err
	}
	if taken {
		return ErrKeyTemplateNameConflict
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := r.db.Exec( //nolint:noctx
		`INSERT INTO key_templates (id, name, description, policy, source_key_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tpl.ID, tpl.Name, tpl.Description, tpl.Policy, tpl.SourceKeyID, now, now,
	); err != nil {
		return fmt.Errorf("key templates: create: %w", err)
	}
	return nil
}

// GetKeyTemplate returns one template, or nil when the id is unknown.
func (r *Repo) GetKeyTemplate(id string) (*KeyTemplate, error) {
	if r == nil || r.db == nil || id == "" {
		return nil, fmt.Errorf("key templates: get: nil repo or empty id")
	}
	row := r.db.QueryRow( //nolint:noctx
		`SELECT id, name, description, policy, source_key_id, created_at, updated_at
		 FROM key_templates WHERE id = ?`, id,
	)
	tpl, err := scanKeyTemplate(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("key templates: get %s: %w", id, err)
	}
	return tpl, nil
}

// ListKeyTemplates returns every template ordered by name, case-insensitively.
func (r *Repo) ListKeyTemplates() ([]KeyTemplate, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("key templates: list: nil repo")
	}
	rows, err := r.db.Query( //nolint:noctx
		// LOWER(name), not COLLATE NOCASE: the order must hold on both
		// engines and NOCASE has no PostgreSQL spelling.
		`SELECT id, name, description, policy, source_key_id, created_at, updated_at
		 FROM key_templates ORDER BY LOWER(name), id`,
	)
	if err != nil {
		return nil, fmt.Errorf("key templates: list: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []KeyTemplate
	for rows.Next() {
		tpl, err := scanKeyTemplate(rows)
		if err != nil {
			return nil, fmt.Errorf("key templates: list scan: %w", err)
		}
		out = append(out, *tpl)
	}
	return out, rows.Err()
}

// keyTemplateNameTaken reports whether another template (one whose id is not
// exceptID) already holds the name. The comparison is case-insensitive, which
// is the one portable spelling: SQLite's COLLATE NOCASE has no PostgreSQL
// equivalent, while EqualFold works on both engines' rows.
func (r *Repo) keyTemplateNameTaken(name, exceptID string) (bool, error) {
	rows, err := r.db.Query(`SELECT id, name FROM key_templates`) //nolint:noctx
	if err != nil {
		return false, fmt.Errorf("key templates: name check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, stored string
		if err := rows.Scan(&id, &stored); err != nil {
			return false, fmt.Errorf("key templates: name check scan: %w", err)
		}
		if id != exceptID && strings.EqualFold(stored, name) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("key templates: name check: %w", err)
	}
	return false, nil
}

// scanKeyTemplate reads one row through either scanner shape.
func scanKeyTemplate(row interface{ Scan(dest ...any) error }) (*KeyTemplate, error) {
	var tpl KeyTemplate
	if err := row.Scan(&tpl.ID, &tpl.Name, &tpl.Description, &tpl.Policy, &tpl.SourceKeyID, &tpl.CreatedAt, &tpl.UpdatedAt); err != nil {
		return nil, err
	}
	return &tpl, nil
}
