package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func (r *Repo) JailbreakModelEnabled(modelID string) (bool, error) {
	cfg, err := r.GetJailbreakModelConfig(modelID)
	if err != nil {
		return false, err
	}
	return cfg.Enabled, nil
}

// GetJailbreakModelConfig reads one model's configuration.
func (r *Repo) GetJailbreakModelConfig(modelID string) (JailbreakModelConfig, error) {
	var raw string
	err := r.db.QueryRowContext(
		context.Background(),
		`SELECT value FROM kv WHERE scope = ? AND key = ? LIMIT 1`,
		jailbreakScope, jailbreakModelPrefix+modelID,
	).Scan(&raw)
	if isNoRows(err) {
		return JailbreakModelConfig{Enabled: false}, nil
	}
	if err != nil {
		return JailbreakModelConfig{}, err
	}
	var cfg JailbreakModelConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return JailbreakModelConfig{}, fmt.Errorf("parse jailbreak config for %s: %w", modelID, err)
	}
	if cfg.Enabled && cfg.PresetID == "" {
		cfg.PresetID = "default"
	}
	return cfg, nil
}

// SetJailbreakModel flips one model's toggle, defaulting preset to "default".
func (r *Repo) SetJailbreakModel(modelID string, enabled bool) error {
	return r.SetJailbreakModelPreset(modelID, "default", enabled)
}

// SetJailbreakModelPreset binds a preset to a model.
func (r *Repo) SetJailbreakModelPreset(modelID string, presetID string, enabled bool) error {
	if modelID == "" {
		return fmt.Errorf("empty model id")
	}
	// "off" (or an empty preset with enabled=false) is a stored state, not a
	// delete: the row stays listed with its toggle off, and only the explicit
	// delete path removes it. A binding that was never armed and is now turned
	// off is still written, so the list shows what the operator touched.
	if presetID == "" || presetID == "off" || presetID == "none" {
		presetID = ""
	}
	return r.writeJailbreakModelPreset(modelID, JailbreakModelConfig{
		Enabled:  enabled,
		PresetID: presetID,
	})
}

// SetJailbreakKeyModelPreset binds a preset to a model for one API key only.
// The stored key is "<apiKeyID>:<modelID>", which the resolver reads ahead of
// the same model's global binding. An empty apiKeyID is rejected: callers that
// mean "every key" must use SetJailbreakModelPreset.
func (r *Repo) SetJailbreakKeyModelPreset(apiKeyID string, modelID string, presetID string, enabled bool) error {
	if apiKeyID == "" {
		return fmt.Errorf("empty api key id")
	}
	if modelID == "" {
		return fmt.Errorf("empty model id")
	}
	if presetID == "" || presetID == "off" || presetID == "none" {
		presetID = ""
	}
	return r.writeJailbreakModelPreset(apiKeyID+":"+modelID, JailbreakModelConfig{
		Enabled:  enabled,
		PresetID: presetID,
		APIKeyID: apiKeyID,
	})
}

func (r *Repo) writeJailbreakModelPreset(bindingID string, cfg JailbreakModelConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(context.Background(),
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		jailbreakScope, jailbreakModelPrefix+bindingID, string(raw),
	)
	if err == nil {
		r.invalidateJailbreakRuleset()
	}
	return err
}

// ListJailbreakModels returns the models whose toggles are on.
func (r *Repo) ListJailbreakModels() (map[string]bool, error) {
	cfgs, err := r.ListJailbreakModelConfigs()
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(cfgs))
	for k, c := range cfgs {
		if c.Enabled {
			out[k] = true
		}
	}
	return out, nil
}

// ListJailbreakModelConfigs returns all model configurations. Any models bound to
// a preset that no longer exists are cleaned up and unbound to off.
func (r *Repo) ListJailbreakModelConfigs() (map[string]JailbreakModelConfig, error) {
	validPresets := map[string]bool{}
	pRows, pErr := r.db.QueryContext(
		context.Background(),
		`SELECT key FROM kv WHERE scope = ? AND (key LIKE ? OR key = ?)`,
		jailbreakScope, jailbreakDocPrefix+"%", jailbreakDocKey,
	)
	if pErr == nil {
		defer func() { _ = pRows.Close() }()
		for pRows.Next() {
			var pk string
			if pRows.Scan(&pk) == nil {
				if pk == jailbreakDocKey || pk == jailbreakDocPrefix+"default" {
					validPresets["default"] = true
				} else if strings.HasPrefix(pk, jailbreakDocPrefix) {
					validPresets[pk[len(jailbreakDocPrefix):]] = true
				}
			}
		}
		// The default document is an implicit preset target: bindings in the
		// "Default document" pool resolve through it even when no row was saved
		// yet. Omitting it from the valid set made the orphan cleanup delete
		// every such binding as soon as any other preset existed. Add it past
		// the empty check so a library with no presets at all keeps its
		// pre-existing no-cleanup behaviour.
		if len(validPresets) > 0 {
			validPresets["default"] = true
		}
		// A partial read here would silently drop presets from the valid set,
		// which unbinds every model armed to them. Fail instead.
		if err := pRows.Err(); err != nil {
			return nil, fmt.Errorf("list jailbreak presets: %w", err)
		}
	}

	rows, err := r.db.QueryContext(
		context.Background(),
		`SELECT key, value FROM kv WHERE scope = ? AND key LIKE ?`,
		jailbreakScope, jailbreakModelPrefix+"%",
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]JailbreakModelConfig{}
	var orphaned []string
	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			continue
		}
		var cfg JailbreakModelConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			continue // malformed row means off
		}
		if cfg.Enabled {
			if cfg.PresetID == "" {
				cfg.PresetID = "default"
			}
			if len(validPresets) > 0 && !validPresets[cfg.PresetID] {
				orphaned = append(orphaned, k)
				continue
			}
		}
		// A binding is listed whether it is on or off: turning one off is a
		// temporary state the operator toggles back, so it must stay visible.
		// Only the delete button removes a row.
		out[k[len(jailbreakModelPrefix):]] = cfg
	}
	for _, k := range orphaned {
		_, _ = r.db.ExecContext(context.Background(), `DELETE FROM kv WHERE scope = ? AND key = ?`, jailbreakScope, k)
	}
	if len(orphaned) > 0 {
		r.invalidateJailbreakRuleset()
	}
	return out, rows.Err()
}
