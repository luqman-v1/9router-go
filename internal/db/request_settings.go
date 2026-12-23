package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	json "encoding/json/v2"
)

type requestSettingsKey struct{}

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

func (r *Repo) SettingsForRequest(ctx context.Context) *SettingsData {
	shared := r.SettingsSharedForRequest(ctx)
	if shared == nil {
		return nil
	}
	return cloneSettings(shared)
}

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
