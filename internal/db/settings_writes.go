package db

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"sync"
)

// settingsWriteMu serialises the settings read-modify-write cycle.
//
// The settings row is one JSON blob: a writer reads it, merges its own keys
// into it and writes it back. Two writers that interleave lose one another's
// keys, so the whole cycle runs under one lock. The mutex only serialises
// goroutines of one process, though — this deployment also runs several
// processes on one database (leases, rotation) — so the cycle additionally
// holds a database-level write lock for its full read-merge-write: BEGIN
// IMMEDIATE on SQLite, a SHARE ROW EXCLUSIVE table lock on PostgreSQL.
var settingsWriteMu sync.Mutex

// settingsWrite is the executor one settings transaction runs on: *sql.Conn
// on SQLite, *sql.Tx on PostgreSQL.
type settingsWrite interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// updateSettings merges into the settings row under the write lock.
//
// The merge runs on the row as it is, so a writer that has to change a nested
// key does not read the row itself. A row that cannot be read is not
// replaced: the merge would write back only its own keys and drop everything
// else the operator had set.
func (r *Repo) updateSettings(merge func(existing map[string]any) error) error {
	settingsWriteMu.Lock()
	defer settingsWriteMu.Unlock()

	ctx := context.Background()

	if engineOf(r.db) == EnginePostgres {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("update settings: begin: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		// SHARE ROW EXCLUSIVE rather than the row-level FOR UPDATE: when the
		// row is missing, FOR UPDATE locks nothing and two first-writers can
		// still interleave. The table lock is BEGIN IMMEDIATE's twin — every
		// other settings writer waits, plain readers pass — and settings is
		// a one-row table.
		if _, err := tx.ExecContext(ctx, `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("update settings: lock table: %w", err)
		}
		if err := writeSettingsMerged(ctx, tx, merge); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("update settings: commit: %w", err)
		}
		return nil
	}

	conn, err := r.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("update settings: acquire connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("update settings: begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := writeSettingsMerged(ctx, conn, merge); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("update settings: commit: %w", err)
	}
	committed = true
	return nil
}

// writeSettingsMerged is the engine-neutral body of the settings cycle: read
// the blob on an executor that already holds the database write lock, run the
// merge on it, write it back.
func writeSettingsMerged(ctx context.Context, w settingsWrite, merge func(existing map[string]any) error) error {
	var rawData string
	err := w.QueryRowContext(ctx, `SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("update settings: read row: %w", err)
	}
	var existing map[string]any
	if err == nil && rawData != "" {
		if err := json.Unmarshal([]byte(rawData), &existing); err != nil {
			return fmt.Errorf("update settings: unmarshal settings data: %w", err)
		}
	}
	if existing == nil {
		existing = make(map[string]any)
	}
	if err := merge(existing); err != nil {
		return err
	}
	b, err := json.Marshal(existing)
	if err != nil {
		return fmt.Errorf("update settings: marshal settings data: %w", err)
	}
	// The write carries no request context: a settings save that is cancelled
	// with the caller leaves the operator with a half-applied change, and the
	// statement itself is atomic.
	if _, err := w.ExecContext(ctx,
		`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		string(b),
	); err != nil {
		return fmt.Errorf("update settings raw: %w", err)
	}
	return nil
}

// SetAutoUpdate updates the autoUpdate flag in the settings table.
func (r *Repo) SetAutoUpdate(enabled bool) error {
	return r.UpdateSettingsRaw(map[string]any{
		"autoUpdate": enabled,
	})
}

// SetProviderStrategy updates or sets the routing strategy and proxy pool for a provider without clobbering other settings.
func (r *Repo) SetProviderStrategy(provider string, strat ProviderStrategy) error {
	return r.updateSettings(func(existing map[string]any) error {
		currentMap, _ := existing["providerStrategies"].(map[string]any)
		if currentMap == nil {
			currentMap = make(map[string]any)
		}

		entry := map[string]any{}
		if existingEntry, ok := currentMap[provider].(map[string]any); ok {
			for ek, ev := range existingEntry {
				entry[ek] = ev
			}
		}

		if strat.ProxyPoolID != "" {
			entry["proxyPoolId"] = strat.ProxyPoolID
		}
		if strat.RotateStrategy != "" {
			entry["rotateStrategy"] = strat.RotateStrategy
			entry["fallbackStrategy"] = strat.RotateStrategy
		}
		if strat.StickyLimit > 0 {
			entry["stickyLimit"] = strat.StickyLimit
			entry["stickyRoundRobinLimit"] = strat.StickyLimit
		}
		entry["strictModelAssignment"] = strat.StrictModelAssignment

		currentMap[provider] = entry
		existing["providerStrategies"] = currentMap
		return nil
	})
}

// SetComboStrategy updates or sets the routing strategy for a combo without clobbering other settings.
func (r *Repo) SetComboStrategy(comboName string, strat ComboStrategy) error {
	return r.updateSettings(func(existing map[string]any) error {
		currentMap, _ := existing["comboStrategies"].(map[string]any)
		if currentMap == nil {
			currentMap = make(map[string]any)
		}

		entry := map[string]any{}
		if existingEntry, ok := currentMap[comboName].(map[string]any); ok {
			for ek, ev := range existingEntry {
				entry[ek] = ev
			}
		}

		if strat.Strategy != "" {
			entry["strategy"] = strat.Strategy
			entry["fallbackStrategy"] = strat.Strategy
		}
		if strat.StickyLimit > 0 {
			entry["stickyLimit"] = strat.StickyLimit
			entry["stickyRoundRobinLimit"] = strat.StickyLimit
		}
		if strat.JudgeModel != "" {
			entry["judgeModel"] = strat.JudgeModel
		}
		if strat.FirstTokenTimeoutMs > 0 {
			entry["firstTokenTimeoutMs"] = strat.FirstTokenTimeoutMs
		}
		if len(strat.FallbackCombos) > 0 {
			entry["fallbackCombos"] = strat.FallbackCombos
		}
		if strat.ContextWindowMode != "" {
			entry["contextWindowMode"] = strat.ContextWindowMode
		}
		if strat.ContextWindow > 0 {
			entry["contextWindow"] = strat.ContextWindow
		}

		if strat.Strategy == "fallback" && strat.JudgeModel == "" && len(strat.FallbackCombos) == 0 && len(entry) <= 2 {
			delete(currentMap, comboName)
		} else {
			currentMap[comboName] = entry
		}

		existing["comboStrategies"] = currentMap
		return nil
	})
}

// GetProviderOverride returns the stored override for one provider, or nil
// when it has none. It reads the settings blob directly rather than through
// GetSettings because the request path needs one key, not the whole struct.
func (r *Repo) GetProviderOverride(provider string) (*ProviderOverrides, error) {
	raw, err := r.GetSettingsRaw()
	if err != nil {
		return nil, err
	}
	return providerOverrideFromRaw(raw, provider), nil
}

// GetProviderOverrideForRequest is the per-request twin: same answer, but the
// settings row is read at most once per request through the request holder, so
// the forward path's header-override merge does not pay a row read of its own.
func (r *Repo) GetProviderOverrideForRequest(ctx context.Context, provider string) (*ProviderOverrides, error) {
	raw, err := r.settingsRawShared(ctx)
	if err != nil {
		return nil, err
	}
	return providerOverrideFromRaw(raw, provider), nil
}

func providerOverrideFromRaw(raw map[string]any, provider string) *ProviderOverrides {
	all, ok := raw["providerOverrides"].(map[string]any)
	if !ok {
		return nil
	}
	entry, ok := all[provider].(map[string]any)
	if !ok {
		return nil
	}
	ov := &ProviderOverrides{Headers: stringMap(entry["headers"])}
	if sb, ok := entry["seatBudgetMs"].(float64); ok && sb >= 0 {
		ov.SeatBudgetMs = int(sb)
	}
	ov.RetryPolicy = providerRetryPolicyFromRaw(entry["retryPolicy"])
	if mc, ok := entry["comboMemberAttemptCap"].(float64); ok {
		v := int(mc)
		if v < 0 {
			v = 0
		}
		ov.ComboMemberAttemptCap = &v
	}
	return ov
}

// GetHeaders reports the header overrides, which is the only field the
// dashboard's provider modal writes. A nil receiver reads as none so a caller
// clearing an entry needs no separate branch.
func (o *ProviderOverrides) GetHeaders() map[string]string {
	if o == nil {
		return nil
	}
	return o.Headers
}

// SetProviderOverride stores or clears one provider's header override. A nil
// override, or an empty header set, clears the headers, which is how an empty
// PUT does it.
//
// The entry carries more than headers — seatBudgetMs and the combo member
// attempt cap are stored beside them — so this writes the headers key and
// leaves its neighbours alone. Replacing the whole entry would silently drop a
// cap the operator set from Settings the moment they saved a header from the
// provider modal, and the cap would revert to the global value without a word.
func (r *Repo) SetProviderOverride(provider string, override *ProviderOverrides) error {
	return r.updateSettings(func(existing map[string]any) error {
		all, _ := existing["providerOverrides"].(map[string]any)
		if all == nil {
			all = make(map[string]any)
		}
		entry, _ := all[provider].(map[string]any)
		if len(override.GetHeaders()) == 0 {
			delete(entry, "headers")
		} else {
			if entry == nil {
				entry = make(map[string]any, 1)
			}
			entry["headers"] = override.Headers
		}
		if len(entry) == 0 {
			delete(all, provider)
		} else {
			all[provider] = entry
		}
		if len(all) == 0 {
			existing["providerOverrides"] = nil
		} else {
			existing["providerOverrides"] = all
		}
		return nil
	})
}

// GetGuardrailsEnabled reports whether the guardrail taps are active at all.
//
// It reads the settings blob directly rather than through GetSettings because
// it is consulted on the request path, twice per request, and needs one flag
// rather than the whole struct.
//
// The default is true: a policy row is an explicit decision by the operator,
// and silently ignoring it because a setting was never written would be the
// more dangerous reading.
func (r *Repo) GetGuardrailsEnabled() bool {
	raw, err := r.GetSettingsRaw()
	if err != nil || raw == nil {
		return true
	}
	return guardrailsEnabledFromRaw(raw)
}

// GuardrailsEnabledForRequest is the per-request twin: same answer and same
// default-on failure, but the settings row is read at most once per request
// through the request holder — the outbound tap used to pay a row read of its
// own on top of the inbound one.
func (r *Repo) GuardrailsEnabledForRequest(ctx context.Context) bool {
	raw, err := r.settingsRawShared(ctx)
	if err != nil || raw == nil {
		return true
	}
	return guardrailsEnabledFromRaw(raw)
}

func guardrailsEnabledFromRaw(raw map[string]any) bool {
	switch v := raw["guardrailsEnabled"].(type) {
	case bool:
		return v
	case string:
		// The blob is hand-editable through the backup import, so a quoted
		// "false" is a real input rather than a bug to panic on.
		return v != "false" && v != "0"
	default:
		return true
	}
}

// SetGuardrailsEnabled stores the global guardrail kill-switch.
func (r *Repo) SetGuardrailsEnabled(enabled bool) error {
	return r.UpdateSettingsRaw(map[string]any{"guardrailsEnabled": enabled})
}

// RateLimitDefaults is the operator's fallback for keys that set no limit of
// their own.
//
// The defaults apply only where a key's column is 0, so configuring a global
// default never silently caps a key that was deliberately given a higher or
// unlimited budget — and never lifts one that was capped. Resolution order is
// key column, then plan (not ported yet), then this.
type RateLimitDefaults struct {
	// Enabled is the master switch. False leaves every key enforcing only what
	// its own columns say.
	Enabled     bool
	RPM         int
	TPM         int
	Concurrency int
	// PerIP* is the per-client-address ceiling. It exists because a per-key
	// limit protects each key, not the install: a caller holding or minting
	// several keys spends a fresh budget per key while every one stays under
	// its own limit, and the IP is what the upstream account actually sees.
	// All zero means the axis is off, which is every install that never
	// configured it.
	PerIPMinute      int
	PerIPHour        int
	PerIPDay         int
	PerIPConcurrency int
	// WindowSeconds is the RPM/TPM window. Zero means the 60s default.
	WindowSeconds int
}

// DefaultRateLimitSeconds is the sliding window used when the operator has not
// chosen one. It matches the in-memory limiter's own default.
const DefaultRateLimitSeconds = 60

// GetRateLimitDefaults reads the global fallback from the settings blob.
//
// It is read on the request path, so it goes straight to the raw blob rather
// than through GetSettings: a failed read must not stop a key's own limits from
// being enforced, so every field falls back to the zero value rather than
// erroring.
// GetRateLimitDefaults reads the operator's global fallback. The rate-limit
// middleware consults it once per request, so the request path uses
// RateLimitDefaultsForRequest and rides the request's settings holder instead.
func (r *Repo) GetRateLimitDefaults() RateLimitDefaults {
	out := RateLimitDefaults{WindowSeconds: DefaultRateLimitSeconds}
	raw, err := r.GetSettingsRaw()
	if err != nil || raw == nil {
		return out
	}
	return rateLimitDefaultsFromRaw(raw, out)
}

// RateLimitDefaultsForRequest is GetRateLimitDefaults on the request's settings
// holder, so the per-request fallback lookup shares the one row read the rest of
// the chain already paid for.
func (r *Repo) RateLimitDefaultsForRequest(ctx context.Context) RateLimitDefaults {
	out := RateLimitDefaults{WindowSeconds: DefaultRateLimitSeconds}
	raw, err := r.settingsRawShared(ctx)
	if err != nil || raw == nil {
		return out
	}
	return rateLimitDefaultsFromRaw(raw, out)
}

func rateLimitDefaultsFromRaw(raw map[string]any, out RateLimitDefaults) RateLimitDefaults {
	if v, ok := raw["rateLimitEnabled"].(bool); ok {
		out.Enabled = v
	}
	out.RPM = settingsInt(raw["defaultRpm"])
	out.TPM = settingsInt(raw["defaultTpm"])
	out.Concurrency = settingsInt(raw["defaultConcurrency"])
	out.PerIPMinute = settingsInt(raw["perIpRpm"])
	out.PerIPHour = settingsInt(raw["perIpRph"])
	out.PerIPDay = settingsInt(raw["perIpRpd"])
	out.PerIPConcurrency = settingsInt(raw["perIpConcurrency"])
	if w := settingsInt(raw["rateWindowSeconds"]); w > 0 {
		out.WindowSeconds = w
	}
	return out
}

// SetRateLimitDefaults stores the global fallback.
func (r *Repo) SetRateLimitDefaults(d RateLimitDefaults) error {
	return r.UpdateSettingsRaw(map[string]any{
		"rateLimitEnabled":   d.Enabled,
		"defaultRpm":         d.RPM,
		"defaultTpm":         d.TPM,
		"defaultConcurrency": d.Concurrency,
		"perIpRpm":           d.PerIPMinute,
		"perIpRph":           d.PerIPHour,
		"perIpRpd":           d.PerIPDay,
		"perIpConcurrency":   d.PerIPConcurrency,
		"rateWindowSeconds":  d.WindowSeconds,
	})
}
