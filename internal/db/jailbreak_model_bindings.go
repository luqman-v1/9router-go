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

func (r *Repo) SetJailbreakModel(modelID string, enabled bool) error {
	return r.SetJailbreakModelPreset(modelID, "default", enabled)
}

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

func (r *Repo) ListJailbreakModelConfigs() (map[string]JailbreakModelConfig, error) {
	ctx := context.Background()
	validPresets := map[string]bool{}
	if err := func() error {
		pRows, err := r.db.QueryContext(
			ctx,
			`SELECT key FROM kv WHERE scope = ? AND (key LIKE ? OR key = ?)`,
			jailbreakScope, jailbreakDocPrefix+"%", jailbreakDocKey,
		)
		if err != nil {
			// Without the preset list the orphan filter has no trustworthy
			// valid set; failing is safer than treating every binding as
			// orphaned.
			return fmt.Errorf("list jailbreak presets: %w", err)
		}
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
		// A partial read here would silently drop presets from the valid set,
		// which unbinds every model armed to them. Fail instead.
		if err := pRows.Err(); err != nil {
			return fmt.Errorf("list jailbreak presets: %w", err)
		}
		return nil
	}(); err != nil {
		return nil, err
	}
	// The default document is an implicit preset target: bindings in the
	// "Default document" pool resolve through it even when no row was saved
	// yet. Omitting it from the valid set made the orphan cleanup delete every
	// such binding as soon as any other preset existed. Add it past the empty
	// check so a library with no presets at all keeps its pre-existing
	// no-cleanup behaviour.
	if len(validPresets) > 0 {
		validPresets["default"] = true
	}

	out := map[string]JailbreakModelConfig{}
	var orphaned []string
	if err := func() error {
		rows, err := r.db.QueryContext(
			ctx,
			`SELECT key, value FROM kv WHERE scope = ? AND key LIKE ?`,
			jailbreakScope, jailbreakModelPrefix+"%",
		)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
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
		return rows.Err()
	}(); err != nil {
		return nil, err
	}
	if len(orphaned) > 0 {
		err := deleteJailbreakKVKeys(ctx, r.db, orphaned)
		// Even a partial cleanup changed stored rows, so retire the snapshot
		// before surfacing the error.
		r.invalidateJailbreakRuleset()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
