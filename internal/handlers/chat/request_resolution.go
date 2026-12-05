package chat

import (
	"context"
	"strings"
	"sync"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
	"9router/proxy/internal/thinking"
)

// requestResolutionKey types the context key that carries this request's model
// resolution memo.
type requestResolutionKey struct{}

// requestResolutionHolder memoizes resolveModel results for one request. The
// access gate and the dispatcher each resolve the requested model id, and each
// resolution walks provider nodes and the alias kv rows — so one request paid
// for the same walk twice. The holder makes the second lookup a map hit.
type requestResolutionHolder struct {
	mu      sync.Mutex
	byModel map[string]resolvedModel
}

type resolvedModel struct {
	info *ModelInfo
	err  error
}

// withRequestResolution installs the request's resolution memo. The request
// entry points install it once, next to the settings holder; installing it
// twice keeps the first holder, so a nested re-install cannot drop memoized
// entries. A context without the holder resolves per call, as before.
func withRequestResolution(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestResolutionKey{}).(*requestResolutionHolder); ok {
		return ctx
	}
	return context.WithValue(ctx, requestResolutionKey{}, &requestResolutionHolder{byModel: map[string]resolvedModel{}})
}

// withRequestMemos installs every per-request memo the entry points share: the
// settings row, the model resolution, the jailbreak doc, and the connection
// list. Each helper is idempotent, so a nested re-install keeps what earlier
// helpers already filled.
func withRequestMemos(ctx context.Context) context.Context {
	return withRequestJailbreak(withRequestAllowedModels(withRequestResolution(withRequestConnections(withRequestSettingsHolder(ctx)))))
}

// requestAllowedModelsKey types the context key that carries this request's
// allowlist memo.
type requestAllowedModelsKey struct{}

// requestAllowedModelsHolder memoizes effectiveAllowedModels for one request.
// The access gate reads a key's allowlist and its plan's patterns — two
// queries — and a request that falls back across models asks for the same key
// once per attempt, so the same two queries ran again and again for a key
// whose policy cannot change inside a request. The holder makes the later asks
// a map hit.
//
// The error is memoized alongside the patterns: a policy read that failed
// fail-closed must keep failing for the rest of the request rather than
// appearing to succeed on a retry, which is what the resolution memo does with
// its own errors too.
type requestAllowedModelsHolder struct {
	mu    sync.Mutex
	byKey map[string]allowedModelsEntry
}

type allowedModelsEntry struct {
	patterns []string
	err      error
}

// withRequestAllowedModels installs the request's allowlist memo. Like the
// resolution memo it is idempotent, and a context without the holder reads per
// call, as before.
func withRequestAllowedModels(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestAllowedModelsKey{}).(*requestAllowedModelsHolder); ok {
		return ctx
	}
	return context.WithValue(ctx, requestAllowedModelsKey{}, &requestAllowedModelsHolder{byKey: map[string]allowedModelsEntry{}})
}

// allowedModelsForRequest reads the key's effective patterns at most once per
// request. Callers get the memoized slice, not a copy: every caller only reads
// it, and modelAllowed does not mutate what it is handed.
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

// withRequestConnections installs the request's connection-list memo.
func withRequestConnections(ctx context.Context) context.Context {
	return db.WithRequestConnections(ctx)
}

// resolveModelForRequest resolves modelStr with the request's routing prefs at
// most once per request. The memo is keyed by the prefs' canonical bytes plus
// the exact string, so "mycombo" and its flattened leaves resolve
// independently, different prefs never share an entry, and a failed
// resolution is memoized too — the same input cannot start succeeding
// mid-request. Each caller gets a shallow copy: callers replace fields on the
// ModelInfo (ComboModels, Strategy) and must not mutate what the next caller
// of the same request sees.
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

// accessCandidatesCtx is accessCandidates with the request's resolution memo:
// the provider/model candidate is derived from one resolution per request
// instead of a second walk of provider nodes and alias rows.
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

// checkModelAccessCtx is checkModelAccess with the request's resolution memo.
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
