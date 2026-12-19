package db

import (
	"slices"
	"strings"

	"9router/proxy/internal/codexplan"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/pricing"
	json "encoding/json/v2"
)

// parseSettings parses the settings row. The bool is false when the blob is
// not readable.
//
// The row is one JSON blob with one section per feature, so the work is split
// into one function per section: a single function with sixty conditionals
// hides the field a section forgot to read.
func parseSettings(rawData string) (*SettingsData, bool) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawData), &raw); err != nil {
		return nil, false
	}

	s := DefaultSettings()
	applyRTKSettings(s, raw)
	applyTagBudgetSettings(s, raw)
	applyModelBudgetSettings(s, raw)
	applyBudgetReservationSettings(s, raw)
	applyPromptSettings(s, raw)
	applyHeadroomSettings(s, raw)
	applyCacheSettings(s, raw)
	applyObservabilitySettings(s, raw)
	applyFallbackSettings(s, raw)
	applyComboStrategies(s, raw)
	applyProviderStrategies(s, raw)
	applyProviderThinking(s, raw)
	applyCapacityAdapters(s, raw)
	applyProviderOverrides(s, raw)
	applySeatAttemptBudget(s, raw)
	applyComboMemberAttemptCap(s, raw)
	applyTotalRequestTimeout(s, raw)
	applyPerModelRateLimit(s, raw)
	applyCodexPlanOrder(s, raw)
	applyUserModelPricing(s, raw)
	applyAutoBackup(s, raw)
	applyHooks(s, raw)
	applyWebhookSettings(s, raw)
	applyStreamRecoverySettings(s, raw)
	applyDefaultKeyBudgetSettings(s, raw)
	return s, true
}

// applyHooks reads the operator's pre-call and post-call hook lists
// (issue #2715). A stored entry without a URL is dropped: it could only ever
// fail its dial, and a hook that does nothing while sitting on the settings
// page is a silent lie.
func applyHooks(s *SettingsData, raw map[string]any) {
	s.PreCallHooks = readHookList(raw["preCallHooks"])
	s.PostCallHooks = readHookList(raw["postCallHooks"])
}

func readHookList(v any) []HookConfig {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]HookConfig, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		url, _ := entry["url"].(string)
		if url == "" {
			continue
		}
		hook := HookConfig{URL: url}
		// json/v2 decodes every JSON number as float64 here, so the numeric
		// reads are float64 assertions, not int.
		if ms, ok := entry["timeoutMs"].(float64); ok && ms > 0 {
			hook.TimeoutMs = int(ms)
		}
		if blocking, ok := entry["blocking"].(bool); ok {
			hook.Blocking = blocking
		}
		out = append(out, hook)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// applyStreamRecoverySettings reads the transparent stream-recovery switches
// (issue #2713). Both are opt-in: the holdback costs TTFT, so a settings row
// that never named them keeps them off.
func applyStreamRecoverySettings(s *SettingsData, raw map[string]any) {
	if v, ok := raw["streamRecoveryEnabled"].(bool); ok {
		s.StreamRecoveryEnabled = v
	}
	if v, ok := raw["streamLengthContinuationEnabled"].(bool); ok {
		s.StreamLengthContinuationEnabled = v
	}
}

// applyDefaultKeyBudgetSettings reads the copy-on-create budget pair
// (issue #2724). The parse is the pair's only read path — the settings API
// writes the raw JSON and a backup import can too — so the period vocabulary
// is enforced here: a stored value outside daily|weekly|monthly|total reads as
// absent, and the engine's monthly fallback never has to guess what a typo
// meant.
func applyDefaultKeyBudgetSettings(s *SettingsData, raw map[string]any) {
	if n, ok := raw["defaultKeyBudgetMicros"].(float64); ok && n > 0 {
		s.DefaultKeyBudgetMicros = int64(n)
	}
	if p, ok := raw["defaultKeyBudgetPeriod"].(string); ok {
		p = strings.ToLower(strings.TrimSpace(p))
		if IsValidPlanPeriod(p) {
			s.DefaultKeyBudgetPeriod = p
		}
	}
}

// applyWebhookSettings reads the outbound webhook notification block
// (issues #2665, #2684). The events object merges member by member, so a
// payload that names only one flag keeps the stored flags beside it; a
// stored row that never named maskCredentials keeps the default (masking on).
func applyWebhookSettings(s *SettingsData, raw map[string]any) {
	if v, ok := raw["webhookEnabled"].(bool); ok {
		s.WebhookEnabled = v
	}
	if v, ok := raw["webhookUrl"].(string); ok {
		s.WebhookUrl = v
	}
	if v, ok := raw["webhookSecret"].(string); ok {
		s.WebhookSecret = v
	}
	if vm, ok := raw["webhookEvents"].(map[string]any); ok {
		if v, ok := vm["usage"].(bool); ok {
			s.WebhookEvents.Usage = v
		}
		if v, ok := vm["quota"].(bool); ok {
			s.WebhookEvents.Quota = v
		}
		if v, ok := vm["error"].(bool); ok {
			s.WebhookEvents.Error = v
		}
		if v, ok := vm["maskCredentials"].(bool); ok {
			s.WebhookEvents.MaskCredentials = &v
		}
	}
}

// applySystemPromptPresets reads the named custom-prompt presets (upstream
// parity decolua/9router@a7a2848f). A preset without a name, or with a pair
// missing a message, is dropped: a half-filled example turn would be
// prepended to real conversations. The active preset's system text becomes
// the injected prefix, and a legacy prefix edit lands in the active preset,
// so both edit surfaces stay in step.
func applySystemPromptPresets(s *SettingsData, raw map[string]any) {
	cfg, ok := raw["systemPromptPresets"].(map[string]any)
	if !ok {
		return
	}
	active := handlerutil.GetString(cfg, "active")
	var presets []SystemPromptPreset
	items, _ := cfg["presets"].([]any)
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(handlerutil.GetString(m, "name"))
		pairs, ok := presetPairs(m["pairs"])
		if name == "" || !ok {
			continue
		}
		presets = append(presets, SystemPromptPreset{
			Name:   name,
			System: handlerutil.GetString(m, "system"),
			Pairs:  pairs,
		})
	}
	if len(presets) == 0 {
		return
	}
	if legacy := handlerutil.GetString(raw, "systemPromptPrefix"); legacy != "" {
		for i := range presets {
			if presets[i].Name == active {
				presets[i].System = legacy
			}
		}
	}
	s.SystemPromptPresets = &SystemPromptPresetConfig{Active: active, Presets: presets}
	for _, p := range presets {
		if p.Name == active {
			s.SystemPromptPrefix = p.System
		}
	}
}

// presetPairs reads a preset's example turns. An absent or empty list is a
// preset with no pairs; a list with an incomplete pair is refused.
func presetPairs(v any) ([]SystemPromptPair, bool) {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil, true
	}
	pairs := make([]SystemPromptPair, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		user := strings.TrimSpace(handlerutil.GetString(m, "user"))
		assistant := strings.TrimSpace(handlerutil.GetString(m, "assistant"))
		if user == "" || assistant == "" {
			return nil, false
		}
		pairs = append(pairs, SystemPromptPair{User: user, Assistant: assistant})
	}
	return pairs, true
}

// applyUserModelPricing reads the operator price overlay (OmniRoute
// catalogUserPricing.ts pricing source `user`): provider -> model ->
// {input, output, cached, cache_creation}, the four numeric fields the spec
// prices. A row that carries none of them is dropped rather than stored as a
// zero price that would silently cost every request on that model nothing.
func applyUserModelPricing(s *SettingsData, raw map[string]any) {
	up, ok := raw["userModelPricing"].(map[string]any)
	if !ok {
		return
	}
	out := make(map[string]map[string]pricing.ModelPricing, len(up))
	for provider, models := range up {
		pm, ok := models.(map[string]any)
		if !ok {
			continue
		}
		row := make(map[string]pricing.ModelPricing, len(pm))
		for model, v := range pm {
			fm, ok := v.(map[string]any)
			if !ok {
				continue
			}
			p := pricing.ModelPricing{}
			anySet := false
			if n, ok := fm["input"].(float64); ok {
				p.InputPer1M = n
				anySet = true
			}
			if n, ok := fm["output"].(float64); ok {
				p.OutputPer1M = n
				anySet = true
			}
			if n, ok := fm["cached"].(float64); ok {
				p.CachedPer1M = n
				anySet = true
			}
			if n, ok := fm["cache_creation"].(float64); ok {
				p.CacheCreationPer1M = n
				anySet = true
			}
			if anySet {
				row[model] = p
			}
		}
		if len(row) > 0 {
			out[provider] = row
		}
	}
	if len(out) > 0 {
		s.UserModelPricing = out
	}
}

// applyAutoBackup reads the daily snapshot knobs. The keep count is clamped
// at use, not here, so the stored row stays what the operator wrote.
func applyAutoBackup(s *SettingsData, raw map[string]any) {
	if v, ok := raw["autoBackupEnabled"].(bool); ok {
		s.AutoBackupEnabled = v
	}
	if v, ok := raw["autoBackupKeep"].(float64); ok {
		s.AutoBackupKeep = int(v)
	}
}

// applyPerModelRateLimit reads the per-model cap block. A value outside its
// clamp is kept as given here and clamped at use, so the stored row stays what
// the operator wrote instead of being silently rewritten on every read.
func applyPerModelRateLimit(s *SettingsData, raw map[string]any) {
	vm, ok := raw["perModelRateLimit"].(map[string]any)
	if !ok {
		return
	}
	cfg := &PerModelRateLimitSettings{}
	if v, ok := vm["enabled"].(bool); ok {
		cfg.Enabled = &v
	}
	if v, ok := vm["limit"].(float64); ok {
		cfg.Limit = int(v)
	}
	if v, ok := vm["windowMs"].(float64); ok {
		cfg.WindowMs = int(v)
	}
	if ovs, ok := vm["overrides"].(map[string]any); ok && len(ovs) > 0 {
		cfg.Overrides = make(map[string]*PerModelRateLimitOverride, len(ovs))
		for k, v := range ovs {
			om, ok := v.(map[string]any)
			if !ok {
				continue
			}
			ov := &PerModelRateLimitOverride{}
			if b, ok := om["enabled"].(bool); ok {
				ov.Enabled = &b
			}
			if n, ok := om["limit"].(float64); ok && n >= 0 {
				ov.Limit = int(n)
			}
			if n, ok := om["windowMs"].(float64); ok && n >= 0 {
				ov.WindowMs = int(n)
			}
			cfg.Overrides[k] = ov
		}
	}
	s.PerModelRateLimit = cfg
}

// applyCavemanScopes reads the per-key / per-model Caveman overrides. An
// unset switch or level keeps inheriting the scope below it, so a scope that
// names only one field is a valid partial override.
func applyCavemanScopes(s *SettingsData, raw map[string]any) {
	scopesRaw, ok := raw["cavemanScopes"].(map[string]any)
	if !ok || len(scopesRaw) == 0 {
		return
	}
	scopes := make(map[string]CavemanScope, len(scopesRaw))
	for k, v := range scopesRaw {
		sm, ok := v.(map[string]any)
		if !ok {
			continue
		}
		scope := CavemanScope{}
		if b, ok := sm["enabled"].(bool); ok {
			scope.Enabled = &b
		}
		if lvl := handlerutil.GetString(sm, "level"); lvl != "" {
			scope.Level = lvl
		}
		if scope.Enabled == nil && scope.Level == "" {
			continue
		}
		scopes[k] = scope
	}
	if len(scopes) > 0 {
		s.CavemanScopes = scopes
	}
}

// applyTotalRequestTimeout reads the end-to-end request bound. A negative value
// is stored as 0 (off) rather than as a request that may run for no time.
func applyTotalRequestTimeout(s *SettingsData, raw map[string]any) {
	if ms, ok := raw[TotalRequestTimeoutSetting].(float64); ok {
		if ms < 0 {
			ms = 0
		}
		s.TotalRequestTimeoutMs = int(ms)
	}
}

func applySeatAttemptBudget(s *SettingsData, raw map[string]any) {
	if sab, ok := raw["seatAttemptBudgetMs"].(float64); ok && sab >= 0 {
		s.SeatAttemptBudgetMs = int(sab)
	}
}

// applyComboMemberAttemptCap reads the member attempt cap. A negative value is
// stored as 0 (off) rather than as a member that may send nothing.
func applyComboMemberAttemptCap(s *SettingsData, raw map[string]any) {
	if cap, ok := raw["comboMemberAttemptCap"].(float64); ok {
		if cap < 0 {
			cap = 0
		}
		s.ComboMemberAttemptCap = int(cap)
	}
}

func applyRTKSettings(s *SettingsData, raw map[string]any) {
	if v, ok := raw["rtkEnabled"].(bool); ok {
		s.RTKEnabled = v
	}
	if v := handlerutil.GetString(raw, "rtkMode"); v != "" {
		s.RTKMode = v
	}
	if v := handlerutil.GetString(raw, "rtkIntensity"); v != "" {
		s.RTKIntensity = v
	}
	if v, ok := raw["rtkMaxLines"].(float64); ok && v > 0 {
		s.RTKMaxLines = int(v)
	}
	if v, ok := raw["rtkMaxChars"].(float64); ok && v > 0 {
		s.RTKMaxChars = int(v)
	}
	if v, ok := raw["rtkDeduplicate"].(bool); ok {
		s.RTKDeduplicate = v
	}
	if cats, ok := raw["rtkCategories"].(map[string]any); ok {
		s.RTKCategories = make(map[string]bool, len(cats))
		for k, cv := range cats {
			if b, ok := cv.(bool); ok {
				s.RTKCategories[k] = b
			}
		}
	}
	if filts, ok := raw["rtkFilters"].(map[string]any); ok {
		s.RTKFilters = make(map[string]bool, len(filts))
		for k, fv := range filts {
			if b, ok := fv.(bool); ok {
				s.RTKFilters[k] = b
			}
		}
	}
	if v := handlerutil.GetString(raw, "rtkRawRetention"); v != "" {
		s.RTKRawRetention = v
	}
}

// applyBudgetReservationSettings reads the in-flight reservation toggle
// (issue #2720). Default on, so only a stored true disables it; the read is
// per request, which is what makes an operator's flip take effect live.
func applyBudgetReservationSettings(s *SettingsData, raw map[string]any) {
	if v, ok := raw["budgetReservationDisabled"].(bool); ok {
		s.BudgetReservationDisabled = v
	}
}

// applyTagBudgetSettings parses the per-tag spend ceilings (#2716). A tag
// key is stored normalized (trimmed, lowercased) to match the ledger column's
// members; an entry that arms no ceiling is dropped so a typo reads as absent
// rather than as a budget that never fires.
func applyTagBudgetSettings(s *SettingsData, raw map[string]any) {
	m, ok := raw["tagBudgets"].(map[string]any)
	if !ok || len(m) == 0 {
		return
	}
	out := make(map[string]TagBudgetConfig, len(m))
	for k, v := range m {
		tag := strings.ToLower(strings.TrimSpace(k))
		if tag == "" {
			continue
		}
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		cfg := TagBudgetConfig{}
		if n, ok := entry["limitMicros"].(float64); ok && n > 0 {
			cfg.LimitMicros = int64(n)
		}
		if p, ok := entry["period"].(string); ok {
			cfg.Period = strings.ToLower(strings.TrimSpace(p))
		}
		if cfg.LimitMicros <= 0 {
			continue
		}
		out[tag] = cfg
	}
	if len(out) > 0 {
		s.TagBudgets = out
	}
}

// applyModelBudgetSettings parses the per-model spend ceilings (issue #2718).
// An entry key names a model exactly or as a glob in the same spelling the
// operator wrote — matching is case-insensitive at the gate, so the key is
// only trimmed here. An entry that arms no ceiling is dropped so a typo reads
// as absent rather than as a budget that never fires.
func applyModelBudgetSettings(s *SettingsData, raw map[string]any) {
	m, ok := raw["modelBudgets"].(map[string]any)
	if !ok || len(m) == 0 {
		return
	}
	out := make(map[string]TagBudgetConfig, len(m))
	for k, v := range m {
		model := strings.TrimSpace(k)
		if model == "" {
			continue
		}
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		cfg := TagBudgetConfig{}
		if n, ok := entry["limitMicros"].(float64); ok && n > 0 {
			cfg.LimitMicros = int64(n)
		}
		if p, ok := entry["period"].(string); ok {
			cfg.Period = strings.ToLower(strings.TrimSpace(p))
		}
		if cfg.LimitMicros <= 0 {
			continue
		}
		out[model] = cfg
	}
	if len(out) > 0 {
		s.ModelBudgets = out
	}
}

func applyPromptSettings(s *SettingsData, raw map[string]any) {
	if v, ok := raw["cavemanEnabled"].(bool); ok {
		s.CavemanEnabled = v
	}
	if v := handlerutil.GetString(raw, "cavemanMode"); v != "" {
		s.CavemanMode = v
	}
	if lvl := handlerutil.GetString(raw, "cavemanLevel"); lvl != "" {
		s.CavemanLevel = lvl
	}
	if v, ok := raw["cavemanAutoClarity"].(bool); ok {
		s.CavemanAutoClarity = v
	}
	if v := handlerutil.GetString(raw, "cavemanLanguage"); v != "" {
		s.CavemanLanguage = v
	}
	if v, ok := raw["cavemanInputMode"].(bool); ok {
		s.CavemanInputMode = v
	}
	if v := handlerutil.GetString(raw, "cavemanPreserveKeywords"); v != "" {
		s.CavemanPreserveKeywords = v
	}
	applyCavemanScopes(s, raw)
	if v, ok := raw["ponytailEnabled"].(bool); ok {
		s.PonytailEnabled = v
	}
	if lvl := handlerutil.GetString(raw, "ponytailLevel"); lvl != "" {
		s.PonytailLevel = lvl
	}
	if v, ok := raw["adhdEnabled"].(bool); ok {
		s.ADHDEnabled = v
	}
	if lvl := handlerutil.GetString(raw, "adhdLevel"); lvl != "" {
		s.ADHDLevel = lvl
	}
	if v, ok := raw["systemPromptEnabled"].(bool); ok {
		s.SystemPromptEnabled = v
	}
	if v := handlerutil.GetString(raw, "systemPromptPrefix"); v != "" {
		s.SystemPromptPrefix = v
	}
	if v := handlerutil.GetString(raw, "systemPromptSuffix"); v != "" {
		s.SystemPromptSuffix = v
	}
	applySystemPromptPresets(s, raw)
	if v, ok := raw["reaAllowEnabled"].(bool); ok {
		s.ReaAllowEnabled = v
	}
	if v, ok := raw["toolDedupEnabled"].(bool); ok {
		s.ToolDedupEnabled = v
	}
	if v, ok := raw["compactEnabled"].(bool); ok {
		s.CompactEnabled = v
	}
	if v, ok := raw["safeCleanupEnabled"].(bool); ok {
		s.SafeCleanupEnabled = v
	}
}

func applyHeadroomSettings(s *SettingsData, raw map[string]any) {
	if v := handlerutil.GetString(raw, "headroomUrl"); v != "" {
		s.HeadroomUrl = v
	}
	if v, ok := raw["headroomEnabled"].(bool); ok {
		s.HeadroomEnabled = v
	}
	if v, ok := raw["headroomAutostart"].(bool); ok {
		s.HeadroomAutostart = v
	}
	// An empty field is not written: the row keeps whatever the default put
	// there, which is the built-in engine. Storing "" would make a later read
	// lose the default and look like a row that never had one.
	if v := handlerutil.GetString(raw, "headroomEngine"); v != "" {
		s.HeadroomEngine = v
	}
	if v, ok := raw["headroomCodeAware"].(bool); ok {
		s.HeadroomCodeAware = v
	}
	if v, ok := raw["headroomKompress"].(bool); ok {
		s.HeadroomKompress = v
	}
	if v, ok := raw["headroomTimeoutMs"].(float64); ok && v > 0 {
		s.HeadroomTimeoutMs = int(v)
	}
}

func applyCacheSettings(s *SettingsData, raw map[string]any) {
	if v, ok := raw["promptCacheEnabled"].(bool); ok {
		s.PromptCacheEnabled = v
	}
	if v, ok := raw["promptTemplatesEnabled"].(bool); ok {
		s.PromptTemplatesEnabled = v
	}
	if v, ok := raw["semanticCacheEnabled"].(bool); ok {
		s.SemanticCacheEnabled = v
	}
	if v, ok := raw["semanticCacheTTL"].(float64); ok && v > 0 {
		s.SemanticCacheTTL = int(v)
	}
	if v, ok := raw["semanticCacheMaxEntries"].(float64); ok && v > 0 {
		s.SemanticCacheMaxEntries = int(v)
	}
	if v, ok := raw["idempotencyWindowMs"].(float64); ok && v > 0 {
		s.IdempotencyWindowMs = int(v)
	}
	// Only the two known windows are accepted: an unknown value would leave the
	// head anchors on the default 5m while the dashboard showed something else.
	if v := handlerutil.GetString(raw, "claudeCacheTtl"); v == "5m" || v == "1h" {
		s.ClaudeCacheTTL = v
	}
	if v, ok := raw["autoUpdate"].(bool); ok {
		s.AutoUpdate = v
	}
}

func applyObservabilitySettings(s *SettingsData, raw map[string]any) {
	if v, ok := raw["enableObservability"].(bool); ok {
		s.EnableObservability = v
	}
	if v := handlerutil.GetString(raw, "observabilityMode"); v != "" {
		s.ObservabilityMode = v
	}
	if v, ok := raw["traceTailSamplingEnabled"].(bool); ok {
		s.TraceTailSamplingEnabled = v
	}
	// Only a real JSON number arms the rate; a string payload must read as
	// unset rather than panic the type assert.
	if v, ok := raw["traceTailSampleRate"].(float64); ok {
		s.TraceTailSampleRate = &v
	}
	if v := settingsInt(raw["traceTailSlowMs"]); v > 0 {
		s.TraceTailSlowMs = v
	}
	if v := settingsInt(raw["retentionDays"]); v >= 0 && raw["retentionDays"] != nil {
		s.RetentionDays = v
	}
	if v := settingsInt(raw["maxRequestRecords"]); v > 0 {
		s.MaxRequestRecords = v
	}
	// The ledger window. Explicit 0 means "keep forever" and is the default, so
	// the value is only taken when the key is actually present — a missing key
	// must not read as an instruction to prune at zero days.
	if _, present := raw["usageHistoryRetentionDays"]; present {
		s.UsageHistoryRetentionDays = settingsInt(raw["usageHistoryRetentionDays"])
	}
}

func applyFallbackSettings(s *SettingsData, raw map[string]any) {
	if fs := handlerutil.GetString(raw, "fallbackStrategy"); fs != "" {
		s.FallbackStrategy = fs
	}
	if v, ok := raw["stickyRoundRobinLimit"].(float64); ok && v > 0 {
		s.StickyRoundRobinLimit = int(v)
	}
	if v, ok := raw["forceFallback"].(bool); ok {
		s.ForceFallback = v
	}
	if cs := handlerutil.GetString(raw, "comboStrategy"); cs != "" {
		s.ComboStrategy = cs
	}
	if v, ok := raw["comboStickyRoundRobinLimit"].(float64); ok && v > 0 {
		s.ComboStickyRoundRobinLimit = int(v)
	}
}

// applyCodexPlanOrder reads the two Codex plan-order keys. The tier list is
// normalized on read as well as on write: the row is hand-editable through the
// settings API, and an unknown label would rank nothing while still being
// echoed back to the dashboard as if it were configured.
func applyCodexPlanOrder(s *SettingsData, raw map[string]any) {
	if v, ok := raw["codexPlanOrderEnabled"].(bool); ok {
		s.CodexPlanOrderEnabled = v
	}
	items, ok := raw["codexPlanOrderTiers"].([]any)
	if !ok {
		return
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		label, ok := item.(string)
		if !ok {
			continue
		}
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" || slices.Contains(out, label) || !codexplan.IsRankableTier(label) {
			continue
		}
		out = append(out, label)
	}
	s.CodexPlanOrderTiers = out
}
