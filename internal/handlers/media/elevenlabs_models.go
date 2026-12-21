package media

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

// elevenLabsModelsURL is a var so tests can point the fetch at a stand-in.
var elevenLabsModelsURL = "https://api.elevenlabs.io/v1/models"

// elevenLabsModelCacheTTL is the live-catalog cache lifetime (upstream: 24h
// per API key).
const elevenLabsModelCacheTTL = 24 * time.Hour

type elevenLabsModelCacheEntry struct {
	models []map[string]any
	time   time.Time
}

var (
	elevenLabsModelCacheMu sync.Mutex
	elevenLabsModelCache   = map[string]elevenLabsModelCacheEntry{}
)

// fetchElevenLabsModels returns the account's live TTS model catalog, cached
// 24h per API key so the dashboard does not hammer the upstream on every view.
func fetchElevenLabsModels(client *http.Client, ctx context.Context, apiKey string) ([]map[string]any, error) {
	elevenLabsModelCacheMu.Lock()
	if entry, ok := elevenLabsModelCache[apiKey]; ok && time.Since(entry.time) < elevenLabsModelCacheTTL {
		models := entry.models
		elevenLabsModelCacheMu.Unlock()
		return models, nil
	}
	elevenLabsModelCacheMu.Unlock()

	if apiKey == "" {
		return nil, fmt.Errorf("no ElevenLabs API key configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, elevenLabsModelsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("xi-api-key", apiKey)
	resp, err := doDirectOrClient(ctx, client, req, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ElevenLabs models fetch failed: %d", resp.StatusCode) //nolint:staticcheck
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var raw struct {
		Models []struct {
			ModelID             string `json:"model_id"`
			Name                string `json:"name"`
			Description         string `json:"description"`
			CanDoTextToSpeech   bool   `json:"can_do_text_to_speech"`
			RequiresAlphaAccess bool   `json:"requires_alpha_access"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	models := make([]map[string]any, 0, len(raw.Models))
	for _, m := range raw.Models {
		// Upstream filter (elevenlabs.js fetchElevenLabsModels): only
		// TTS-capable models, and alpha-gated ones stay out of the picker
		// until the account has access.
		if !m.CanDoTextToSpeech || m.RequiresAlphaAccess {
			continue
		}
		id := m.ModelID
		if id == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = id
		}
		models = append(models, map[string]any{
			"id":          id,
			"name":        name,
			"description": m.Description,
			"provider":    "elevenlabs",
			"kind":        "tts",
		})
	}

	elevenLabsModelCacheMu.Lock()
	elevenLabsModelCache[apiKey] = elevenLabsModelCacheEntry{models: models, time: time.Now()}
	elevenLabsModelCacheMu.Unlock()
	return models, nil
}

// HandleElevenLabsTTSModels serves the live account model catalog for the TTS
// example card: GET /api/media-providers/tts/elevenlabs/models
func (h *MediaHandler) HandleElevenLabsTTSModels(w http.ResponseWriter, r *http.Request) {
	apiKey := r.URL.Query().Get("apiKey")
	if apiKey == "" {
		apiKey = h.connectionAPIKey("elevenlabs")
	}
	models, err := fetchElevenLabsModels(h.Client, r.Context(), apiKey)
	if err != nil || len(models) == 0 {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"models": elevenLabsStaticTTSModels(), "source": "static"})
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"models": models, "source": "live"})
}

// elevenLabsStaticTTSModels is the builtin catalog the picker falls back to
// when the account has no key or the live fetch fails (upstream route.js
// TTS_MODELS_CONFIG.elevenlabs.models fallback).
func elevenLabsStaticTTSModels() []map[string]any {
	kinds := providers.ProviderModelKinds["elevenlabs"]
	models := make([]map[string]any, 0, len(kinds))
	for id, kind := range kinds {
		if kind != "tts" {
			continue
		}
		models = append(models, map[string]any{"id": id, "name": id, "provider": "elevenlabs", "kind": "tts"})
	}
	sort.Slice(models, func(i, j int) bool { return models[i]["id"].(string) < models[j]["id"].(string) })
	return models
}
