package handlers

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

// Chaos Mode (OmniRoute parity, issue #2681): fan one task out to the
// selected providers and report one result per provider, so the operator can
// compare who answers a task well and how fast. Two modes: parallel
// (independent runs) and collaborative (each model builds on the previous
// answer). Each participant's turn is dispatched in-process through the
// engine's own HandleChatCompletions — the playground's seam — so routing,
// combos, limits and usage accounting are the production paths.

const (
	// The settings-kv key OmniRoute persists its config under.
	chaosConfigSettingsKey = "chaosModeConfig"
	// OmniRoute chaosExecutor.MAX_CONCURRENCY.
	chaosMaxConcurrency = 10

	chaosDefaultTimeoutMs = 120000
	chaosDefaultMaxTokens = 4096
	chaosMinTimeoutMs     = 5000
	chaosMaxTimeoutMs     = 600000
	chaosMinMaxTokens     = 256
	chaosMaxMaxTokens     = 128000
	chaosMaxOverrides     = 200
	chaosMaxSystemPrompt  = 10000
	chaosMaxTaskLen       = 100000
	chaosMaxProviders     = 50
)

const chaosDefaultSystemPrompt = `You are one of several AI models working in CHAOS MODE.

Your job:
1. Analyze the user's task thoroughly
2. Produce the best possible response using your unique strengths
3. Be concise but complete — your output will be combined with other models' outputs
4. Do NOT refer to "other models" or "CHAOS MODE" in your response — just answer the task directly`

const chaosCollaborativeSystemPrompt = `You are one of several AI models working in CHAOS MODE (collaborative).

Your job:
1. You will see the task AND the previous model's output
2. Build upon, refine, critique, or extend the previous work
3. Add new insights, fix issues, or provide an alternative perspective
4. Do NOT refer to "CHAOS MODE" or other models explicitly — just contribute your part naturally`

const (
	chaosStatusSuccess = "success"
	chaosStatusError   = "error"
	chaosStatusSkipped = "skipped"
)

const (
	chaosNoModelParticipantError = "No model set for this provider. Set a model for it on the Chaos Mode page or a default model on the connection."
	chaosNoModelRunError         = "No provider has a model set. Set a model for each provider on the Chaos Mode page or a default model on its connection."
	chaosNotEnabledError         = "Chaos Mode is not enabled. Enable it in Dashboard → Chaos Mode."
)

type ChaosProviderOverride struct {
	ProviderID string `json:"providerId"`
	ModelID    string `json:"modelId,omitempty"`
	// Absent reads as true — the zod default(enabled=true) in OmniRoute's
	// schema, so a stored override that predates the flag never disables
	// its provider.
	Enabled *bool `json:"enabled,omitempty"`
}

func (o ChaosProviderOverride) isEnabled() bool { return o.Enabled == nil || *o.Enabled }

type ChaosConfig struct {
	Enabled           bool                    `json:"enabled"`
	DefaultMode       string                  `json:"defaultMode"`
	ProviderOverrides []ChaosProviderOverride `json:"providerOverrides"`
	SystemPrompt      string                  `json:"systemPrompt,omitempty"`
	TimeoutMs         int                     `json:"timeoutMs"`
	MaxTokens         int                     `json:"maxTokens"`
}

// chaosConfigWire mirrors the wire shape with every field optional, so the
// zod .default() semantics — an absent field becomes its default — survive
// the decode; encoding/json/v2 leaves a non-pointer zero for an absent key.
type chaosConfigWire struct {
	Enabled           *bool                    `json:"enabled,omitempty"`
	DefaultMode       *string                  `json:"defaultMode,omitempty"`
	ProviderOverrides *[]ChaosProviderOverride `json:"providerOverrides,omitempty"`
	SystemPrompt      *string                  `json:"systemPrompt,omitempty"`
	TimeoutMs         *int                     `json:"timeoutMs,omitempty"`
	MaxTokens         *int                     `json:"maxTokens,omitempty"`
}

// normalizeChaosConfig applies the schema defaults and enforces the bounds.
// A value outside its bound is a caller mistake (400), matching the zod
// parse the OmniRoute route runs on PUT.
func normalizeChaosConfig(wire chaosConfigWire) (ChaosConfig, error) {
	cfg := ChaosConfig{
		Enabled:     wire.Enabled != nil && *wire.Enabled,
		DefaultMode: "parallel",
		TimeoutMs:   chaosDefaultTimeoutMs,
		MaxTokens:   chaosDefaultMaxTokens,
	}
	if wire.DefaultMode != nil && *wire.DefaultMode != "" {
		cfg.DefaultMode = *wire.DefaultMode
	}
	if cfg.DefaultMode != "parallel" && cfg.DefaultMode != "collaborative" {
		return cfg, fmt.Errorf("defaultMode must be parallel or collaborative")
	}
	if wire.ProviderOverrides != nil {
		cfg.ProviderOverrides = *wire.ProviderOverrides
	}
	// Materialise the zod default(enabled=true): a stored override always
	// carries an explicit flag, so a GET answers true, not an absent key.
	for i := range cfg.ProviderOverrides {
		enabled := cfg.ProviderOverrides[i].isEnabled()
		cfg.ProviderOverrides[i].Enabled = &enabled
	}
	if len(cfg.ProviderOverrides) > chaosMaxOverrides {
		return cfg, fmt.Errorf("providerOverrides: too many entries (max %d)", chaosMaxOverrides)
	}
	for _, o := range cfg.ProviderOverrides {
		if strings.TrimSpace(o.ProviderID) == "" {
			return cfg, fmt.Errorf("providerOverrides: providerId is required")
		}
	}
	if wire.SystemPrompt != nil {
		cfg.SystemPrompt = *wire.SystemPrompt
	}
	if len(cfg.SystemPrompt) > chaosMaxSystemPrompt {
		return cfg, fmt.Errorf("systemPrompt too long (max %d chars)", chaosMaxSystemPrompt)
	}
	if wire.TimeoutMs != nil && *wire.TimeoutMs != 0 {
		cfg.TimeoutMs = *wire.TimeoutMs
	}
	if cfg.TimeoutMs < chaosMinTimeoutMs || cfg.TimeoutMs > chaosMaxTimeoutMs {
		return cfg, fmt.Errorf("timeoutMs must be between %d and %d", chaosMinTimeoutMs, chaosMaxTimeoutMs)
	}
	if wire.MaxTokens != nil && *wire.MaxTokens != 0 {
		cfg.MaxTokens = *wire.MaxTokens
	}
	if cfg.MaxTokens < chaosMinMaxTokens || cfg.MaxTokens > chaosMaxMaxTokens {
		return cfg, fmt.Errorf("maxTokens must be between %d and %d", chaosMinMaxTokens, chaosMaxMaxTokens)
	}
	if cfg.ProviderOverrides == nil {
		cfg.ProviderOverrides = []ChaosProviderOverride{}
	}
	return cfg, nil
}

type ChaosHandler struct {
	repo *db.Repo
	chat *chat.ChatHandler
}

func NewChaosHandler(repo *db.Repo, chatH *chat.ChatHandler) *ChaosHandler {
	return &ChaosHandler{repo: repo, chat: chatH}
}

// chaosConfigFromSettings reads the stored config; a missing or invalid
// stored value falls back to the defaults, exactly like OmniRoute's
// getChaosConfig (a corrupt config must never break the page or the run).
func (h *ChaosHandler) chaosConfigFromSettings() ChaosConfig {
	def := ChaosConfig{
		DefaultMode:       "parallel",
		ProviderOverrides: []ChaosProviderOverride{},
		TimeoutMs:         chaosDefaultTimeoutMs,
		MaxTokens:         chaosDefaultMaxTokens,
	}
	if h.repo == nil {
		return def
	}
	raw, err := h.repo.GetSettingsRaw()
	if err != nil {
		return def
	}
	v, ok := raw[chaosConfigSettingsKey]
	if !ok || v == nil {
		return def
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return def
	}
	var wire chaosConfigWire
	if json.Unmarshal(encoded, &wire) != nil {
		return def
	}
	cfg, err := normalizeChaosConfig(wire)
	if err != nil {
		return def
	}
	return cfg
}

func (h *ChaosHandler) HandleGetChaosConfig(w http.ResponseWriter, r *http.Request) {
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"config": h.chaosConfigFromSettings()})
}

func (h *ChaosHandler) HandlePutChaosConfig(w http.ResponseWriter, r *http.Request) {
	body, err := readChaosBody(w, r)
	if err != nil {
		return
	}
	var wire chaosConfigWire
	if json.Unmarshal(body, &wire) != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	cfg, err := normalizeChaosConfig(wire)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.repo.UpdateSettingsRaw(map[string]any{chaosConfigSettingsKey: cfg}); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"config": cfg, "message": "Chaos config updated"})
}

func (h *ChaosHandler) HandleDeleteChaosConfig(w http.ResponseWriter, r *http.Request) {
	if err := h.repo.UpdateSettingsRaw(map[string]any{chaosConfigSettingsKey: nil}); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"config":  h.chaosConfigFromSettings(),
		"message": "Chaos config reset to defaults",
	})
}

// readChaosBody reads and bounds the request body, answering 400 itself on
// failure so the caller can return directly.
func readChaosBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return nil, err
	}
	defer func() { _ = r.Body.Close() }()
	return body, nil
}

type chaosRunInput struct {
	Task         string   `json:"task"`
	Providers    []string `json:"providers,omitempty"`
	Mode         string   `json:"mode,omitempty"`
	SystemPrompt string   `json:"systemPrompt,omitempty"`
	MaxTokens    *int     `json:"maxTokens,omitempty"`
}

type ChaosModelResult struct {
	ProviderID   string  `json:"providerId"`
	ProviderName string  `json:"providerName"`
	ModelID      string  `json:"modelId"`
	Status       string  `json:"status"`
	Content      *string `json:"content"`
	Error        string  `json:"error,omitempty"`
	DurationMs   int64   `json:"durationMs"`
}

type chaosParticipant struct {
	id           string
	name         string
	provider     string
	defaultModel string
}

func (h *ChaosHandler) HandleChaosRun(w http.ResponseWriter, r *http.Request) {
	if h.chat == nil {
		handlerutil.WriteJSONError(w, http.StatusServiceUnavailable, "chat engine unavailable")
		return
	}
	body, err := readChaosBody(w, r)
	if err != nil {
		return
	}
	var input chaosRunInput
	if json.Unmarshal(body, &input) != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Invalid JSON body")
		return
	}
	if strings.TrimSpace(input.Task) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "Task is required")
		return
	}
	if len(input.Task) > chaosMaxTaskLen {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "task too long")
		return
	}
	if len(input.Providers) > chaosMaxProviders {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, fmt.Sprintf("providers: too many (max %d)", chaosMaxProviders))
		return
	}
	if input.Mode != "" && input.Mode != "parallel" && input.Mode != "collaborative" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "mode must be parallel or collaborative")
		return
	}
	if len(input.SystemPrompt) > chaosMaxSystemPrompt {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, fmt.Sprintf("systemPrompt too long (max %d chars)", chaosMaxSystemPrompt))
		return
	}
	if input.MaxTokens != nil && (*input.MaxTokens < chaosMinMaxTokens || *input.MaxTokens > chaosMaxMaxTokens) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, fmt.Sprintf("maxTokens must be between %d and %d", chaosMinMaxTokens, chaosMaxMaxTokens))
		return
	}

	cfg := h.chaosConfigFromSettings()
	if !cfg.Enabled {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, chaosNotEnabledError)
		return
	}

	participants, skippedResults, failStatus, failMsg := h.selectParticipants(input, cfg)
	if failStatus != 0 {
		handlerutil.WriteJSONError(w, failStatus, failMsg)
		return
	}

	// The executor refuses a run when NO participant has a model — nothing
	// would be dispatched, so the caller learns now rather than getting a
	// table of no-model errors (OmniRoute NO_MODEL_RUN_ERROR). A run whose
	// every requested provider is config-disabled dispatches nothing and
	// answers with its skipped rows instead.
	hasModel := false
	for _, p := range participants {
		if chaosResolveModelID(p, cfg.ProviderOverrides) != "" {
			hasModel = true
			break
		}
	}
	if !hasModel && len(skippedResults) == 0 {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, chaosNoModelRunError)
		return
	}

	mode := cfg.DefaultMode
	if input.Mode != "" {
		mode = input.Mode
	}
	maxTokens := cfg.MaxTokens
	if input.MaxTokens != nil && *input.MaxTokens != 0 {
		maxTokens = *input.MaxTokens
	}
	systemPrompt := input.SystemPrompt
	if systemPrompt == "" {
		systemPrompt = cfg.SystemPrompt
	}
	if systemPrompt == "" {
		if mode == "collaborative" {
			systemPrompt = chaosCollaborativeSystemPrompt
		} else {
			systemPrompt = chaosDefaultSystemPrompt
		}
	}

	startedAt := time.Now().UTC().Format(time.RFC3339)
	var runResults []ChaosModelResult
	if mode == "collaborative" {
		runResults = append(skippedResults, h.runCollaborative(r, participants, cfg.ProviderOverrides, input.Task, systemPrompt, cfg.TimeoutMs, maxTokens)...)
	} else {
		runResults = append(skippedResults, h.runParallel(r, participants, cfg.ProviderOverrides, input.Task, systemPrompt, cfg.TimeoutMs, maxTokens)...)
	}

	resp := map[string]any{
		"task":           input.Task,
		"mode":           mode,
		"startedAt":      startedAt,
		"totalProviders": len(participants) + len(skippedResults),
		"totalResults":   len(runResults),
		"models":         runResults,
	}
	if mode == "collaborative" {
		var contents []string
		for _, res := range runResults {
			if res.Status == chaosStatusSuccess && res.Content != nil {
				contents = append(contents, *res.Content)
			}
		}
		if len(contents) > 0 {
			resp["summary"] = strings.Join(contents, "\n\n---\n\n")
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, resp)
}

// selectParticipants narrows the active connections the way OmniRoute's
// selectChaosProviders does: an explicit providers filter (a name that only
// matches a disabled override comes back as a skipped row instead), else the
// enabled config overrides, else every active connection — deduplicated by
// provider key, first connection wins. results carries skipped rows for
// explicitly-requested providers the config disables.
func (h *ChaosHandler) selectParticipants(input chaosRunInput, cfg ChaosConfig) ([]chaosParticipant, []ChaosModelResult, int, string) {
	conns, err := h.repo.GetProviderConnections("", true)
	if err != nil || len(conns) == 0 {
		return nil, nil, http.StatusBadRequest, "No active provider connections found"
	}

	enabledOverrides := make([]ChaosProviderOverride, 0, len(cfg.ProviderOverrides))
	for _, o := range cfg.ProviderOverrides {
		if o.isEnabled() {
			enabledOverrides = append(enabledOverrides, o)
		}
	}

	var selected []*models.ProviderConnection
	var skipped []*models.ProviderConnection
	if len(input.Providers) > 0 {
		wanted := make(map[string]bool, len(input.Providers))
		for _, p := range input.Providers {
			wanted[strings.ToLower(p)] = true
		}
		matched := make(map[string]bool)
		for _, c := range conns {
			key := strings.ToLower(c.Provider)
			if wanted[key] {
				matched[key] = true
				if chaosDisabledOverrideFor(cfg.ProviderOverrides, key) {
					skipped = append(skipped, c)
				} else {
					selected = append(selected, c)
				}
			}
		}
		if len(selected) == 0 && len(skipped) == 0 {
			return nil, nil, http.StatusBadRequest, "None of the specified providers are active: " + strings.Join(input.Providers, ", ")
		}
	} else if len(enabledOverrides) > 0 {
		overrideKeys := make(map[string]bool, len(enabledOverrides))
		for _, o := range enabledOverrides {
			overrideKeys[strings.ToLower(o.ProviderID)] = true
		}
		for _, c := range conns {
			if overrideKeys[strings.ToLower(c.Provider)] || overrideKeys[strings.ToLower(c.ID)] {
				selected = append(selected, c)
			}
		}
		if len(selected) == 0 {
			selected = conns // soft filter: fall back to every active connection
		}
	} else {
		selected = conns
	}

	seen := make(map[string]bool)
	participants := make([]chaosParticipant, 0, len(selected))
	for _, c := range selected {
		key := c.Provider
		if key == "" {
			key = c.ID
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		name := ""
		if c.Name != nil {
			name = *c.Name
		}
		if name == "" {
			name = c.Provider
		}
		participants = append(participants, chaosParticipant{
			id:           c.ID,
			name:         name,
			provider:     c.Provider,
			defaultModel: chaosConnectionDefaultModel(c),
		})
	}

	results := make([]ChaosModelResult, 0, len(skipped))
	for _, c := range skipped {
		results = append(results, ChaosModelResult{
			ProviderID:   c.ID,
			ProviderName: chaosConnName(c),
			ModelID:      "",
			Status:       chaosStatusSkipped,
			Content:      nil,
			DurationMs:   0,
		})
	}
	return participants, results, 0, ""
}

func chaosConnName(c *models.ProviderConnection) string {
	if c.Name != nil && *c.Name != "" {
		return *c.Name
	}
	return c.Provider
}

// chaosDisabledOverrideFor reports whether providerKey carries an
// enabled=false override — the "reports skipped for disabled ones" clause.
func chaosDisabledOverrideFor(overrides []ChaosProviderOverride, providerKey string) bool {
	for _, o := range overrides {
		if !o.isEnabled() && strings.EqualFold(o.ProviderID, providerKey) {
			return true
		}
	}
	return false
}

// chaosConnectionDefaultModel resolves the connection's own default model
// from its data blob: the top-level defaultModel the provider write stores,
// else providerSpecificData.defaultModel.
func chaosConnectionDefaultModel(c *models.ProviderConnection) string {
	if c == nil || c.Data == "" {
		return ""
	}
	var data struct {
		DefaultModel         string         `json:"defaultModel"`
		ProviderSpecificData map[string]any `json:"providerSpecificData"`
	}
	if json.Unmarshal([]byte(c.Data), &data) != nil {
		return ""
	}
	if m := strings.TrimSpace(data.DefaultModel); m != "" {
		return m
	}
	if s, ok := data.ProviderSpecificData["defaultModel"].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// resolveModelID: an enabled override's modelId wins, then the connection's
// default model. Empty means the participant cannot be dispatched.
func chaosResolveModelID(p chaosParticipant, overrides []ChaosProviderOverride) string {
	for _, o := range overrides {
		if !o.isEnabled() {
			continue
		}
		if strings.EqualFold(o.ProviderID, p.provider) || strings.EqualFold(o.ProviderID, p.id) {
			if m := strings.TrimSpace(o.ModelID); m != "" {
				return m
			}
		}
	}
	return p.defaultModel
}

func (h *ChaosHandler) runParallel(r *http.Request, participants []chaosParticipant, overrides []ChaosProviderOverride, task, systemPrompt string, timeoutMs, maxTokens int) []ChaosModelResult {
	results := make([]ChaosModelResult, len(participants))
	sem := make(chan struct{}, chaosMaxConcurrency)
	var wg sync.WaitGroup
	for i, p := range participants {
		wg.Add(1)
		go func(i int, p chaosParticipant) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = h.dispatchParticipant(r, p, overrides, systemPrompt, task, timeoutMs, maxTokens)
		}(i, p)
	}
	wg.Wait()
	// OmniRoute's ordering: successes first, then by duration.
	sort.SliceStable(results, func(a, b int) bool {
		ra, rb := results[a].Status == chaosStatusSuccess, results[b].Status == chaosStatusSuccess
		if ra != rb {
			return ra
		}
		return results[a].DurationMs < results[b].DurationMs
	})
	return results
}

func (h *ChaosHandler) runCollaborative(r *http.Request, participants []chaosParticipant, overrides []ChaosProviderOverride, task, systemPrompt string, timeoutMs, maxTokens int) []ChaosModelResult {
	results := make([]ChaosModelResult, 0, len(participants))
	context := task
	for _, p := range participants {
		result := h.dispatchParticipant(r, p, overrides, systemPrompt, context, timeoutMs, maxTokens)
		results = append(results, result)
		if result.Status == chaosStatusSuccess && result.Content != nil && *result.Content != "" {
			context = fmt.Sprintf("Task: %s\n\nPrevious model's output:\n%s\n\n---\n\nPlease refine, extend, critique, or provide an alternative perspective on the above.", task, *result.Content)
		}
	}
	return results
}

func (h *ChaosHandler) dispatchParticipant(r *http.Request, p chaosParticipant, overrides []ChaosProviderOverride, systemPrompt, userContent string, timeoutMs, maxTokens int) ChaosModelResult {
	start := time.Now()
	result := ChaosModelResult{
		ProviderID:   p.id,
		ProviderName: p.name,
		Status:       chaosStatusError,
		Content:      nil,
	}
	modelID := chaosResolveModelID(p, overrides)
	if modelID == "" {
		result.Error = chaosNoModelParticipantError
		return result
	}
	result.ModelID = modelID

	payload := map[string]any{
		"model": modelID,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userContent},
		},
		"stream":     false,
		"max_tokens": maxTokens,
	}
	// Deterministic: chat.go hashes the raw body for the prompt cache.
	encoded, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		result.Error = err.Error()
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}

	timeout := time.Duration(timeoutMs) * time.Millisecond
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", bytes.NewReader(encoded))
	if err != nil {
		result.Error = err.Error()
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}
	req.Header.Set("Content-Type", "application/json")
	// The dashboard session authorised this run; the engine lane authorises
	// on a bearer token, which must not leak upstream (playground's rule).
	req.Header.Del("Authorization")

	rec := httptest.NewRecorder()
	h.chat.HandleChatCompletions(rec, req)

	if ctx.Err() == context.DeadlineExceeded {
		result.Error = fmt.Sprintf("timeout (%dms)", timeoutMs)
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}
	if rec.Code != http.StatusOK {
		errText := rec.Body.String()
		if len(errText) > 500 {
			errText = errText[:500]
		}
		result.Error = fmt.Sprintf("API %d: %s", rec.Code, errText)
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			Text string `json:"text"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		result.Error = err.Error()
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}
	content := ""
	if len(parsed.Choices) > 0 {
		content = parsed.Choices[0].Message.Content
		if content == "" {
			content = parsed.Choices[0].Text
		}
	}
	if content == "" {
		content = rec.Body.String()
	}
	result.Status = chaosStatusSuccess
	result.Content = &content
	result.DurationMs = time.Since(start).Milliseconds()
	return result
}
