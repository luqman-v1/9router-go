package chat

import (
	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// modelsListModeFromQuery reads the listing scope from the request. Absent
// params keep the upstream default (modeListAll) so existing clients are
// unaffected: `?connected=1` narrows to usable providers, `?all=1` forces the
// full catalog.
func modelsListModeFromQuery(r *http.Request) ModelsListMode {
	q := r.URL.Query()
	if queryFlagEnabled(q.Get("connected")) {
		return modeListConnected
	}
	if queryFlagEnabled(q.Get("all")) {
		return modeListCatalog
	}
	return modeListAll
}

// queryFlagEnabled treats an explicit "1"/"true" as on, matching the loose
// boolean parsing the rest of the dashboard API uses. An absent value is off,
// so `?all` alone (no value) also reads as false and the default applies.
func queryFlagEnabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// HandleModels responds with the list of available model identifiers.
//
// Scope is controlled by query parameters:
//   - default        upstream behaviour: full static catalog on a fresh
//     install, connection-scoped once connections exist
//   - ?connected=1   only providers with an active connection, plus registry
//     noAuth providers — the set a client can actually call
//   - ?all=1         always the full static catalog, connections ignored
//
// The response always carries `mode` and `connections` so a caller can tell a
// candidate catalog from a usable model list.
func (h *ChatHandler) HandleModels(w http.ResponseWriter, r *http.Request) {
	mode := modelsListModeFromQuery(r)
	result := h.buildModelsListResult(r.Context(), mode)
	visible, err := h.filterModelsByAccess(r, requestKey(r), result.Models)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	modelsJSON, err := json.Marshal(visible)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to encode models")
		return
	}
	handlerutil.WriteModelsList(w, http.StatusOK, map[string]any{
		"object":      "list",
		"mode":        result.Mode,
		"connections": result.Connections,
	}, modelsJSON)
}

// HandleModelsInfo returns metadata for a specific model.
// GET /v1/models/info?id={modelId}
func (h *ChatHandler) HandleModelsInfo(w http.ResponseWriter, r *http.Request) {
	modelID := r.URL.Query().Get("id")
	if modelID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing id query parameter")
		return
	}

	// Per-key policy: a key that cannot dispatch the model gets no metadata
	// for it either, so /v1/models/info cannot be used to probe the catalog.
	if err := h.checkModelAccess(requestKey(r), modelID); err != nil {
		writeModelAccessError(w, err)
		return
	}

	modelInfo, err := h.resolveModel(r.Context(), modelID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, fmt.Sprintf("model not found: %s", modelID))
		return
	}

	caps := providers.GetCapabilitiesDetailForModel(modelInfo.Provider, modelID)

	ctxLen, maxOut := h.declaredTokenLimitsFor(modelInfo.Provider, modelID)
	// Same catalog-by-prefix rule the list uses, before the substring table
	// can claim the gap, so /v1/models/info cannot disagree with GET /v1/models
	// about a custom gateway's limits.
	ctxLen, maxOut = fillCatalogLimitsByPrefix(ctxLen, maxOut, modelID)
	if ctxLen == 0 || maxOut == 0 {
		// Same chain `capabilities` is built from in /v1/models, so the two
		// endpoints agree (per-model caps → catalog → substring table).
		if ctxLen == 0 {
			ctxLen = caps.ContextWindow
		}
		if maxOut == 0 {
			maxOut = caps.MaxOutput
		}
		// Same catalog-by-prefix rule the list uses, before the substring table
		// can claim the gap, so /v1/models/info cannot disagree with GET
		// /v1/models about a custom gateway's limits.
		ctxLen, maxOut = fillTokenLimitGaps(ctxLen, maxOut, modelID)
	}

	// Advertising /v1/chat/completions for an image model sent discovery
	// clients to the wrong lane (#2291): derive the endpoint from the same
	// kind the image listing uses, falling back through the caps table and
	// the id heuristic the LLM list applies.
	endpoint := "/v1/chat/completions"
	switch {
	case providers.GetProviderModelKind(modelInfo.Provider, modelInfo.Model) == "image" || caps.ImageOutput:
		endpoint = "/v1/images/generations"
	case !isLLMModelID(modelInfo.Model):
		endpoint = kindEndpoint("image")
	}

	info := map[string]any{
		"id":                    modelID,
		"object":                "model",
		"owned_by":              modelInfo.Provider,
		"endpoint":              endpoint,
		"context_length":        ctxLen,
		"context_window":        ctxLen,
		"max_completion_tokens": maxOut,
		"max_input_tokens":      ctxLen - maxOut,
		"max_output_tokens":     maxOut,
	}
	if len(modelInfo.ComboModels) > 0 {
		info["combo"] = true
		info["strategy"] = modelInfo.Strategy
		info["models"] = modelInfo.ComboModels
	}

	handlerutil.WriteJSON(w, http.StatusOK, info)
}

// HandleModelsByKind returns models filtered by service kind.
// GET /v1/models/{kind}
func (h *ChatHandler) HandleModelsByKind(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing kind")
		return
	}

	var data []map[string]any
	now := time.Now().Unix()

	// A web provider is the search/fetch lane itself, so upstream publishes one
	// entry per lane — `<alias>/search` when the provider has a searchConfig and
	// `<alias>/fetch` when it has a fetchConfig (src/app/api/v1/models/route.js
	// :612-631). Answering `match = false` for the whole kind left the listing
	// empty and every web client without a model to call.
	if kind == "web" {
		for id, cfg := range providers.KnownProviders {
			alias := providers.GetProviderAlias(id)
			if cfg.SearchURL != "" {
				data = append(data, map[string]any{
					"id":       alias + "/search",
					"object":   "model",
					"kind":     "webSearch",
					"owned_by": alias,
					"endpoint": "/v1/search",
					"created":  now,
				})
			}
			if cfg.FetchURL != "" {
				data = append(data, map[string]any{
					"id":       alias + "/fetch",
					"object":   "model",
					"kind":     "webFetch",
					"owned_by": alias,
					"endpoint": "/v1/web/fetch",
					"created":  now,
				})
			}
		}
		sort.Slice(data, func(i, j int) bool {
			return data[i]["id"].(string) < data[j]["id"].(string)
		})
	} else {
		for id, cfg := range providers.KnownProviders {
			var match bool
			switch kind {
			case "image":
				// Codex image models ride the Responses API, so the provider
				// declares no ImageURL; a catalog image entry alone must
				// admit it here (#2291). A bare ImageURL-only provider keeps
				// its DefaultImageModel fallback below.
				match = cfg.ImageURL != "" || len(providers.ImageModelsForProvider(id)) > 0
			case "tts":
				match = cfg.TTSURL != ""
			case "stt":
				match = cfg.STTURL != ""
			case "systemone":
				match = cfg.SystemoneURL != ""
			case "embedding":
				match = strings.Contains(cfg.BaseURL, "/embeddings")
			case "rerank":
				// Rerank shares the provider's OpenAI-compatible base, so the
				// lane is derived rather than declared: a provider that serves
				// embeddings serves rerank on the same host. Matching on the
				// embeddings marker keeps the listing honest without a second
				// registry column nothing else reads.
				match = strings.Contains(cfg.BaseURL, "/embeddings")
			case "image-to-text":
				match = true
			}
			if !match {
				continue
			}
			// For image generation the provider name alone is not a usable id:
			// the generation endpoint resolves "{provider}/{model}" and rejects
			// a bare alias ("could not resolve model: xai"). List the provider's
			// actual image models, so discovery output can be fed straight back
			// into POST /v1/images/generations.
			if kind == "image" {
				if imageModels := providers.ImageModelsForProvider(id); len(imageModels) > 0 {
					for _, modelID := range imageModels {
						data = append(data, map[string]any{
							"id":       id + "/" + modelID,
							"object":   "model",
							"kind":     kind,
							"owned_by": id,
							"endpoint": kindEndpoint(kind),
							"created":  now,
						})
					}
					continue
				}
				// An ImageURL with no recognisable catalog entry (a relay, a
				// user-defined node) still needs an addressable id.
				data = append(data, map[string]any{
					"id":       id + "/" + providers.DefaultImageModel(id),
					"object":   "model",
					"kind":     kind,
					"owned_by": id,
					"endpoint": kindEndpoint(kind),
					"created":  now,
				})
				continue
			}
			data = append(data, map[string]any{
				"id":       id,
				"object":   "model",
				"kind":     kind,
				"owned_by": id,
				"endpoint": kindEndpoint(kind),
				"created":  now,
			})
		}
	}

	// Per-key policy applies to the kind listing too — it is the same
	// catalogue under a different filter, so it goes through the same filter.
	visible, err := h.filterModelsByAccess(r, requestKey(r), kindEntriesAsModelInfo(data))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	data = kindEntriesFromModelInfo(visible, kind, now)

	if data == nil {
		data = []map[string]any{}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

// HandleModelLookup handles GET /v1/models/* catch-all for both kind filtering and provider/model lookup.
// Port of Next.js src/app/api/v1/models/[...model]/route.js (#3588).
// - GET /v1/models/{kind} -> list filtered by capability (image, tts, stt, embedding, image-to-text, web)
// - GET /v1/models/{provider}/{model} -> single model lookup (e.g. cc/claude-sonnet-5)
func (h *ChatHandler) HandleModelLookup(w http.ResponseWriter, r *http.Request) {
	// Extract suffix after /models
	path := r.URL.Path
	idx := strings.Index(path, "/models")
	if idx == -1 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid path")
		return
	}
	suffix := strings.TrimPrefix(path[idx+len("/models"):], "/")
	// Handle wildcard "*" when no suffix (chi may pass "*")
	if suffix == "*" || suffix == "" {
		suffix = r.PathValue("*")
		if suffix == "" {
			suffix = r.PathValue("kind")
		}
	}
	// Fallback to chi wildcard or kind param
	if suffix == "" {
		if v := r.PathValue("*"); v != "" {
			suffix = v
		} else if v := r.PathValue("kind"); v != "" {
			suffix = v
		}
	}
	suffix = strings.Trim(suffix, "/")
	if decoded, err := url.PathUnescape(suffix); err == nil {
		suffix = decoded
	}
	// Normalize: handle encoded slash in single segment e.g. "cc%2Fclaude-sonnet-5"
	suffix = strings.TrimSpace(suffix)
	if suffix == "" {
		h.HandleModels(w, r)
		return
	}

	// Known kind slugs
	kindSlugMap := map[string]bool{
		"image":         true,
		"tts":           true,
		"stt":           true,
		"embedding":     true,
		"image-to-text": true,
		"web":           true,
	}
	// If suffix is a known kind without slash, delegate to kind handling
	if kindSlugMap[suffix] && !strings.Contains(suffix, "/") {
		// Reuse HandleModelsByKind logic by setting path value
		r.SetPathValue("kind", suffix)
		h.HandleModelsByKind(w, r)
		return
	}

	// Per-key policy before the lookup, so a denied model answers 403 instead
	// of the 404 the client could not act on.
	if err := h.checkModelAccess(requestKey(r), suffix); err != nil {
		writeModelAccessError(w, err)
		return
	}
	// Otherwise treat as provider/model ID lookup.
	if m, ok := h.findModelForLookup(r.Context(), suffix); ok {
		handlerutil.WriteJSON(w, http.StatusOK, m)
		return
	}
	// Also try without provider prefix? No, must be exact.

	handlerutil.WriteJSON(w, http.StatusNotFound, map[string]any{
		"error": map[string]any{
			"message": fmt.Sprintf("The model '%s' does not exist or you do not have access to it.", suffix),
			"type":    "invalid_request_error",
			"code":    "model_not_found",
		},
	})
}

// findModelForLookup resolves a provider/model id against the default list,
// then against the connected-mode list.
//
// The default list is connection-scoped as soon as any connection row exists,
// so a registry noAuth model that /v1/models?connected=1 advertises would 404
// here — the listing endpoint and the lookup endpoint would disagree about
// whether the same model exists. Falling back keeps this route additive in both
// directions: on a fresh install the default list is the full catalog, which
// already contains everything connected mode offers, and on a configured
// install connected mode is the superset. Replacing the lookup outright with
// connected mode would instead make a fresh install stricter, turning the
// credentialed-provider lookups that resolve today into 404s.
func (h *ChatHandler) findModelForLookup(ctx context.Context, modelID string) (ModelInfoObject, bool) {
	if m, ok := findModelByID(h.buildModelsList(ctx), modelID); ok {
		return m, true
	}
	return findModelByID(h.buildModelsListResult(ctx, modeListConnected).Models, modelID)
}

// findModelByID scans the published list for an exact provider/model id.
func findModelByID(data []ModelInfoObject, modelID string) (ModelInfoObject, bool) {
	for _, m := range data {
		if m.ID == modelID {
			return m, true
		}
	}
	return ModelInfoObject{}, false
}

// HandleAudioVoices lists available TTS voices for a provider.
// GET /v1/audio/voices?provider={alias}
func (h *ChatHandler) HandleAudioVoices(w http.ResponseWriter, r *http.Request) {
	provider := r.URL.Query().Get("provider")
	if provider == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider query parameter")
		return
	}

	p := resolveProviderAlias(provider)
	cfg, ok := providers.KnownProviders[p]
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusNotFound, fmt.Sprintf("unknown provider: %s", provider))
		return
	}

	voicesURL := cfg.VoicesURL
	if voicesURL == "" && cfg.TTSURL != "" {
		voicesURL = strings.TrimSuffix(cfg.TTSURL, "/text-to-speech") + "/voices"
	}
	if voicesURL == "" {
		handlerutil.WriteJSONError(w, http.StatusNotFound, fmt.Sprintf("no voices endpoint for provider: %s", provider))
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), "GET", voicesURL, nil)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, fmt.Sprintf("create request: %v", err))
		return
	}
	if cfg.AuthHeader != "" && cfg.DefaultAPIKey != "" {
		handlerutil.SetAuthHeader(req, cfg.DefaultAPIKey, cfg.AuthHeader, cfg.AuthScheme)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, fmt.Sprintf("upstream error: %v", err))
		return
	}
	defer func() { _ = resp.Body.Close() }()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
