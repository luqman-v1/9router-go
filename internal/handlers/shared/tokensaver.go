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

func (c *TokenSaverConfig) RTKEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rtkEnabled
}

func (c *TokenSaverConfig) SetRTK(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rtkEnabled = v
}

func (c *TokenSaverConfig) CavemanEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanEnabled
}

func (c *TokenSaverConfig) CavemanLevel() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cavemanLevel == "" {
		return "full"
	}
	return c.cavemanLevel
}

func (c *TokenSaverConfig) SetCaveman(v bool, level ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cavemanEnabled = v
	if len(level) > 0 && level[0] != "" {
		c.cavemanLevel = level[0]
	}
}

type cavemanScopeSetting struct {
	enabled *bool
	level   string
}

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

func (c *TokenSaverConfig) PonytailEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ponytailEnabled
}

func (c *TokenSaverConfig) PonytailLevel() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ponytailLevel == "" {
		return "full"
	}
	return c.ponytailLevel
}

func (c *TokenSaverConfig) SetPonytail(v bool, level ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ponytailEnabled = v
	if len(level) > 0 && level[0] != "" {
		c.ponytailLevel = level[0]
	}
}

func (c *TokenSaverConfig) ADHDEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.adhdEnabled
}

func (c *TokenSaverConfig) ADHDLevel() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.adhdLevel == "" {
		return "full"
	}
	return c.adhdLevel
}

func (c *TokenSaverConfig) SetADHD(v bool, level ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.adhdEnabled = v
	if len(level) > 0 && level[0] != "" {
		c.adhdLevel = level[0]
	}
}

func (c *TokenSaverConfig) SystemPromptEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.systemPromptEnabled
}

func (c *TokenSaverConfig) SystemPromptPrefix() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.systemPromptPrefix
}

func (c *TokenSaverConfig) SystemPromptSuffix() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.systemPromptSuffix
}

func (c *TokenSaverConfig) SetSystemPrompt(enabled bool, prefix, suffix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.systemPromptEnabled = enabled
	c.systemPromptPrefix = prefix
	c.systemPromptSuffix = suffix
}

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

func (c *TokenSaverConfig) InjectionGuardEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.injectionGuardEnabled
}

func (c *TokenSaverConfig) SetInjectionGuard(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.injectionGuardEnabled = v
}

func (c *TokenSaverConfig) SemanticCacheEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.semanticCacheEnabled
}

func (c *TokenSaverConfig) SemanticCacheTTL() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.semanticCacheTTL <= 0 {
		return 1440
	}
	return c.semanticCacheTTL
}

func (c *TokenSaverConfig) SemanticCacheMaxEntries() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.semanticCacheMaxEntries <= 0 {
		return 1000
	}
	return c.semanticCacheMaxEntries
}

func (c *TokenSaverConfig) SetSemanticCache(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.semanticCacheEnabled = v
}

func (c *TokenSaverConfig) Snapshot() (rtk, caveman, ponytail bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rtkEnabled, c.cavemanEnabled, c.ponytailEnabled
}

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

func (c *TokenSaverConfig) CavemanAutoClarity() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanAutoClarity
}

func (c *TokenSaverConfig) CavemanLanguage() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cavemanLanguage == "" {
		return "en"
	}
	return c.cavemanLanguage
}

func (c *TokenSaverConfig) CavemanInputMode() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanInputMode
}

func (c *TokenSaverConfig) CavemanPreserveKeywords() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cavemanPreserveKeywords
}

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

func (c *TokenSaverConfig) ReaAllowEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.reaAllowEnabled
}

func (c *TokenSaverConfig) SetReaAllow(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reaAllowEnabled = v
}

func (c *TokenSaverConfig) DedupEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.toolDedupEnabled
}

func (c *TokenSaverConfig) SetDedup(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.toolDedupEnabled = v
}

func (c *TokenSaverConfig) CompactEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.compactEnabled
}

func (c *TokenSaverConfig) SetCompact(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.compactEnabled = v
}

func (c *TokenSaverConfig) SafeCleanupEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.safeCleanupEnabled
}

func (c *TokenSaverConfig) SetSafeCleanup(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.safeCleanupEnabled = v
}

func (c *TokenSaverConfig) PromptCacheEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.promptCacheEnabled
}

func (c *TokenSaverConfig) SetPromptCache(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.promptCacheEnabled = v
}

func (c *TokenSaverConfig) ClaudeCacheTTL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.claudeCacheTTL == translator.ClaudeCacheTTL1h {
		return translator.ClaudeCacheTTL1h
	}
	return translator.ClaudeCacheTTL5m
}

func (c *TokenSaverConfig) HeadroomEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.headroomEnabled
}

func (c *TokenSaverConfig) HeadroomEndpoint() (string, int) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.headroomURL, c.headroomTimeoutMs
}

func (c *TokenSaverConfig) HeadroomEngineName() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return headroom.NormalizeEngine(c.headroomEngine)
}

func (c *TokenSaverConfig) SetAll(rtk, caveman, ponytail bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rtkEnabled = rtk
	c.cavemanEnabled = caveman
	c.ponytailEnabled = ponytail
}
