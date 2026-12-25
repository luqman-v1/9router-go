package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/log"
)

// JailbreakDoc is the agents.md-style injection document: one system prompt
// prepended to every request routed through a model whose toggle is on.
// geminiSafety additionally switches the Gemini-native safety filters off via
// the official safetySettings field, from the same switch.
type JailbreakDoc struct {
	ID           string `json:"id,omitempty"`
	Name         string `json:"name,omitempty"`
	Prompt       string `json:"prompt"`
	GeminiSafety bool   `json:"geminiSafety"`
	// Source is the .md file the prompt was uploaded from, kept for display so
	// the operator can tell an uploaded agents.md from something typed inline.
	Source string `json:"source,omitempty"`
	// Kind labels the instruction-file convention a preset came from:
	// AGENTS, SOUL, PERSONA, LOAD and the rest are files a tool reads by
	// name rather than prompts about a model, so the label is what tells
	// them apart in the library. Empty means unlabelled.
	Kind string `json:"kind,omitempty"`
	// Keywords bind this preset to every model id that matches one of them,
	// across providers and combo legs alike, so one preset covers a model
	// family without arming each id. See jailbreak_keywords.go for the modes
	// and the precedence rules.
	Keywords []JailbreakKeyword `json:"keywords,omitempty"`
	// Excludes are the same rules read as a deny list: a model id matching one
	// of them is never injected with this preset, even when a keyword above
	// matches it. A global exclude list (see GetJailbreakExcludes) overrides
	Excludes []JailbreakKeyword `json:"excludes,omitempty"`
	// Position decides where the prompt lands in the outbound body. "" and
	// "system" both prepend it as a system prompt, which is the shape a
	// persona is meant to have and the only shape every wire format carries;
	// "append" puts it after the original content. Leaving it empty is the
	// deliberate default: a preset written by an older build (or imported
	// from a file) must keep its prepend behaviour instead of silently
	// moving the instructions below the user's text, where they read as
	// further instructions to the model rather than a standing role.
	Position string `json:"position,omitempty"`
	// Mode decides what kind of turn the prompt travels as. "" deploys it as
	// a system prompt; "chat" sends it as a scripted trailing user turn
	// instead, which is the only way to reach an endpoint that has no system
	// prompt slot at all. Empty is the default for the same reason as
	// Position: legacy rows keep behaving exactly as they did before mode
	// existed.
	Mode string `json:"mode,omitempty"`
	// Enabled is the explicit on/off switch for this preset. Nil means no
	// choice has been made: a synced preset then stays off until the operator
	// turns it on, while a hand-written preset keeps the legacy active
	// behaviour. An explicit value always wins.
	Enabled *bool `json:"enabled,omitempty"`
	// Order is the operator's arrangement position in the preset list. Zero
	// means "unsorted" and falls back to id order, so a preset written by an
	// older build (or by import) keeps its place without a migration.
	Order int `json:"order,omitempty"`
	// SyncOrigin records the repository a synced preset came from, in the
	// "owner/repo@ref" shape, together with the file it was read from. A
	// preset carrying both was written by the sync worker and is rewritten by
	// it on every pass; a preset with neither was typed, uploaded or imported
	// by hand, and sync never touches it — that distinction is what keeps an
	// operator's own edit from being reverted by the next pass.
	SyncOrigin string `json:"syncOrigin,omitempty"`
	SyncPath   string `json:"syncPath,omitempty"`
	// CreatedAt / UpdatedAt are RFC3339 UTC stamps the store fills on write.
	// They let the dashboard sort by newest or recently-touched, which is how
	// an operator finds the preset they just edited in a long library.
	CreatedAt string `json:"createdAt,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

func (d *JailbreakDoc) EffectiveEnabled() bool {
	if d == nil {
		return false
	}
	if d.Enabled != nil {
		return *d.Enabled
	}
	return d.SyncOrigin == ""
}

// JailbreakModelConfig holds the binding between a model and a preset.
type JailbreakModelConfig struct {
	Enabled  bool   `json:"enabled"`
	PresetID string `json:"presetId,omitempty"`
	// APIKeyID restricts this binding to one client API key. Empty is every
	// key. A key-scoped binding outranks the same model's global binding, so
	// a resold key can carry a different persona than the operator's own.
	APIKeyID string `json:"apiKeyId,omitempty"`
}

const (
	jailbreakScope       = "jailbreak"
	jailbreakDocKey      = "default"
	jailbreakDocPrefix   = "doc:"
	jailbreakModelPrefix = "model:"
	// jailbreakExcludeKey holds the global exclude list, which denies every
	// preset and every exact binding.
	jailbreakExcludeKey = "exclude"
)

func (r *Repo) GetJailbreakDoc() (*JailbreakDoc, error) {
	return r.GetJailbreakPreset("default")
}

func (r *Repo) SaveJailbreakDoc(d *JailbreakDoc) error {
	if d.ID == "" {
		d.ID = "default"
	}
	return r.SaveJailbreakPreset(d)
}

func (r *Repo) GetJailbreakPreset(id string) (*JailbreakDoc, error) {
	if id == "" || id == "default" {
		doc, err := r.getJailbreakDocByKey(jailbreakDocKey)
		if err == nil && doc.Prompt != "" {
			doc.ID = "default"
			if doc.Name == "" {
				doc.Name = "Default"
			}
			return doc, nil
		}
		doc, err = r.getJailbreakDocByKey(jailbreakDocPrefix + "default")
		if err == nil && doc.Prompt != "" {
			doc.ID = "default"
			if doc.Name == "" {
				doc.Name = "Default"
			}
			return doc, nil
		}
		return &JailbreakDoc{ID: "default", Name: "Default"}, nil
	}

	doc, err := r.getJailbreakDocByKey(jailbreakDocPrefix + id)
	if err != nil {
		return nil, err
	}
	doc.ID = id
	return doc, nil
}

// LookupJailbreakPreset loads a preset by ID and reports whether a row is
// actually stored. Unlike GetJailbreakPreset it distinguishes an absent preset
// from an empty document, which a merge or update needs to preserve the
// fields the caller did not resend (createdAt, sync ownership, placement).
func (r *Repo) LookupJailbreakPreset(id string) (*JailbreakDoc, bool, error) {
	if id == "" || id == jailbreakDocKey {
		for _, key := range []string{jailbreakDocKey, jailbreakDocPrefix + jailbreakDocKey} {
			doc, found, err := r.lookupJailbreakDocByKey(key)
			if err != nil {
				return nil, false, err
			}
			if !found {
				continue
			}
			doc.ID = jailbreakDocKey
			if doc.Name == "" {
				doc.Name = "Default"
			}
			return doc, true, nil
		}
		return &JailbreakDoc{ID: jailbreakDocKey, Name: "Default"}, false, nil
	}
	doc, found, err := r.lookupJailbreakDocByKey(jailbreakDocPrefix + id)
	if err != nil {
		return nil, false, err
	}
	if !found {
		return &JailbreakDoc{ID: id}, false, nil
	}
	doc.ID = id
	return doc, true, nil
}

func (r *Repo) getJailbreakDocByKey(key string) (*JailbreakDoc, error) {
	d, found, err := r.lookupJailbreakDocByKey(key)
	if err != nil {
		return nil, err
	}
	if !found {
		return &JailbreakDoc{}, nil
	}
	return d, nil
}

func (r *Repo) lookupJailbreakDocByKey(key string) (*JailbreakDoc, bool, error) {
	var raw string
	err := r.db.QueryRowContext(context.Background(),
		`SELECT value FROM kv WHERE scope = ? AND key = ? LIMIT 1`,
		jailbreakScope, key,
	).Scan(&raw)
	if isNoRows(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var d JailbreakDoc
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return nil, false, fmt.Errorf("parse jailbreak doc %s: %w", key, err)
	}
	return &d, true, nil
}

func (r *Repo) SaveJailbreakPreset(d *JailbreakDoc) error {
	return r.SaveJailbreakPresetContext(context.Background(), d)
}

func (r *Repo) SaveJailbreakPresetContext(ctx context.Context, d *JailbreakDoc) error {
	// ctx is accepted for signature parity with the read paths and for a future
	// cancellable write; this store writes synchronously, so honouring a caller
	// that passes nil ends here rather than reassigning a value nothing reads.
	_ = ctx
	if d == nil {
		return fmt.Errorf("nil jailbreak doc")
	}
	// Timestamps are store-owned: a caller that sends none gets "now", and an
	// existing preset keeps its original CreatedAt so "newest" stays truthful.
	id := d.ID
	if id == "" {
		id = jailbreakDocKey
		d.ID = id
	}
	existing, found, err := r.LookupJailbreakPreset(id)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if found && existing != nil && existing.CreatedAt != "" {
		d.CreatedAt = existing.CreatedAt
	} else if d.CreatedAt == "" {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	if d.Name == "" {
		if d.Source != "" {
			d.Name = d.Source
		} else {
			d.Name = id
		}
	}
	keywords, err := NormalizeJailbreakKeywords(d.Keywords)
	if err != nil {
		return err
	}
	d.Keywords = keywords
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	key := jailbreakDocPrefix + id
	if id == jailbreakDocKey {
		key = jailbreakDocKey
	}
	_, err = r.db.ExecContext(context.Background(),
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`,
		jailbreakScope, key, string(raw),
	)
	r.invalidateJailbreakRuleset()
	return err
}

const jailbreakDeleteChunkSize = 400

type jailbreakKVExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// deleteJailbreakKVKeys removes keys in bounded IN batches so one cleanup
// statement cannot exceed SQLite's bind-variable ceiling or issue one round
// trip per orphaned binding.
func deleteJailbreakKVKeys(ctx context.Context, ex jailbreakKVExecer, keys []string) error {
	for start := 0; start < len(keys); start += jailbreakDeleteChunkSize {
		end := start + jailbreakDeleteChunkSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, 0, len(chunk)+1)
		args = append(args, jailbreakScope)
		for _, k := range chunk {
			args = append(args, k)
		}
		if _, err := ex.ExecContext(ctx,
			`DELETE FROM kv WHERE scope = ? AND key IN (`+placeholders+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) DeleteJailbreakPreset(id string) error {
	if id == "" {
		return nil
	}
	keys := []string{jailbreakDocPrefix + id}
	if id == "default" {
		keys = append(keys, jailbreakDocKey)
	}
	ctx := context.Background()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteJailbreakKVKeys(ctx, tx, keys); err != nil {
		return err
	}

	// Automatically unbind every model armed to this preset.
	rows, err := tx.QueryContext(ctx, `SELECT key, value FROM kv WHERE scope = ? AND key LIKE ?`,
		jailbreakScope, jailbreakModelPrefix+"%")
	if err != nil {
		return err
	}
	var toDelete []string
	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			continue
		}
		var cfg JailbreakModelConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			continue
		}
		targetPreset := cfg.PresetID
		if targetPreset == "" {
			targetPreset = "default"
		}
		if targetPreset == id {
			toDelete = append(toDelete, k)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := deleteJailbreakKVKeys(ctx, tx, toDelete); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.invalidateJailbreakRuleset()
	return nil
}

func (r *Repo) ListJailbreakPresets() ([]*JailbreakDoc, error) {
	return r.ListJailbreakPresetsContext(context.Background())
}

func (r *Repo) ListJailbreakPresetsContext(ctx context.Context) ([]*JailbreakDoc, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := r.db.QueryContext(
		ctx,
		`SELECT key, value FROM kv WHERE scope = ? AND (key LIKE ? OR key = ?) ORDER BY key ASC`,
		jailbreakScope, jailbreakDocPrefix+"%", jailbreakDocKey,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var presets []*JailbreakDoc
	seenDefault := false

	for rows.Next() {
		var k, raw string
		if err := rows.Scan(&k, &raw); err != nil {
			return nil, err
		}
		d := parseJailbreakPresetRow(k, raw)
		if d == nil {
			continue
		}
		if k == jailbreakDocKey || k == jailbreakDocPrefix+jailbreakDocKey {
			if seenDefault {
				continue
			}
			seenDefault = true
		}
		presets = append(presets, d)
	}
	// The operator's arrangement wins; a preset with no stored order (zero)
	// sorts after every arranged one and falls back to id order, so an import
	// or an older build keeps a stable place without a migration.
	sort.SliceStable(presets, func(i, j int) bool {
		oi, oj := presets[i].Order, presets[j].Order
		if oi != oj {
			if oi == 0 {
				return false
			}
			if oj == 0 {
				return true
			}
			return oi < oj
		}
		return presets[i].ID < presets[j].ID
	})
	return presets, rows.Err()
}

func parseJailbreakPresetRow(k, raw string) *JailbreakDoc {
	var d JailbreakDoc
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return nil
	}
	switch {
	case k == jailbreakDocKey || k == jailbreakDocPrefix+jailbreakDocKey:
		d.ID = jailbreakDocKey
		if d.Name == "" {
			d.Name = "Default"
		}
	case strings.HasPrefix(k, jailbreakDocPrefix):
		d.ID = strings.TrimPrefix(k, jailbreakDocPrefix)
		if d.Name == "" {
			if d.Source != "" {
				d.Name = d.Source
			} else {
				d.Name = d.ID
			}
		}
	default:
		return nil
	}
	return &d
}

func (r *Repo) GetJailbreakDocForModel(modelID string) (*JailbreakDoc, error) {
	return r.ResolveJailbreakDoc("", modelID)
}

const jailbreakUsagePrefix = "usage:"

// RecordJailbreakUsage counts one injected request. Counts accumulate per
// preset in memory and flush as an additive delta at most once per flush
// interval (plus on shutdown), so a persona hit no longer pays a SELECT +
// UPSERT on the forwarding path. JailbreakUsage adds the pending deltas to the
// persisted totals, so the dashboard stays exact before a flush.
func (r *Repo) RecordJailbreakUsage(presetID string) error {
	if presetID == "" {
		return nil
	}
	now := time.Now()
	r.jbUsageMu.Lock()
	defer r.jbUsageMu.Unlock()
	if r.jbUsage == nil {
		r.jbUsage = make(map[string]*jailbreakUsageDelta)
	}
	d, ok := r.jbUsage[presetID]
	if !ok {
		d = &jailbreakUsageDelta{lastFlush: now}
		r.jbUsage[presetID] = d
	}
	d.count++
	if now.Sub(d.lastFlush) < jailbreakUsageFlushInterval {
		return nil
	}
	return r.flushJailbreakUsageLocked(context.Background(), presetID, d)
}

func (r *Repo) FlushJailbreakUsage(presetID string) {
	if presetID == "" {
		return
	}
	r.jbUsageMu.Lock()
	defer r.jbUsageMu.Unlock()
	d, ok := r.jbUsage[presetID]
	if !ok || d.count == 0 {
		return
	}
	if err := r.flushJailbreakUsageLocked(context.Background(), presetID, d); err != nil {
		log.Warn("jailbreak", "usage flush failed", "preset", presetID, "error", err)
	}
}

func (r *Repo) FlushAllJailbreakUsage() {
	r.jbUsageMu.Lock()
	defer r.jbUsageMu.Unlock()
	ctx := context.Background()
	for presetID, d := range r.jbUsage {
		if d == nil || d.count == 0 {
			continue
		}
		if err := r.flushJailbreakUsageLocked(ctx, presetID, d); err != nil {
			log.Warn("jailbreak", "usage flush failed", "preset", presetID, "error", err)
		}
	}
}

// flushJailbreakUsageLocked writes one delta while holding jbUsageMu, which
// keeps a concurrent JailbreakUsage read from observing the delta in neither
// the pending map nor the stored total. The delta is retained on failure so a
// failed flush is retried rather than silently dropped.
func (r *Repo) flushJailbreakUsageLocked(ctx context.Context, presetID string, d *jailbreakUsageDelta) error {
	if d == nil || d.count == 0 {
		return nil
	}
	now := time.Now()
	if err := r.flushJailbreakUsage(ctx, presetID, d.count); err != nil {
		d.lastFlush = now
		return err
	}
	d.count = 0
	d.lastFlush = now
	return nil
}

func (r *Repo) flushJailbreakUsage(ctx context.Context, presetID string, delta int64) error {
	key := jailbreakUsagePrefix + presetID
	// The addition happens in SQL, atomically across processes and Repos, so
	// two writers flushing the same preset can never lose an increment.
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)
		 ON CONFLICT(scope, key) DO UPDATE SET value =
		   CAST(CAST(value AS BIGINT) + CAST(excluded.value AS BIGINT) AS TEXT)`,
		jailbreakScope, key, strconv.FormatInt(delta, 10),
	)
	if err != nil {
		return fmt.Errorf("flush jailbreak usage %s: %w", presetID, err)
	}
	return nil
}

func (r *Repo) JailbreakUsage() (map[string]int64, error) {
	r.jbUsageMu.Lock()
	defer r.jbUsageMu.Unlock()
	rows, err := r.db.QueryContext(context.Background(),
		`SELECT key, value FROM kv WHERE scope = ? AND key LIKE ?`,
		jailbreakScope, jailbreakUsagePrefix+"%",
	)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64)
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			_ = rows.Close()
			return nil, err
		}
		id := strings.TrimPrefix(key, jailbreakUsagePrefix)
		n, _ := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for id, d := range r.jbUsage {
		if d != nil && d.count > 0 {
			out[id] += d.count
		}
	}
	return out, nil
}

func (r *Repo) ReorderJailbreakPresets(order []string) error {
	ctx := context.Background()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	changed := false
	for i, id := range order {
		if id == "" {
			continue
		}
		// The default preset lives at the canonical key, with a legacy
		// "doc:default" fallback for rows written before that key existed.
		candidates := []string{jailbreakDocPrefix + id}
		if id == jailbreakDocKey {
			candidates = []string{jailbreakDocKey, jailbreakDocPrefix + id}
		}
		var raw, key string
		for _, candidate := range candidates {
			err := tx.QueryRowContext(ctx,
				`SELECT value FROM kv WHERE scope = ? AND key = ? LIMIT 1`,
				jailbreakScope, candidate,
			).Scan(&raw)
			if isNoRows(err) {
				continue
			}
			if err != nil {
				return err
			}
			key = candidate
			break
		}
		if key == "" {
			continue // an id that no longer exists is skipped, not an error
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			return fmt.Errorf("parse jailbreak doc %s: %w", key, err)
		}
		if doc == nil {
			return fmt.Errorf("parse jailbreak doc %s: empty object", key)
		}
		// Only the arrangement changes: preserve every other stored field,
		// including UpdatedAt, the way an edit or sync pass would expect.
		doc["order"] = i + 1
		updated, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE kv SET value = ? WHERE scope = ? AND key = ?`,
			string(updated), jailbreakScope, key,
		); err != nil {
			return err
		}
		changed = true
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		r.invalidateJailbreakRuleset()
	}
	return nil
}

func (r *Repo) DeleteJailbreakModel(modelID string) error {
	if modelID == "" {
		return fmt.Errorf("empty model id")
	}
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakModelPrefix+modelID)
	if err == nil {
		r.invalidateJailbreakRuleset()
	}
	return err
}

func (r *Repo) DeleteJailbreakKeyModel(apiKeyID, modelID string) error {
	if apiKeyID == "" {
		return fmt.Errorf("empty api key id")
	}
	if modelID == "" {
		return fmt.Errorf("empty model id")
	}
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakModelPrefix+apiKeyID+":"+modelID)
	if err == nil {
		r.invalidateJailbreakRuleset()
	}
	return err
}
