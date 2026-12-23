package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"fmt"
	"slices"
	"time"
)

// UpdateProviderConnection updates a provider connection's name, priority, isActive, data, and updatedAt.
// priority is a pointer so a NULL priority stays NULL: coercing it to 0 would
// sort the row ahead of every other account (priority 0 beats every positive
// rank) and silently promote it to the top of the rotation.
func (r *Repo) UpdateProviderConnection(id string, name string, priority *int, isActive bool, data string) error {
	// Seal before the full-row write like UpdateConnectionData does: the edit
	// handler merges a rotated apiKey into data, and a verbatim write would
	// leave the new plaintext in `data` while the sealed columns keep the old
	// credential — the next hydrate then re-injects the old key (issue #2807).
	sealed, err := r.sealOnWrite(context.Background(), id, data)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var nameVal any
	if name != "" {
		nameVal = name
	}
	_, err = r.db.ExecContext(context.Background(),
		`UPDATE providerConnections SET name = ?, priority = ?, isActive = ?, data = ?, updatedAt = ? WHERE id = ?`,
		nameVal, priority, isActive, sealed, now, id,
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
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.Exec(
		`UPDATE providerConnections SET isActive = ?, updatedAt = ? WHERE id = ?`,
		isActive, now, id,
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

// readProviderPoolOrder returns the pool's connection ids in display order
// (priority ASC with NULLs last, then updatedAt DESC, id ASC) inside tx.
func (r *Repo) readProviderPoolOrder(tx *sql.Tx, provider, id string) ([]string, error) {
	rows, err := tx.Query(
		`SELECT id FROM providerConnections WHERE provider = ?
		 ORDER BY CASE WHEN priority IS NULL THEN 999999 ELSE priority END ASC, updatedAt DESC, id ASC`,
		provider,
	)
	if err != nil {
		return nil, fmt.Errorf("reorder %s/%s: read pool: %w", provider, id, err)
	}
	var order []string
	for rows.Next() {
		var rowID string
		if scanErr := rows.Scan(&rowID); scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("reorder %s/%s: scan pool: %w", provider, id, scanErr)
		}
		order = append(order, rowID)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("reorder %s/%s: read pool: %w", provider, id, err)
	}
	_ = rows.Close()
	return order, nil
}

// writeProviderPoolRanks renumbers the pool to a contiguous 1..N sequence, so
// legacy or imported rows carrying stale or duplicate priorities are repaired
// on every reorder.
func writeProviderPoolRanks(tx *sql.Tx, provider, id string, order []string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	for i, rowID := range order {
		if _, err := tx.ExecContext(context.Background(),
			`UPDATE providerConnections SET priority = ?, updatedAt = ? WHERE id = ?`,
			i+1, now, rowID,
		); err != nil {
			return fmt.Errorf("reorder %s/%s: write rank %d: %w", provider, id, i+1, err)
		}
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
	tx, err := r.db.BeginTx(context.Background(), nil)
	if err != nil {
		return fmt.Errorf("reorder %s/%s: begin transaction: %w", provider, id, err)
	}
	defer func() { _ = tx.Rollback() }()

	order, err := r.readProviderPoolOrder(tx, provider, id)
	if err != nil {
		return err
	}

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

	if err := writeProviderPoolRanks(tx, provider, id, order); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("reorder %s/%s: commit: %w", provider, id, err)
	}
	return nil
}

// ReorderProviderConnectionsBetween swaps two connections inside one provider
// pool in the same single transaction as ReorderProviderConnections.
//
// The dashboard's reorder chevrons act on the filtered status tab, so the row
// an operator sees next to the clicked one can sit past hidden error/banned
// rows in the pool's own order. A direction-based move walks the pool by one
// position and lands next to the hidden row instead of exchanging with the
// visible neighbour (#2905); the client therefore names the visible neighbour
// explicitly and the server swaps exactly those two rows. Both ids must be in
// the same provider pool.
func (r *Repo) ReorderProviderConnectionsBetween(provider, id, targetID string) error {
	if id == targetID {
		return fmt.Errorf("reorder %s/%s: target equals source", provider, id)
	}
	tx, err := r.db.BeginTx(context.Background(), nil)
	if err != nil {
		return fmt.Errorf("reorder %s/%s: begin transaction: %w", provider, id, err)
	}
	defer func() { _ = tx.Rollback() }()

	order, err := r.readProviderPoolOrder(tx, provider, id)
	if err != nil {
		return err
	}
	i := slices.Index(order, id)
	if i < 0 {
		return fmt.Errorf("reorder %s/%s: connection not found in provider pool", provider, id)
	}
	j := slices.Index(order, targetID)
	if j < 0 {
		return fmt.Errorf("reorder %s/%s: target %s not found in provider pool", provider, id, targetID)
	}
	order[i], order[j] = order[j], order[i]

	if err := writeProviderPoolRanks(tx, provider, id, order); err != nil {
		return err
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
		// The strategy lives in settings.ComboStrategies (keyed by name), not
		// in a combos column — resolution reads it from there.
		if err := r.SetComboStrategy(name, ComboStrategy{Strategy: strategy}); err != nil {
			return fmt.Errorf("create combo %s: set strategy: %w", name, err)
		}
	}
	return nil
}

// UpdateCombo updates an existing combo routing configuration.
func (r *Repo) UpdateCombo(id, name, kind, modelsJSON, strategy, customPrompt string) error {
	// A variant's record is keyed by the combo's bare name, so a rename
	// arriving through this generic writer must move the record too, or the
	// variant silently stops injecting while its combo still routes.
	oldName, oldKind := r.variantComboNameKind(id)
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
	if oldKind == VariantComboKind && oldName != "" && oldName != name {
		if err := r.renameVariantRecord(context.Background(), oldName, name); err != nil {
			return err
		}
	}
	if strategy != "" {
		// The strategy lives in settings.ComboStrategies (keyed by name), not
		// in a combos column — resolution reads it from there.
		if err := r.SetComboStrategy(name, ComboStrategy{Strategy: strategy}); err != nil {
			return fmt.Errorf("update combo %s: set strategy: %w", name, err)
		}
	}
	return nil
}

// DeleteCombo deletes a combo configuration by its ID.
func (r *Repo) DeleteCombo(id string) error {
	// The generated combo of a variant is deleted through here as often as
	// through the variant endpoint; dropping the row without the record
	// would orphan a variant that injects a prompt nobody can edit.
	oldName, oldKind := r.variantComboNameKind(id)
	_, err := r.db.Exec(`DELETE FROM combos WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete combo %s: %w", id, err)
	}
	if oldKind == VariantComboKind && oldName != "" {
		r.invalidateJailbreakRuleset()
		if _, err := r.db.ExecContext(context.Background(),
			`DELETE FROM kv WHERE scope = ? AND key = ?`, jailbreakVariantScope, oldName,
		); err != nil {
			return fmt.Errorf("delete combo %s: variant record: %w", id, err)
		}
	}
	return nil
}

// variantComboNameKind reads a combo row's name and kind for the variant sync.
// A missing row reads as no variant.
func (r *Repo) variantComboNameKind(id string) (name, kind string) {
	var k sql.NullString
	if err := r.db.QueryRowContext(context.Background(),
		`SELECT name, kind FROM combos WHERE id = ? LIMIT 1`, id,
	).Scan(&name, &k); err != nil {
		return "", ""
	}
	return name, k.String
}

// renameVariantRecord moves a variant record onto a new key, keeping the
// combo id it carries. A missing record is not an error: the row stopped being
// a variant before the rename.
func (r *Repo) renameVariantRecord(ctx context.Context, oldName, newName string) error {
	v, err := r.variantByName(ctx, oldName)
	if err != nil {
		return err
	}
	if v == nil {
		return nil
	}
	v.Name = newName
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode variant %s: %w", newName, err)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("rename variant record %s: begin transaction: %w", oldName, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE scope = ? AND key = ?`,
		jailbreakVariantScope, oldName,
	); err != nil {
		return fmt.Errorf("rename variant record %s: %w", oldName, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		jailbreakVariantScope, newName, string(raw),
	); err != nil {
		return fmt.Errorf("rename variant record %s: %w", oldName, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("rename variant record %s: commit: %w", oldName, err)
	}
	r.invalidateJailbreakRuleset()
	return nil
}
