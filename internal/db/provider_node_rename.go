package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"9router/proxy/internal/models"
)

// ErrProviderNodeNotFound is returned when a rename targets an id that has no
// row, so the handler can answer 404 instead of a generic 500.
var ErrProviderNodeNotFound = errors.New("provider node not found")

// ErrProviderNodeIDTaken is returned when the requested new id already belongs
// to another node. It is a conflict, not a failure: the user picks another
// suffix.
var ErrProviderNodeIDTaken = errors.New("provider node id already in use")

func (r *Repo) tableExistsInTx(tx *sql.Tx, name string) bool {
	ctx := context.Background()
	if engineOf(r.db) == EnginePostgres {
		var count int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM information_schema.tables WHERE lower(table_name) = lower($1)`,
			name,
		).Scan(&count); err != nil {
			return false
		}
		return count > 0
	}
	var count int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, name,
	).Scan(&count); err != nil {
		return false
	}
	return count > 0
}

type renamedCustomModel struct {
	oldKey string
	newKey string
	alias  string
	model  string
}

func (r *Repo) RenameProviderNode(oldID, newID string) (*models.ProviderNode, error) {
	if oldID == newID {
		node, _, err := r.GetProviderNodeByID(oldID)
		if err != nil {
			return nil, err
		}
		if node == nil {
			return nil, ErrProviderNodeNotFound
		}
		return node, nil
	}

	tx, err := r.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("rename provider node %s: begin transaction: %w", oldID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var taken int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM providerNodes WHERE id = ?`, newID).Scan(&taken); err != nil {
		return nil, fmt.Errorf("rename provider node %s: check target id: %w", oldID, err)
	}
	if taken > 0 {
		return nil, ErrProviderNodeIDTaken
	}
	// Connections move first: nothing after this point can fail for a
	// connection-shaped reason, and an untouched connection column would leave
	// the node with no reachable credentials.
	var source int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM providerNodes WHERE id = ?`, oldID).Scan(&source); err != nil {
		return nil, fmt.Errorf("rename provider node %s: count source row: %w", oldID, err)
	}
	if source == 0 {
		return nil, ErrProviderNodeNotFound
	}
	if _, err := tx.Exec(`UPDATE providerConnections SET provider = ? WHERE provider = ?`, newID, oldID); err != nil {
		return nil, fmt.Errorf("rename provider node %s: move connections: %w", oldID, err)
	}

	moved, err := renameCustomModels(tx, oldID, newID)
	if err != nil {
		return nil, fmt.Errorf("rename provider node %s: move custom models: %w", oldID, err)
	}
	if err := renameDisabledModels(tx, oldID, newID); err != nil {
		return nil, fmt.Errorf("rename provider node %s: move disabled models: %w", oldID, err)
	}
	if err := renameModelAliases(tx, oldID, newID); err != nil {
		return nil, fmt.Errorf("rename provider node %s: move model aliases: %w", oldID, err)
	}
	if err := renameComboMembers(tx, oldID, newID, moved); err != nil {
		return nil, fmt.Errorf("rename provider node %s: move combo members: %w", oldID, err)
	}

	// History rows are append-only analytics; moving them keeps the renamed
	// node's past traffic attached to it instead of stranding it under an id
	// that no longer exists. Both tables can be absent from a database that was
	// never fully bootstrapped, and losing analytics is a far better outcome
	// than refusing the edit.
	for _, table := range []string{"usageHistory", "requestDetails"} {
		if !r.tableExistsInTx(tx, table) {
			continue
		}
		if _, err := tx.Exec(`UPDATE `+table+` SET provider = ? WHERE provider = ?`, newID, oldID); err != nil {
			return nil, fmt.Errorf("rename provider node %s: move %s: %w", oldID, table, err)
		}
	}

	if err := renameSettingsProviderKeys(tx, oldID, newID); err != nil {
		return nil, fmt.Errorf("rename provider node %s: move settings: %w", oldID, err)
	}

	if _, err := tx.Exec(`UPDATE providerNodes SET id = ? WHERE id = ?`, newID, oldID); err != nil {
		return nil, fmt.Errorf("rename provider node %s: move node row: %w", oldID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("rename provider node %s: commit: %w", oldID, err)
	}
	r.InvalidateCustomModelExtraBody()

	node, _, err := r.GetProviderNodeByID(newID)
	if err != nil {
		return nil, err
	}
	if node == nil {
		return nil, ErrProviderNodeNotFound
	}
	return node, nil
}

func renameCustomModels(tx *sql.Tx, oldID, newID string) ([]renamedCustomModel, error) {
	type row struct{ key, value string }
	var inserts, deletes []row
	var moved []renamedCustomModel
	if err := func() error {
		rows, err := tx.QueryContext(context.Background(), `SELECT key, value FROM kv WHERE scope = 'customModels'`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				return err
			}
			alias, rest, ok := splitCustomModelKey(key)
			if !ok {
				continue
			}
			rewritten, valueChanged := rewriteCustomModelValue(value, oldID, newID)
			if alias != oldID && !valueChanged {
				continue
			}
			newKey := key
			if alias == oldID {
				newKey = newID + rest
				moved = append(moved, renamedCustomModel{
					oldKey: key,
					newKey: newKey,
					alias:  alias,
					model:  customModelKeyModel(rest),
				})
			}
			deletes = append(deletes, row{key: key})
			inserts = append(inserts, row{key: newKey, value: rewritten})
		}
		return rows.Err()
	}(); err != nil {
		return nil, err
	}
	for _, d := range deletes {
		if _, err := tx.Exec(`DELETE FROM kv WHERE scope = 'customModels' AND key = ?`, d.key); err != nil {
			return nil, err
		}
	}
	for _, ins := range inserts {
		if _, err := tx.Exec(
			`INSERT INTO kv (scope, key, value) VALUES ('customModels', ?, ?)`,
			ins.key, ins.value,
		); err != nil {
			return nil, err
		}
	}
	return moved, nil
}

// splitCustomModelKey splits the "<alias>|<modelId>|<kind>" kv key. Rows the
// upstream dashboard wrote with "/" separators keep the remainder in rest, so
// the reassembled key is byte-identical apart from its alias.
func splitCustomModelKey(key string) (alias, rest string, ok bool) {
	if i := strings.Index(key, "|"); i > 0 {
		return key[:i], key[i:], true
	}
	if i := strings.Index(key, "/"); i > 0 {
		return key[:i], key[i:], true
	}
	return "", "", false
}

func customModelKeyModel(rest string) string {
	segments := strings.Split(rest, "|")
	if len(segments) < 2 {
		// A "/"-separated key can carry a slash inside the model id, so only
		// the first segment is the model when there is no kind segment.
		return strings.TrimPrefix(rest, "/")
	}
	return segments[1]
}

func rewriteCustomModelValue(value, oldID, newID string) (string, bool) {
	var decoded map[string]any
	if err := json.Unmarshal([]byte(value), &decoded); err != nil {
		return value, false
	}
	alias, _ := decoded["providerAlias"].(string)
	if alias != oldID {
		return value, false
	}
	decoded["providerAlias"] = newID
	b, err := json.Marshal(decoded)
	if err != nil {
		return value, false
	}
	return string(b), true
}

func renameDisabledModels(tx *sql.Tx, oldID, newID string) error {
	var raw string
	err := tx.QueryRow(`SELECT value FROM kv WHERE scope = 'disabledModels' AND key = ?`, oldID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM kv WHERE scope = 'disabledModels' AND key = ?`, oldID); err != nil {
		return err
	}
	_, err = tx.Exec(
		`INSERT INTO kv (scope, key, value) VALUES ('disabledModels', ?, ?)`,
		newID, raw,
	)
	return err
}

func renameModelAliases(tx *sql.Tx, oldID, newID string) error {
	type row struct{ key, value string }
	var inserts, deletes []row
	if err := func() error {
		rows, err := tx.QueryContext(context.Background(), `SELECT key, value FROM kv WHERE scope = 'modelAliases'`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var key, raw string
			if err := rows.Scan(&key, &raw); err != nil {
				return err
			}
			rewritten, ok := replaceModelPrefix(parseJSONString(raw), oldID, newID)
			if !ok {
				continue
			}
			value, err := json.Marshal(rewritten)
			if err != nil {
				return err
			}
			if key == oldID {
				deletes = append(deletes, row{key: key})
				inserts = append(inserts, row{key: newID, value: string(value)})
				continue
			}
			inserts = append(inserts, row{key: key, value: string(value)})
		}
		return rows.Err()
	}(); err != nil {
		return err
	}
	for _, d := range deletes {
		if _, err := tx.Exec(`DELETE FROM kv WHERE scope = 'modelAliases' AND key = ?`, d.key); err != nil {
			return err
		}
	}
	for _, ins := range inserts {
		if _, err := tx.Exec(
			`INSERT INTO kv (scope, key, value) VALUES ('modelAliases', ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
			ins.key, ins.value,
		); err != nil {
			return err
		}
	}
	return nil
}

func replaceModelPrefix(model, oldID, newID string) (string, bool) {
	if !strings.HasPrefix(model, oldID+"/") {
		return model, false
	}
	return newID + "/" + strings.TrimPrefix(model, oldID+"/"), true
}

func renameComboMembers(tx *sql.Tx, oldID, newID string, moved []renamedCustomModel) error {
	if len(moved) == 0 {
		return nil
	}
	byModel := make(map[string]string, len(moved))
	for _, m := range moved {
		byModel[oldID+"/"+m.model] = newID + "/" + m.model
	}
	// A node can also have been spelled out through a bare model id when the
	// combo was authored before the node existed; only the fully qualified
	// forms are rewritten, since the bare form is ambiguous across nodes.
	type update struct{ id, models string }
	var updates []update
	if err := func() error {
		rows, err := tx.QueryContext(context.Background(), `SELECT id, models FROM combos`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, models string
			if err := rows.Scan(&id, &models); err != nil {
				return err
			}
			rewritten := models
			changed := false
			for from, to := range byModel {
				if strings.Contains(rewritten, from) {
					rewritten = strings.ReplaceAll(rewritten, from, to)
					changed = true
				}
			}
			if changed {
				updates = append(updates, update{id: id, models: rewritten})
			}
		}
		return rows.Err()
	}(); err != nil {
		return err
	}

	for _, u := range updates {
		if _, err := tx.Exec(`UPDATE combos SET models = ? WHERE id = ?`, u.models, u.id); err != nil {
			return err
		}
	}
	return nil
}

func renameSettingsProviderKeys(tx *sql.Tx, oldID, newID string) error {
	var rawData string
	err := tx.QueryRow(`SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(rawData), &settings); err != nil || settings == nil {
		return nil
	}
	changed := false
	for _, key := range []string{"providerStrategies", "providerOverrides"} {
		entries, ok := settings[key].(map[string]any)
		if !ok {
			continue
		}
		entry, ok := entries[oldID]
		if !ok {
			continue
		}
		delete(entries, oldID)
		if _, taken := entries[newID]; !taken {
			entries[newID] = entry
		}
		changed = true
	}
	if !changed {
		return nil
	}
	b, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	_, err = tx.Exec(
		`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		string(b),
	)
	return err
}
