package db

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"sort"
	"strings"

	"9router/proxy/internal/models"
)

// comboColumns is the shared column list for every combos read.
const comboColumns = `id, name, kind, models, customPrompt, createdAt, updatedAt`

// defaultComboStrategy is what a combo gets when neither a per-combo override
// nor the global setting names one.
const defaultComboStrategy = "fallback"

// scanCombo fills a combo from a row shaped like comboColumns.
func scanCombo(scan func(dest ...any) error, combo *models.Combo) error {
	return scan(&combo.ID, &combo.Name, &combo.Kind, &combo.Models, &combo.CustomPrompt, &combo.CreatedAt, &combo.UpdatedAt)
}

// resolveComboStrategy picks the strategy for one combo: a per-combo override
// wins, then the global default, then "fallback". A nil settings read (no
// settings row yet) leaves the fallback in place rather than failing the read.
func resolveComboStrategy(combo *models.Combo, s *SettingsData) {
	combo.Strategy = defaultComboStrategy
	if s == nil {
		return
	}
	if cs, ok := s.ComboStrategies[combo.Name]; ok && cs.Strategy != "" {
		combo.Strategy = cs.Strategy
		return
	}
	if s.ComboStrategy != "" {
		combo.Strategy = s.ComboStrategy
	}
}

// GetComboByName retrieves a combo configuration by its name.
func (r *Repo) GetComboByName(name string) (*models.Combo, error) {
	return r.GetComboByNameForRequest(context.Background(), name)
}

// GetComboByNameForRequest is GetComboByName with the request's settings memo:
// the strategy resolve reads the settings row through the holder when the
// caller carries one, so a request path that already read the row does not pay
// for it again inside every combo lookup. Without a holder it reads per call,
// exactly like GetComboByName.
func (r *Repo) GetComboByNameForRequest(ctx context.Context, name string) (*models.Combo, error) {
	var combo models.Combo
	err := scanCombo(r.db.QueryRow(
		"SELECT "+comboColumns+" FROM combos WHERE name = ? LIMIT 1",
		name,
	).Scan, &combo)

	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	resolveComboStrategy(&combo, r.SettingsSharedForRequest(ctx))
	return &combo, nil
}

// GetComboById retrieves a combo configuration by its ID.
func (r *Repo) GetComboById(id string) (*models.Combo, error) {
	return r.GetComboByIdForRequest(context.Background(), id)
}

// GetComboByIdForRequest is the id-keyed twin of GetComboByNameForRequest.
func (r *Repo) GetComboByIdForRequest(ctx context.Context, id string) (*models.Combo, error) {
	var combo models.Combo
	err := scanCombo(r.db.QueryRow(
		"SELECT "+comboColumns+" FROM combos WHERE id = ? LIMIT 1",
		id,
	).Scan, &combo)

	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	resolveComboStrategy(&combo, r.SettingsSharedForRequest(ctx))
	return &combo, nil
}

// GetCombos retrieves all combos from the database.
func (r *Repo) GetCombos() ([]*models.Combo, error) {
	rows, err := r.db.Query("SELECT " + comboColumns + " FROM combos ORDER BY createdAt ASC")
	if err != nil {
		return nil, err
	}
	// Drain and close the rows BEFORE reading settings: holding an open rows set
	// occupies one pooled connection (MaxOpenConns is 4), so a nested query
	// here could deadlock the whole pool once four concurrent callers pile up.
	var combos []*models.Combo
	for rows.Next() {
		var combo models.Combo
		if err := scanCombo(rows.Scan, &combo); err != nil {
			rows.Close()
			return nil, err
		}
		combos = append(combos, &combo)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	settings, _ := r.GetSettings()

	// Strategy resolution runs after the rows are closed so the nested settings
	// read can never hold two pooled connections at once.
	for _, combo := range combos {
		resolveComboStrategy(combo, settings)
	}
	return combos, nil
}

// ParseComboModels parses a combo's Models JSON string into a list of models.ComboModel.
// Supports both string arrays and object arrays. Models without an explicit weight default to 1.
func ParseComboModels(modelsJSON string) ([]models.ComboModel, error) {
	if strings.TrimSpace(modelsJSON) == "" {
		return nil, nil
	}
	var cms []models.ComboModel
	if err := json.Unmarshal([]byte(modelsJSON), &cms); err != nil {
		return nil, err
	}
	return cms, nil
}

// ParseComboModelNames parses a combo's Models JSON string and returns just the model name strings.
func ParseComboModelNames(modelsJSON string) ([]string, error) {
	cms, err := ParseComboModels(modelsJSON)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(cms))
	for i, m := range cms {
		names[i] = m.Model
	}
	return names, nil
}

// ParseComboModelWeights parses a combo's Models JSON string and returns a map of model name to weight.
func ParseComboModelWeights(modelsJSON string) (map[string]int, error) {
	cms, err := ParseComboModels(modelsJSON)
	if err != nil {
		return nil, err
	}
	weights := make(map[string]int, len(cms))
	for _, m := range cms {
		if m.Model != "" {
			weights[m.Model] = m.Weight
		}
	}
	return weights, nil
}

// GetComboModels retrieves a combo by name and returns its parsed models with weights.
func (r *Repo) GetComboModels(name string) ([]models.ComboModel, error) {
	combo, err := r.GetComboByName(name)
	if err != nil || combo == nil {
		return nil, err
	}
	return ParseComboModels(combo.Models)
}

// SplitWildcardMember reports whether a combo member is spelled as a routing
// wildcard (issue #2722): "*" catches any provider, "provider/*" catches any
// model of one provider. It returns the provider id, empty for the bare "*".
// A deeper slash ("a/b/*") or an empty model half stays a literal entry.
func SplitWildcardMember(entry string) (provider string, wildcard bool) {
	e := strings.TrimSpace(entry)
	if e == "*" {
		return "", true
	}
	prefix, model, ok := strings.Cut(e, "/")
	if !ok || model != "*" || prefix == "" || strings.Contains(prefix, "/") {
		return "", false
	}
	return prefix, true
}

// ComboWildcardMembers returns the distinct routing-wildcard members across
// every combo, provider-scoped entries first (sorted) and the bare "*" last.
// It backs request-time wildcard routing: after every registered resolution
// has missed, these members name the providers an unregistered id may still
// be forwarded to. The read only runs on the resolution-miss path and the
// combos table is small, so no cache is built around it; a row whose models
// column fails to parse is skipped rather than failing the miss path.
func (r *Repo) ComboWildcardMembers(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT models FROM combos`)
	if err != nil {
		return nil, fmt.Errorf("combo wildcard members: %w", err)
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]bool{}
	var scoped, bare []string
	for rows.Next() {
		var modelsJSON string
		if err := rows.Scan(&modelsJSON); err != nil {
			return nil, fmt.Errorf("scan combo models: %w", err)
		}
		names, perr := ParseComboModelNames(modelsJSON)
		if perr != nil {
			continue
		}
		for _, name := range names {
			provider, wildcard := SplitWildcardMember(name)
			if !wildcard || seen[name] {
				continue
			}
			seen[name] = true
			if provider == "" {
				bare = append(bare, name)
				continue
			}
			scoped = append(scoped, name)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("combo wildcard members: %w", err)
	}
	sort.Strings(scoped)
	return append(scoped, bare...), nil
}
