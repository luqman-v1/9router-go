package db

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/providers"
	"github.com/google/uuid"
)

// VariantComboKind marks the generated single-member combo a variant resolves
// through. It is informational, like autoFreeComboKind: the request path never
// branches on it, and the dashboard can badge the row as machine-generated.
const VariantComboKind = "variant"

// ErrVariantExists is returned when a variant write would take a name another
// variant already owns. Callers surface it as 409 rather than 400.
var ErrVariantExists = errors.New("variant name already exists")

// ErrVariantNotFound is returned when an edit or delete names a variant that
// does not exist. Callers surface it as 404.
var ErrVariantNotFound = errors.New("variant not found")

const jailbreakVariantScope = "variant"

// JailbreakVariant is one prompt-injection variant: a custom name that answers
// through a generated single-member combo of the same name and injects Prompt
// when a client requests that name. The backing provider/model lives on the
// combo row, so this record carries only what the combos table cannot: the
// prompt and the id of the combo it owns.
type JailbreakVariant struct {
	Name    string `json:"name"`
	ComboID string `json:"comboId"`
	Prompt  string `json:"prompt"`
}

func (r *Repo) CreateVariant(ctx context.Context, name, backingModel, prompt string) error {
	if err := validateVariantWrite(name, prompt); err != nil {
		return err
	}
	if err := r.validateVariantBacking(ctx, name, backingModel); err != nil {
		return err
	}
	if existing, err := r.variantByName(ctx, name); err != nil {
		return err
	} else if existing != nil {
		return fmt.Errorf("%w: %s", ErrVariantExists, name)
	}

	comboID := uuid.New().String()
	record := JailbreakVariant{Name: name, ComboID: comboID, Prompt: prompt}
	raw, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode variant %s: %w", name, err)
	}
	modelsJSON, err := json.Marshal([]string{backingModel})
	if err != nil {
		return fmt.Errorf("encode variant combo models: %w", err)
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create variant %s: begin transaction: %w", name, err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO combos (id, name, kind, models, customPrompt, createdAt, updatedAt)
		 VALUES (?, ?, ?, ?, '', ?, ?)`,
		comboID, name, VariantComboKind, string(modelsJSON), now, now,
	); err != nil {
		return fmt.Errorf("create variant %s: combo: %w", name, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		jailbreakVariantScope, name, string(raw),
	); err != nil {
		return fmt.Errorf("create variant %s: record: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("create variant %s: commit: %w", name, err)
	}
	r.invalidateJailbreakRuleset()
	return nil
}

func (r *Repo) UpdateVariant(ctx context.Context, currentName, name, backingModel, prompt string) error {
	v, err := r.GetVariant(ctx, currentName)
	if err != nil {
		return err
	}
	if v == nil {
		return fmt.Errorf("variant %s: %w", currentName, ErrVariantNotFound)
	}
	newName := currentName
	if name != "" {
		newName = strings.TrimSpace(name)
	}
	if newName == "" {
		return fmt.Errorf("variant name is empty")
	}
	// Validate the parts that changed, so a partial edit cannot store a name
	// that collides or a backing that is not one model.
	renamed := newName != currentName
	if renamed {
		if err := validateVariantWrite(newName, v.Prompt); err != nil {
			return err
		}
		if other, _ := r.variantByName(ctx, newName); other != nil {
			return fmt.Errorf("%w: %s", ErrVariantExists, newName)
		}
		if combo, _ := r.GetComboByName(newName); combo != nil {
			return fmt.Errorf("combo %s already answers to that name", newName)
		}
	}
	if backingModel != "" {
		if err := r.validateVariantBacking(ctx, newName, backingModel); err != nil {
			return err
		}
	}

	record := *v
	record.Name = newName
	if prompt != "" {
		record.Prompt = prompt
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode variant %s: %w", newName, err)
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("update variant %s: begin transaction: %w", currentName, err)
	}
	defer func() { _ = tx.Rollback() }()

	if backingModel != "" {
		modelsJSON, err := json.Marshal([]string{backingModel})
		if err != nil {
			return fmt.Errorf("encode variant combo models: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE combos SET models = ?, updatedAt = ? WHERE id = ?`,
			string(modelsJSON), now, v.ComboID,
		); err != nil {
			return fmt.Errorf("update variant %s: rebind: %w", currentName, err)
		}
	}
	if renamed {
		if _, err := tx.ExecContext(ctx, `UPDATE combos SET name = ?, updatedAt = ? WHERE id = ?`,
			newName, now, v.ComboID,
		); err != nil {
			return fmt.Errorf("update variant %s: rename: %w", currentName, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE scope = ? AND key = ?`,
			jailbreakVariantScope, currentName,
		); err != nil {
			return fmt.Errorf("update variant %s: move record: %w", currentName, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		jailbreakVariantScope, newName, string(raw),
	); err != nil {
		return fmt.Errorf("update variant %s: record: %w", currentName, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("update variant %s: commit: %w", currentName, err)
	}
	r.invalidateJailbreakRuleset()
	return nil
}

func (r *Repo) DeleteVariant(ctx context.Context, name string) error {
	v, err := r.GetVariant(ctx, name)
	if err != nil {
		return err
	}
	if v == nil {
		return fmt.Errorf("variant %s: %w", name, ErrVariantNotFound)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete variant %s: begin transaction: %w", name, err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM combos WHERE id = ?`, v.ComboID); err != nil {
		return fmt.Errorf("delete variant %s: combo: %w", name, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE scope = ? AND key = ?`,
		jailbreakVariantScope, name,
	); err != nil {
		return fmt.Errorf("delete variant %s: record: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("delete variant %s: commit: %w", name, err)
	}
	r.invalidateJailbreakRuleset()
	return nil
}

func (r *Repo) GetVariant(ctx context.Context, name string) (*JailbreakVariant, error) {
	if name == "" {
		return nil, nil
	}
	v, err := r.variantByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return v, nil
}

func (r *Repo) variantByName(ctx context.Context, name string) (*JailbreakVariant, error) {
	var raw string
	err := r.db.QueryRowContext(ctx,
		`SELECT value FROM kv WHERE scope = ? AND key = ? LIMIT 1`,
		jailbreakVariantScope, name,
	).Scan(&raw)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read variant %s: %w", name, err)
	}
	var v JailbreakVariant
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, fmt.Errorf("parse variant %s: %w", name, err)
	}
	if v.Name == "" {
		v.Name = name
	}
	return &v, nil
}

func (r *Repo) listVariants(ctx context.Context) ([]*JailbreakVariant, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT key, value FROM kv WHERE scope = ?`,
		jailbreakVariantScope,
	)
	if err != nil {
		return nil, fmt.Errorf("list variants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*JailbreakVariant
	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			continue // a malformed row injects nothing
		}
		var v JailbreakVariant
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			continue
		}
		if v.Name == "" {
			v.Name = k
		}
		out = append(out, &v)
	}
	return out, rows.Err()
}

func (v *JailbreakVariant) variantDoc() *JailbreakDoc {
	if v == nil || v.Prompt == "" {
		return nil
	}
	return &JailbreakDoc{ID: v.Name, Name: v.Name, Prompt: v.Prompt}
}

func validateVariantWrite(name, prompt string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("variant name is empty")
	}
	if strings.TrimSpace(prompt) == "" {
		return fmt.Errorf("variant prompt is empty")
	}
	return nil
}

func (r *Repo) validateVariantBacking(ctx context.Context, name, backingModel string) error {
	provider, model, ok := strings.Cut(strings.TrimSpace(backingModel), "/")
	provider, model = strings.TrimSpace(provider), strings.TrimSpace(model)
	if !ok || provider == "" || model == "" {
		return fmt.Errorf("backing model %q must be \"provider/model\"", backingModel)
	}
	if combo, err := r.GetComboByName(backingModel); err != nil {
		return err
	} else if combo != nil {
		return fmt.Errorf("backing model %q is a combo name; a variant backs exactly one provider/model", backingModel)
	}
	if providers.GetProviderModels(provider) != nil {
		return nil
	}
	// A custom provider node names its own models, so its prefix is a valid
	// provider segment even though the registry has no catalogue for it.
	if prefixMap, err := r.GetProviderNodePrefixMap(); err == nil {
		for nodeID, prefix := range prefixMap {
			if prefix == provider || nodeID == provider {
				return nil
			}
		}
	}
	return fmt.Errorf("unknown provider %q in backing model %q", provider, backingModel)
}
