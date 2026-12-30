package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const modelAccessTable = "api_key_model_access"

// SentinelDenyAll is the explicit deny-all pattern used to mark restricted-empty
// keys (keys that have model access restriction enabled but allow no models).
const SentinelDenyAll = "!*"

func (r *Repo) GetAllowedModels(apiKeyID string) ([]string, error) {
	return r.GetAllowedModelsContext(context.Background(), apiKeyID)
}

func (r *Repo) GetAllowedModelsContext(ctx context.Context, apiKeyID string) ([]string, error) {
	if r == nil || r.db == nil || apiKeyID == "" {
		return []string{}, nil
	}
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT model FROM `+modelAccessTable+` WHERE api_key_id = ? ORDER BY model`,
		apiKeyID,
	)
	if err != nil {
		return nil, fmt.Errorf("get allowed models %s: %w", apiKeyID, err)
	}
	defer rows.Close()

	out := make([]string, 0, 8)
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, fmt.Errorf("get allowed models %s: scan: %w", apiKeyID, err)
		}
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get allowed models %s: %w", apiKeyID, err)
	}
	// Group references (#2717) expand here, at the one read the request path
	// uses, so the chat gate and every status read see the group's members
	// without a second loader. The expansion keeps a non-empty raw list
	// non-empty (fail-closed) and returns plain patterns untouched.
	expanded, err := r.expandGroupRefs(ctx, out)
	if err != nil {
		return nil, fmt.Errorf("get allowed models %s: expand: %w", apiKeyID, err)
	}
	return expanded, nil
}

func (r *Repo) GetAllowedModelsForKeys(ids []string) (map[string][]string, error) {
	out := make(map[string][]string, len(ids))
	if r == nil || r.db == nil || len(ids) == 0 {
		return out, nil
	}

	placeholders := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out[id] = []string{}
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	if len(placeholders) == 0 {
		return out, nil
	}

	query := `SELECT api_key_id, model FROM ` + modelAccessTable +
		` WHERE api_key_id IN (` + strings.Join(placeholders, ",") + `) ORDER BY api_key_id, model`
	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("get allowed models for keys: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var keyID, model string
		if err := rows.Scan(&keyID, &model); err != nil {
			return nil, fmt.Errorf("get allowed models for keys: scan: %w", err)
		}
		if model = strings.TrimSpace(model); model != "" {
			out[keyID] = append(out[keyID], model)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get allowed models for keys: %w", err)
	}
	return out, nil
}

func (r *Repo) SetAllowedModels(apiKeyID string, models []string) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("set allowed models %s: nil repo", apiKeyID)
	}
	if apiKeyID == "" {
		return fmt.Errorf("set allowed models: empty apiKey id")
	}

	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("set allowed models %s: begin transaction: %w", apiKeyID, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful Commit

	if _, err := tx.Exec(`DELETE FROM `+modelAccessTable+` WHERE api_key_id = ?`, apiKeyID); err != nil {
		return fmt.Errorf("set allowed models %s: clear: %w", apiKeyID, err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		if _, err := tx.Exec(
			`INSERT INTO `+modelAccessTable+` (api_key_id, model, created_at) VALUES (?, ?, ?)`,
			apiKeyID, m, now,
		); err != nil {
			return fmt.Errorf("set allowed models %s: insert %q: %w", apiKeyID, m, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set allowed models %s: commit: %w", apiKeyID, err)
	}
	return nil
}

func (r *Repo) HasAllowedModelsTable() bool {
	if r == nil || r.db == nil {
		return false
	}
	present, err := tableExistsOnDB(r.db, modelAccessTable)
	return err == nil && present
}

const modelAccessGroupsTable = "model_access_groups"

// ModelAccessGroupRefPrefix marks an allowlist row as a group reference.
const ModelAccessGroupRefPrefix = "group:"

const maxModelAccessGroupNameLen = 256

// IsModelAccessGroupRef reports whether an allowlist entry names a model
// access group rather than a model pattern.
func IsModelAccessGroupRef(entry string) bool {
	return strings.HasPrefix(entry, ModelAccessGroupRefPrefix)
}

// ModelAccessGroup is one named set of model patterns.
type ModelAccessGroup struct {
	Name      string
	Models    []string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (r *Repo) SetModelAccessGroup(name string, models []string) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("set model access group: nil repo")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("set model access group: empty name")
	}
	if strings.Contains(name, ",") {
		return fmt.Errorf("set model access group %s: name must not contain a comma", name)
	}
	if len(name) > maxModelAccessGroupNameLen {
		return fmt.Errorf("set model access group: name exceeds %d characters", maxModelAccessGroupNameLen)
	}

	members := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		if strings.Contains(m, ",") {
			return fmt.Errorf("set model access group %s: member %q must not contain a comma", name, m)
		}
		seen[m] = true
		members = append(members, m)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	// created_at survives the upsert: the group's age is operator history,
	// not membership state.
	_, err := r.db.Exec( //nolint:noctx // policy layer is ctx-less (see plans.go)
		`INSERT INTO `+modelAccessGroupsTable+` (name, models, created_at, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET models = excluded.models, updated_at = excluded.updated_at`,
		name, strings.Join(members, ","), now, now,
	)
	if err != nil {
		return fmt.Errorf("set model access group %s: %w", name, err)
	}
	return nil
}

func (r *Repo) DeleteModelAccessGroup(name string) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("delete model access group: nil repo")
	}
	if _, err := r.db.Exec( //nolint:noctx // policy layer is ctx-less (see plans.go)
		`DELETE FROM `+modelAccessGroupsTable+` WHERE name = ?`, name,
	); err != nil {
		return fmt.Errorf("delete model access group %s: %w", name, err)
	}
	return nil
}

func (r *Repo) GetModelAccessGroups() ([]ModelAccessGroup, error) {
	if r == nil || r.db == nil {
		return []ModelAccessGroup{}, nil
	}
	rows, err := r.db.Query( //nolint:noctx // policy layer is ctx-less (see plans.go)
		`SELECT name, models, created_at, updated_at FROM ` + modelAccessGroupsTable + ` ORDER BY name`)
	if err != nil {
		if missing, probeErr := r.groupsTableMissing(); probeErr == nil && missing {
			return []ModelAccessGroup{}, nil
		}
		return nil, fmt.Errorf("get model access groups: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ModelAccessGroup, 0, 8)
	for rows.Next() {
		var name, modelsRaw, created, updated string
		if err := rows.Scan(&name, &modelsRaw, &created, &updated); err != nil {
			return nil, fmt.Errorf("get model access groups: scan: %w", err)
		}
		out = append(out, ModelAccessGroup{
			Name:      name,
			Models:    splitPlanModels(modelsRaw),
			CreatedAt: parsePlanTime(created),
			UpdatedAt: parsePlanTime(updated),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get model access groups: %w", err)
	}
	return out, nil
}

func (r *Repo) groupsTableMissing() (bool, error) {
	if r == nil || r.db == nil {
		return true, nil
	}
	present, err := tableExistsOnDB(r.db, modelAccessGroupsTable)
	if err != nil {
		return false, err
	}
	return !present, nil
}

func (r *Repo) groupMembersByRef(ctx context.Context, names []string) (map[string][]string, error) {
	out := make(map[string][]string, len(names))
	if r == nil || r.db == nil || len(names) == 0 {
		return out, nil
	}

	placeholders := make([]string, 0, len(names))
	args := make([]any, 0, len(names))
	for _, name := range names {
		placeholders = append(placeholders, "?")
		args = append(args, name)
	}
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT name, models FROM `+modelAccessGroupsTable+` WHERE name IN (`+strings.Join(placeholders, ",")+`) ORDER BY name`,
		args...,
	)
	if err != nil {
		if missing, probeErr := r.groupsTableMissing(); probeErr == nil && missing {
			return out, nil
		}
		return nil, fmt.Errorf("get model access group members: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var name, modelsRaw string
		if err := rows.Scan(&name, &modelsRaw); err != nil {
			return nil, fmt.Errorf("get model access group members: scan: %w", err)
		}
		out[name] = splitPlanModels(modelsRaw)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get model access group members: %w", err)
	}
	return out, nil
}

func (r *Repo) expandGroupRefs(ctx context.Context, raw []string) ([]string, error) {
	hasRef := false
	for _, entry := range raw {
		if IsModelAccessGroupRef(entry) {
			hasRef = true
			break
		}
	}
	if !hasRef {
		return raw, nil
	}

	names := make([]string, 0, 2)
	seenName := make(map[string]bool, 2)
	for _, entry := range raw {
		if !IsModelAccessGroupRef(entry) {
			continue
		}
		name := strings.TrimPrefix(entry, ModelAccessGroupRefPrefix)
		if name == "" || seenName[name] {
			continue
		}
		seenName[name] = true
		names = append(names, name)
	}
	membersByRef, err := r.groupMembersByRef(ctx, names)
	if err != nil {
		return nil, err
	}

	out := make([]string, 0, len(raw)+len(names))
	seen := make(map[string]bool, len(raw)+len(names))
	for _, entry := range raw {
		if IsModelAccessGroupRef(entry) || seen[entry] {
			continue
		}
		seen[entry] = true
		out = append(out, entry)
	}
	for _, name := range names {
		for _, member := range membersByRef[name] {
			if seen[member] {
				continue
			}
			seen[member] = true
			out = append(out, member)
		}
	}
	if len(out) == 0 {
		return []string{SentinelDenyAll}, nil
	}
	return out, nil
}
