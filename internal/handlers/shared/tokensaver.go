package shared

import (
	"strings"
	"sync"

	"9router/proxy/internal/db"
	"9router/proxy/internal/headroom"
	"9router/proxy/internal/tokensaver"
	"9router/proxy/internal/translator"
)

// TokenSaverConfig holds runtime-configurable token saver flags and levels.
// Thread-safe via RWMutex. Zero value = all off.
type TokenSaverConfig struct {
	mu              sync.RWMutex
	rtkEnabled      bool
	rtkMode         string
	rtkIntensity    string
	rtkMaxLines     int
	rtkMaxChars     int
	rtkDeduplicate  bool
	rtkCategories   map[string]bool
	rtkFilters      map[string]bool
	rtkRawRetention string
	cavemanEnabled  bool
	cavemanMode     string
	cavemanLevel    string
	// cavemanScoped holds the resolved (enabled, level) per key and per model,
	// filled from settings.cavemanScopes. A missing entry means "inherit the
	// global Caveman fields".
	cavemanScoped           map[string]cavemanScopeSetting
	cavemanAutoClarity      bool
	cavemanLanguage         string
	cavemanInputMode        bool
	cavemanPreserveKeywords string
	ponytailEnabled         bool
	ponytailLevel           string
	adhdEnabled             bool
	adhdLevel               string
	systemPromptEnabled     bool
	systemPromptPrefix      string
	systemPromptSuffix      string
	systemPromptPresets     []db.SystemPromptPreset
	systemPromptActive      string
	injectionGuardEnabled   bool
	reaAllowEnabled         bool
	toolDedupEnabled        bool
	compactEnabled          bool
	safeCleanupEnabled      bool
	promptCacheEnabled      bool
	semanticCacheEnabled    bool
	semanticCacheTTL        int
	semanticCacheMaxEntries int
	// claudeCacheTTL is the head-anchor prompt-cache window for Claude requests:
	// "5m" or "1h". Empty means "5m".
	claudeCacheTTL string

	// Headroom in-flight compression. Kept apart from the other savers because
	// it is the only one that talks to another process: the flag, the endpoint
	// and the deadline all have to be right before a request is worth spending
	// a round trip on.
	headroomEnabled   bool
	headroomURL       string
	headroomEngine    string
	headroomTimeoutMs int
}

// NewTokenSaverConfig creates config with initial values.
func NewTokenSaverConfig(rtk, caveman, ponytail bool) *TokenSaverConfig {
	return &TokenSaverConfig{
		rtkEnabled:     rtk,
		rtkMode:        "simple",
		rtkIntensity:   "standard",
		rtkMaxLines:    250,
		rtkMaxChars:    10 * 1024 * 1024,
		rtkDeduplicate: true,
		rtkCategories: map[string]bool{
			"git":     true,
			"build":   true,
			"test":    true,
			"package": true,
			"docker":  true,
			"system":  true,
		},
		rtkRawRetention:         "never",
		cavemanEnabled:          caveman,
		cavemanMode:             "simple",
		cavemanLevel:            "full",
		cavemanAutoClarity:      true,
		cavemanLanguage:         "en",
		cavemanInputMode:        false,
		cavemanPreserveKeywords: "",
		ponytailEnabled:         ponytail,
		ponytailLevel:           "full",
		adhdEnabled:             false,
		adhdLevel:               "full",
		systemPromptEnabled:     false,
		systemPromptPrefix:      "",
		systemPromptSuffix:      "",
		injectionGuardEnabled:   true, // on by default; toggle via settings
		// Off by default: replacing a repeated tool result with a reference
		// rewrites request content, so it waits for the operator to switch it on,
		// like headroom and the semantic cache.
		toolDedupEnabled:   false,
		compactEnabled:     false,
		safeCleanupEnabled: false,
		promptCacheEnabled: false,
		// Off by default. The URL is a default the panel fills in, not a
		// decision, so it starts "not configured" and stays that way until an
		// operator turns headroomEnabled on.
		headroomEnabled:         false,
		headroomURL:             "",
		headroomEngine:          headroom.EngineBuiltin,
		headroomTimeoutMs:       0,
		semanticCacheEnabled:    false,
		semanticCacheTTL:        1440,
		semanticCacheMaxEntries: 1000,
	}
}

// RTKEnabled reports whether RTK input compression is on.
func (c *TokenSaverConfig) RTKEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rtkEnabled
}

// SetRTK toggles RTK input compression.
func (c *TokenSaverConfig) SetRTK(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rtkEnabled = v
}

// CavemanEnabled reports whether Caveman terse output style is on.
func (c *TokenSaverConfig) CavemanEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanEnabled
}

// CavemanLevel returns the active Caveman level, defaulting to "full".
func (c *TokenSaverConfig) CavemanLevel() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cavemanLevel == "" {
		return "full"
	}
	return c.cavemanLevel
}

// SetCaveman toggles Caveman style and optionally sets its level.
func (c *TokenSaverConfig) SetCaveman(v bool, level ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cavemanEnabled = v
	if len(level) > 0 && level[0] != "" {
		c.cavemanLevel = level[0]
	}
}

// cavemanScopeSetting is one scoped override of the Caveman switch (nil =
// inherit) and level ("" = inherit).
type cavemanScopeSetting struct {
	enabled *bool
	level   string
}

// CavemanScoped reports the effective Caveman switch and level for one key and
// model. Each field falls back through model scope, key scope, then the global
// Caveman fields, so a scoped level with no scoped switch keeps the switch of
// the scope below it. Model scopes are exact ids or a trailing-"*" prefix
// pattern, longest match first.
func (c *TokenSaverConfig) CavemanScoped(keyID, model string) (enabled bool, level string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	enabled, level = c.cavemanEnabled, c.cavemanLevel
	for _, sc := range [...]cavemanScopeSetting{
		c.keyScope(keyID),
		c.modelScope(strings.ToLower(strings.TrimSpace(model))),
	} {
		if sc.enabled != nil {
			enabled = *sc.enabled
		}
		if sc.level != "" {
			level = sc.level
		}
	}
	return enabled, level
}

func (c *TokenSaverConfig) modelScope(model string) cavemanScopeSetting {
	scope, ok := c.cavemanScoped[model]
	if ok {
		return scope
	}
	best := ""
	for pattern, sc := range c.cavemanScoped {
		prefix, wildcard := strings.CutSuffix(pattern, "*")
		if !wildcard || prefix == "" || !strings.HasPrefix(model, prefix) || len(prefix) <= len(best) {
			continue
		}
		best, scope = prefix, sc
	}
	return scope
}

func (c *TokenSaverConfig) keyScope(keyID string) cavemanScopeSetting {
	if keyID == "" {
		return cavemanScopeSetting{}
	}
	return c.cavemanScoped["key:"+keyID]
}

// resolveCavemanScopes copies settings.cavemanScopes into the runtime map,
// lower-cased so a model id typed in any case resolves. A scope that names
// neither field is dropped: it would override nothing.
func resolveCavemanScopes(s *db.SettingsData) map[string]cavemanScopeSetting {
	if s == nil || len(s.CavemanScopes) == 0 {
		return nil
	}
	out := make(map[string]cavemanScopeSetting, len(s.CavemanScopes))
	for k, sc := range s.CavemanScopes {
		if sc.Enabled == nil && sc.Level == "" {
			continue
		}
		k = strings.ToLower(k)
		if sc.Level != "" {
			sc.Level = strings.ToLower(sc.Level)
		}
		out[k] = cavemanScopeSetting{enabled: sc.Enabled, level: sc.Level}
	}
	return out
}

// PonytailEnabled reports whether Ponytail lazy dev code style is on.
func (c *TokenSaverConfig) PonytailEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ponytailEnabled
}

// PonytailLevel returns the active Ponytail level, defaulting to "full".
func (c *TokenSaverConfig) PonytailLevel() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ponytailLevel == "" {
		return "full"
	}
	return c.ponytailLevel
}

// SetPonytail toggles Ponytail style and optionally sets its level.
func (c *TokenSaverConfig) SetPonytail(v bool, level ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ponytailEnabled = v
	if len(level) > 0 && level[0] != "" {
		c.ponytailLevel = level[0]
	}
}

// ADHDEnabled reports whether ADHD action-first output style is on.
func (c *TokenSaverConfig) ADHDEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.adhdEnabled
}

// ADHDLevel returns the active ADHD level, defaulting to "full".
func (c *TokenSaverConfig) ADHDLevel() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.adhdLevel == "" {
		return "full"
	}
	return c.adhdLevel
}

// SetADHD toggles ADHD style and optionally sets its level.
func (c *TokenSaverConfig) SetADHD(v bool, level ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.adhdEnabled = v
	if len(level) > 0 && level[0] != "" {
		c.adhdLevel = level[0]
	}
}

// SystemPromptEnabled reports whether global system prompt injection is on.
func (c *TokenSaverConfig) SystemPromptEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.systemPromptEnabled
}

// SystemPromptPrefix returns the text that must lead the system prompt.
func (c *TokenSaverConfig) SystemPromptPrefix() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.systemPromptPrefix
}

// SystemPromptSuffix returns the text that must end the system prompt.
func (c *TokenSaverConfig) SystemPromptSuffix() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.systemPromptSuffix
}

// SetSystemPrompt updates both slots atomically.
func (c *TokenSaverConfig) SetSystemPrompt(enabled bool, prefix, suffix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.systemPromptEnabled = enabled
	c.systemPromptPrefix = prefix
	c.systemPromptSuffix = suffix
}

// ActiveSystemPromptPairs returns the example turns of the active custom
// prompt preset, or nil when no preset is active: a legacy single prompt
// injects no pairs, exactly as before.
func (c *TokenSaverConfig) ActiveSystemPromptPairs() []tokensaver.PromptPair {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var preset *db.SystemPromptPreset
	for i := range c.systemPromptPresets {
		if c.systemPromptPresets[i].Name == c.systemPromptActive {
			preset = &c.systemPromptPresets[i]
			break
		}
	}
	if preset == nil {
		return nil
	}
	pairs := make([]tokensaver.PromptPair, len(preset.Pairs))
	for i, p := range preset.Pairs {
		pairs[i] = tokensaver.PromptPair{User: p.User, Assistant: p.Assistant}
	}
	return pairs
}

// InjectionGuardEnabled reports whether the prompt-injection detector is on.
func (c *TokenSaverConfig) InjectionGuardEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.injectionGuardEnabled
}

// SetInjectionGuard toggles the prompt-injection detector.
func (c *TokenSaverConfig) SetInjectionGuard(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.injectionGuardEnabled = v
}

// SemanticCacheEnabled reports whether prompt/response caching is active.
func (c *TokenSaverConfig) SemanticCacheEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.semanticCacheEnabled
}

// SemanticCacheTTL returns cached response lifetime in minutes.
func (c *TokenSaverConfig) SemanticCacheTTL() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.semanticCacheTTL <= 0 {
		return 1440
	}
	return c.semanticCacheTTL
}

// SemanticCacheMaxEntries returns max entries capacity.
func (c *TokenSaverConfig) SemanticCacheMaxEntries() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.semanticCacheMaxEntries <= 0 {
		return 1000
	}
	return c.semanticCacheMaxEntries
}

// SetSemanticCache toggles the prompt/response cache.
func (c *TokenSaverConfig) SetSemanticCache(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.semanticCacheEnabled = v
}

// Snapshot returns all current values.
func (c *TokenSaverConfig) Snapshot() (rtk, caveman, ponytail bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rtkEnabled, c.cavemanEnabled, c.ponytailEnabled
}

// RTKConfig returns the current RTKConfig snapshot.
func (c *TokenSaverConfig) RTKConfig() tokensaver.RTKConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cats := make(map[string]bool, len(c.rtkCategories))
	for k, v := range c.rtkCategories {
		cats[k] = v
	}
	filts := make(map[string]bool, len(c.rtkFilters))
	for k, v := range c.rtkFilters {
		filts[k] = v
	}
	return tokensaver.RTKConfig{
		Mode:         c.rtkMode,
		Intensity:    c.rtkIntensity,
		MaxLines:     c.rtkMaxLines,
		MaxChars:     c.rtkMaxChars,
		Deduplicate:  c.rtkDeduplicate,
		Categories:   cats,
		Filters:      filts,
		RawRetention: c.rtkRawRetention,
	}
}

// CavemanAutoClarity reports whether auto-clarity bypass is enabled.
func (c *TokenSaverConfig) CavemanAutoClarity() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanAutoClarity
}

// CavemanLanguage returns the target language for Caveman prompts.
func (c *TokenSaverConfig) CavemanLanguage() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cavemanLanguage == "" {
		return "en"
	}
	return c.cavemanLanguage
}

// CavemanInputMode reports whether input prompt pre-compression is enabled.
func (c *TokenSaverConfig) CavemanInputMode() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanInputMode
}

// CavemanPreserveKeywords returns custom keywords that should not be stripped.
func (c *TokenSaverConfig) CavemanPreserveKeywords() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanPreserveKeywords
}

// UpdateFromSettings updates TokenSaverConfig fields from a database SettingsData struct.
func (c *TokenSaverConfig) UpdateFromSettings(s *db.SettingsData) {
	if s == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rtkEnabled = s.RTKEnabled
	if s.RTKMode != "" {
		c.rtkMode = s.RTKMode
	}
	if s.RTKIntensity != "" {
		c.rtkIntensity = s.RTKIntensity
	}
	if s.RTKMaxLines > 0 {
		c.rtkMaxLines = s.RTKMaxLines
	}
	if s.RTKMaxChars > 0 {
		c.rtkMaxChars = s.RTKMaxChars
	}
	c.rtkDeduplicate = s.RTKDeduplicate
	if s.RTKCategories != nil {
		c.rtkCategories = make(map[string]bool, len(s.RTKCategories))
		for k, v := range s.RTKCategories {
			c.rtkCategories[k] = v
		}
	}
	if s.RTKFilters != nil {
		c.rtkFilters = make(map[string]bool, len(s.RTKFilters))
		for k, v := range s.RTKFilters {
			c.rtkFilters[k] = v
		}
	}
	if s.RTKRawRetention != "" {
		c.rtkRawRetention = s.RTKRawRetention
	}

	c.cavemanEnabled = s.CavemanEnabled
	if s.CavemanMode != "" {
		c.cavemanMode = s.CavemanMode
	}
	if s.CavemanLevel != "" {
		c.cavemanLevel = s.CavemanLevel
	}
	c.cavemanAutoClarity = s.CavemanAutoClarity
	if s.CavemanLanguage != "" {
		c.cavemanLanguage = s.CavemanLanguage
	}
	c.cavemanInputMode = s.CavemanInputMode
	c.cavemanPreserveKeywords = s.CavemanPreserveKeywords
	c.cavemanScoped = resolveCavemanScopes(s)

	c.ponytailEnabled = s.PonytailEnabled
	if s.PonytailLevel != "" {
		c.ponytailLevel = s.PonytailLevel
	}
	c.adhdEnabled = s.ADHDEnabled
	if s.ADHDLevel != "" {
		c.adhdLevel = s.ADHDLevel
	}
	c.systemPromptEnabled = s.SystemPromptEnabled
	c.systemPromptPrefix = s.SystemPromptPrefix
	c.systemPromptSuffix = s.SystemPromptSuffix
	c.systemPromptPresets = nil
	c.systemPromptActive = ""
	if s.SystemPromptPresets != nil {
		c.systemPromptPresets = s.SystemPromptPresets.Presets
		c.systemPromptActive = s.SystemPromptPresets.Active
	}
	c.reaAllowEnabled = s.ReaAllowEnabled
	c.toolDedupEnabled = s.ToolDedupEnabled
	c.compactEnabled = s.CompactEnabled
	c.safeCleanupEnabled = s.SafeCleanupEnabled
	c.semanticCacheEnabled = s.SemanticCacheEnabled
	c.promptCacheEnabled = s.PromptCacheEnabled
	if s.SemanticCacheTTL > 0 {
		c.semanticCacheTTL = s.SemanticCacheTTL
	}
	if s.SemanticCacheMaxEntries > 0 {
		c.semanticCacheMaxEntries = s.SemanticCacheMaxEntries
	}
	c.claudeCacheTTL = s.ClaudeCacheTTL
	c.headroomEnabled = s.HeadroomEnabled
	if s.HeadroomUrl != "" {
		c.headroomURL = s.HeadroomUrl
	}
	c.headroomEngine = headroom.NormalizeEngine(s.HeadroomEngine)
	if s.HeadroomTimeoutMs > 0 {
		c.headroomTimeoutMs = s.HeadroomTimeoutMs
	}
}

// ReaAllowEnabled reports whether REA allow mode is on.
func (c *TokenSaverConfig) ReaAllowEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.reaAllowEnabled
}

// SetReaAllow toggles REA allow mode.
func (c *TokenSaverConfig) SetReaAllow(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reaAllowEnabled = v
}

// DedupEnabled reports whether cross-turn tool-output deduplication is on.
func (c *TokenSaverConfig) DedupEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.toolDedupEnabled
}

// SetDedup toggles cross-turn tool-output deduplication.
func (c *TokenSaverConfig) SetDedup(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.toolDedupEnabled = v
}

// CompactEnabled reports whether context compaction by model budget is on.
func (c *TokenSaverConfig) CompactEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.compactEnabled
}

// SetCompact toggles context compaction by model budget.
func (c *TokenSaverConfig) SetCompact(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.compactEnabled = v
}

// SafeCleanupEnabled reports whether the lossless whitespace fold and
// duplicate-system-message cleanup is on.
func (c *TokenSaverConfig) SafeCleanupEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.safeCleanupEnabled
}

// SetSafeCleanup toggles the safe deterministic cleanup stage.
func (c *TokenSaverConfig) SetSafeCleanup(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.safeCleanupEnabled = v
}

// PromptCacheEnabled reports whether the exact-match response cache is armed.
// It is deliberately independent of SemanticCacheEnabled: an operator who
// wants byte-identical answers replayed without a provider call should not
// have to accept similarity matching to get it.
func (c *TokenSaverConfig) PromptCacheEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.promptCacheEnabled
}

// SetPromptCache toggles the exact-match response cache.
func (c *TokenSaverConfig) SetPromptCache(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.promptCacheEnabled = v
}

// ClaudeCacheTTL returns the head-anchor prompt-cache window for Claude
// requests. An unknown or unset value reads as "5m" (the default marker).
func (c *TokenSaverConfig) ClaudeCacheTTL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.claudeCacheTTL == translator.ClaudeCacheTTL1h {
		return translator.ClaudeCacheTTL1h
	}
	return translator.ClaudeCacheTTL5m
}

// HeadroomEnabled reports whether in-flight compression is switched on.
func (c *TokenSaverConfig) HeadroomEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.headroomEnabled
}

// HeadroomEndpoint returns the proxy URL and deadline to use for one request.
// A zero deadline means the caller should fall back to the client's default.
func (c *TokenSaverConfig) HeadroomEndpoint() (string, int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.headroomURL, c.headroomTimeoutMs
}

// HeadroomEngineName returns the selected compression engine, normalized. The
// built-in engine is returned for an empty or unrecognized value, so a caller
// never has to know what a settings row left the field as.
func (c *TokenSaverConfig) HeadroomEngineName() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return headroom.NormalizeEngine(c.headroomEngine)
}

// SetAll sets all flags atomically.
func (c *TokenSaverConfig) SetAll(rtk, caveman, ponytail bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rtkEnabled = rtk
	c.cavemanEnabled = caveman
	c.ponytailEnabled = ponytail
}
