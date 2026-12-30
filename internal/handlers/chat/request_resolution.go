package chat

import (
	"context"
	"strings"
	"sync"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
	"9router/proxy/internal/thinking"
)

type requestResolutionKey struct{}

type requestResolutionHolder struct {
	mu      sync.Mutex
	byModel map[string]resolvedModel
}

type resolvedModel struct {
	info *ModelInfo
	err  error
}

func withRequestResolution(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestResolutionKey{}).(*requestResolutionHolder); ok {
		return ctx
	}
	return context.WithValue(ctx, requestResolutionKey{}, &requestResolutionHolder{byModel: map[string]resolvedModel{}})
}

func withRequestMemos(ctx context.Context) context.Context {
	return withRequestJailbreak(withRequestAllowedModels(withRequestResolution(withRequestConnections(withRequestSettingsHolder(ctx)))))
}

type requestAllowedModelsKey struct{}

type requestAllowedModelsHolder struct {
	mu    sync.Mutex
	byKey map[string]allowedModelsEntry
}

type allowedModelsEntry struct {
	patterns []string
	err      error
}

func withRequestAllowedModels(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestAllowedModelsKey{}).(*requestAllowedModelsHolder); ok {
		return ctx
	}
	return context.WithValue(ctx, requestAllowedModelsKey{}, &requestAllowedModelsHolder{byKey: map[string]allowedModelsEntry{}})
}

func (h *ChatHandler) allowedModelsForRequest(ctx context.Context, key *models.APIKey) ([]string, error) {
	if key == nil || key.ID == "" {
		return nil, nil
	}
	holder, ok := ctx.Value(requestAllowedModelsKey{}).(*requestAllowedModelsHolder)
	if !ok || holder == nil {
		return h.effectiveAllowedModels(key)
	}
	holder.mu.Lock()
	cached, hit := holder.byKey[key.ID]
	holder.mu.Unlock()
	if hit {
		return cached.patterns, cached.err
	}
	patterns, err := h.effectiveAllowedModels(key)
	holder.mu.Lock()
	holder.byKey[key.ID] = allowedModelsEntry{patterns: patterns, err: err}
	holder.mu.Unlock()
	return patterns, err
}

func withRequestConnections(ctx context.Context) context.Context {
	return db.WithRequestConnections(ctx)
}

func (h *ChatHandler) resolveModelForRequest(ctx context.Context, prefs providerPreferences, modelStr string) (*ModelInfo, error) {
	holder, ok := ctx.Value(requestResolutionKey{}).(*requestResolutionHolder)
	if !ok || holder == nil {
		return h.resolveModelWithPrefs(ctx, modelStr, prefs)
	}
	key := string(prefs.canonical()) + "\x00" + modelStr
	holder.mu.Lock()
	cached, hit := holder.byModel[key]
	holder.mu.Unlock()
	if hit {
		return cloneModelInfo(cached.info), cached.err
	}
	info, err := h.resolveModelWithPrefs(ctx, modelStr, prefs)
	holder.mu.Lock()
	holder.byModel[key] = resolvedModel{info: info, err: err}
	holder.mu.Unlock()
	return cloneModelInfo(info), err
}

func cloneModelInfo(info *ModelInfo) *ModelInfo {
	if info == nil {
		return nil
	}
	cp := *info
	// ComboModels is the one slice a caller is known to replace; copy it so an
	// in-place element edit can never poison the memo for the rest of the
	// request.
	if info.ComboModels != nil {
		cp.ComboModels = append([]string(nil), info.ComboModels...)
	}
	return &cp
}

func (h *ChatHandler) accessCandidatesCtx(ctx context.Context, modelID string) []string {
	bare := stripModelContextMarker(strings.TrimSpace(modelID))
	if clean, _ := thinking.ParseSuffix(bare); clean != "" {
		bare = clean
	}
	out := make([]string, 0, 3)
	add := func(v string) {
		if v == "" {
			return
		}
		for _, existing := range out {
			if existing == v {
				return
			}
		}
		out = append(out, v)
	}
	add(bare)
	add(modelID)
	if info, err := h.resolveModelForRequest(ctx, providerPreferences{}, bare); err == nil && info != nil && info.Provider != "" {
		add(info.Provider + "/" + info.Model)
	}
	return out
}

func (h *ChatHandler) checkModelAccessCtx(ctx context.Context, key *models.APIKey, modelID string) error {
	patterns, err := h.allowedModelsForRequest(ctx, key)
	if err != nil {
		return err
	}
	if modelAllowed(patterns, h.accessCandidatesCtx(ctx, modelID)...) {
		return nil
	}
	return &ErrModelNotAllowed{Model: modelID}
}
