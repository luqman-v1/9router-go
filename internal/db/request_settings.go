package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	json "encoding/json/v2"
)

// requestSettingsKey types the context key that carries this request's settings
// holder.
type requestSettingsKey struct{}

// requestSettingsHolder carries what one request read from the settings row.
// The row's raw string is the single read: both the typed parse and the raw map
// derive from it, so one request pays exactly one row read no matter which
// helpers ask. The holder is stored as a pointer so the first reader fills it
// for everyone downstream in the same request.
//
// mu guards every field: one request's context is shared across goroutines
// (the fusion panels each run on the request ctx), so two helpers can land
// here at once. The lock is held across the lazy row read and parse, not just
// the field writes — the second reader must wait for the first to finish
// filling, not race it.
type requestSettingsHolder struct {
	mu     sync.Mutex
	rawStr string
	// loaded records that rawStr holds the row (or "" for a fresh install);
	// failed records a read that could not answer, so a broken row is not
	// retried once per helper inside one request.
	loaded   bool
	failed   bool
	settings *SettingsData
	raw      map[string]any
}

// WithRequestSettings returns ctx carrying an empty settings holder: the one
// read every request-path settings lookup goes through.
//
// The request entry points install it once. Installing it twice is a no-op —
// the second install keeps the holder the first one created, so a nested helper
// that re-installs cannot throw away what earlier helpers already memoized.
// A context that never went through one still answers correctly — the lookup
// just pays a row read per call, exactly as it did before this holder existed.
func WithRequestSettings(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestSettingsKey{}).(*requestSettingsHolder); ok {
		return ctx
	}
	return context.WithValue(ctx, requestSettingsKey{}, &requestSettingsHolder{})
}

// loadRawStrLocked reads the settings row's raw string into the holder, at most
// once per request. The caller must hold holder.mu. A missing row is a fresh
// install, recorded as "" — not a failure. Any other read error marks the
// holder failed.
func (r *Repo) loadRawStrLocked(holder *requestSettingsHolder) {
	if holder.loaded || holder.failed {
		return
	}
	var rawData string
	err := r.db.QueryRowContext(context.Background(), `SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			holder.rawStr = ""
			holder.loaded = true
			return
		}
		holder.failed = true
		return
	}
	holder.rawStr = rawData
	holder.loaded = true
}

// SettingsForRequest returns the typed settings row for this request, reading
// the row at most once.
//
// GetSettings is deliberately cheap already — it parses the row once and
// reuses the parse — but the row read itself is not free, and the request path
// used to pay it once per helper. A measured profile of one streamed request
// at concurrency 50 showed six of them per request (9.7% of total CPU) for a
// row whose content cannot change inside one request.
//
// The answer is cloned per caller, for the same reason GetSettings clones: a
// caller that replaces a field must not change what the next reader sees. The
// row is still read fresh on the next request, so a settings change the
// dashboard writes between two requests is never served stale.
func (r *Repo) SettingsForRequest(ctx context.Context) *SettingsData {
	shared := r.SettingsSharedForRequest(ctx)
	if shared == nil {
		return nil
	}
	return cloneSettings(shared)
}

// SettingsSharedForRequest returns the same row SettingsForRequest answers with,
// without copying it. Every request-path reader takes this one: the helpers
// read one field each, and each used to pay a full deep clone of the row for
// the privilege — nine clones per request at 9.7KB each in the measured rig.
//
// The returned value is shared with the request memo and the repo's parse
// cache, so callers must read it and never write into it (a nested map handed
// out here is the memoized one). A caller that mutates goes through
// SettingsForRequest, which clones. The row is read fresh on the next request,
// so nothing can be stale, and the value is per-request, so nothing can be
// mutated for anyone else within one.
func (r *Repo) SettingsSharedForRequest(ctx context.Context) *SettingsData {
	holder, ok := ctx.Value(requestSettingsKey{}).(*requestSettingsHolder)
	if !ok || holder == nil {
		// No holder installed: behave like GetSettings for this one call.
		if settings, err := r.readSettingsRow(); err == nil {
			return settings
		}
		return nil
	}
	holder.mu.Lock()
	defer holder.mu.Unlock()
	r.loadRawStrLocked(holder)
	if holder.failed {
		// A row that cannot be read is not a row of defaults: a transient
		// database failure must not silently switch the operator's settings
		// off for the rest of this request. Callers already treat nil as
		// "unset", and one failed read costs one query, not six.
		return nil
	}
	if holder.settings == nil {
		if holder.rawStr == "" {
			holder.settings = DefaultSettings()
		} else if c := r.settingsCache.Load(); c != nil && c.raw == holder.rawStr {
			holder.settings = c.value
		} else if settings, ok := parseSettings(holder.rawStr); ok {
			r.settingsCache.Store(&cachedSettings{raw: holder.rawStr, value: settings})
			holder.settings = settings
		} else {
			holder.failed = true
			return nil
		}
	}
	return holder.settings
}

// SettingsRawForRequest returns the raw settings blob for this request, reading
// the row at most once — the same single read SettingsForRequest pays, so the
// typed and raw views of the row never cost two queries. It serves the
// request-path helpers that need one key (the guardrail kill-switch, a
// provider's header overrides) rather than the whole parsed struct; each of
// those used to pay its own row read per request.
//
// The returned map is a shallow copy per caller; the nested values are shared
// with the memo, so callers must read, not write. With no holder installed it
// behaves like GetSettingsRaw for this one call.
func (r *Repo) SettingsRawForRequest(ctx context.Context) (map[string]any, error) {
	shared, err := r.settingsRawShared(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(shared))
	for k, v := range shared {
		out[k] = v
	}
	return out, nil
}

// settingsRawShared returns the memoized raw map for this request without
// copying it. The request-path readers use it: they read one key, so the
// per-caller copy the exported SettingsRawForRequest pays for the settings
// writers — which merge changes back into a copy they own — is pure overhead
// for them. The returned map is shared with the request memo and the repo's
// cache, so callers must read and never write.
func (r *Repo) settingsRawShared(ctx context.Context) (map[string]any, error) {
	holder, ok := ctx.Value(requestSettingsKey{}).(*requestSettingsHolder)
	if !ok || holder == nil {
		return r.readSettingsRawRow()
	}
	holder.mu.Lock()
	defer holder.mu.Unlock()
	r.loadRawStrLocked(holder)
	if holder.failed {
		return nil, errors.New("get settings raw: the stored settings row is not readable")
	}
	if holder.raw == nil {
		if holder.rawStr == "" {
			holder.raw = map[string]any{}
		} else if c := r.rawSettingsCache.Load(); c != nil && c.raw == holder.rawStr {
			holder.raw = c.value
		} else if err := json.Unmarshal([]byte(holder.rawStr), &holder.raw); err != nil {
			return nil, fmt.Errorf("unmarshal settings data: %w", err)
		} else {
			if holder.raw == nil {
				holder.raw = map[string]any{}
			}
			r.rawSettingsCache.Store(&cachedRawSettings{raw: holder.rawStr, value: holder.raw})
		}
	}
	return holder.raw, nil
}

// readSettingsRow is GetSettings' body: read row 1, parse it, and hand back a
// value that shares nothing with the cached parse.
func (r *Repo) readSettingsRow() (*SettingsData, error) {
	var rawData string
	err := r.db.QueryRowContext(context.Background(), `SELECT data FROM settings WHERE id = 1`).Scan(&rawData)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// A row that does not exist yet is a fresh install, not a failure.
			return DefaultSettings(), nil
		}
		return nil, fmt.Errorf("get settings: %w", err)
	}
	if c := r.settingsCache.Load(); c != nil && c.raw == rawData {
		return cloneSettings(c.value), nil
	}
	settings, ok := parseSettings(rawData)
	if !ok {
		return nil, errors.New("parse settings: the stored settings row is not readable")
	}
	r.settingsCache.Store(&cachedSettings{raw: rawData, value: settings})
	return cloneSettings(settings), nil
}
