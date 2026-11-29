package db

import (
	"fmt"
	"sync"
	"testing"
)

func TestGetSettings_StrictModelAssignment(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)

	settingsJSON := `{
		"rtkEnabled": true,
		"providerStrategies": {
			"openai": {
				"proxyPoolId": "pool-1",
				"rotateStrategy": "round-robin",
				"strictModelAssignment": true
			},
			"anthropic": {
				"proxyPoolId": "pool-2",
				"rotateStrategy": "none",
				"strictModelAssignment": false
			},
			"gemini": {
				"proxyPoolId": "pool-3"
			}
		}
	}`

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	_, err := database.Exec(`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, settingsJSON)
	if err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}

	if settings == nil {
		t.Fatal("expected non-nil settings")
	}

	stratOpenAI, ok := settings.ProviderStrategies["openai"]
	if !ok {
		t.Fatal("expected provider strategy for openai")
	}
	if !stratOpenAI.StrictModelAssignment {
		t.Errorf("expected StrictModelAssignment true for openai, got false")
	}
	if stratOpenAI.ProxyPoolID != "pool-1" {
		t.Errorf("expected ProxyPoolID pool-1, got %s", stratOpenAI.ProxyPoolID)
	}

	stratAnthropic, ok := settings.ProviderStrategies["anthropic"]
	if !ok {
		t.Fatal("expected provider strategy for anthropic")
	}
	if stratAnthropic.StrictModelAssignment {
		t.Errorf("expected StrictModelAssignment false for anthropic, got true")
	}

	stratGemini, ok := settings.ProviderStrategies["gemini"]
	if !ok {
		t.Fatal("expected provider strategy for gemini")
	}
	if stratGemini.StrictModelAssignment {
		t.Errorf("expected StrictModelAssignment false (default) for gemini, got true")
	}
}

func TestGetSettings_DashboardParityKeys(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)

	// JSON written by Next.js / Svelte 5 dashboard
	settingsJSON := `{
		"fallbackStrategy": "round-robin",
		"stickyRoundRobinLimit": 3,
		"comboStrategy": "round-robin",
		"comboStickyRoundRobinLimit": 2,
		"comboStrategies": {
			"smart-combo": {
				"fallbackStrategy": "round-robin",
				"stickyRoundRobinLimit": 1,
				"judgeModel": "openai/gpt-4o"
			},
			"fusion-combo": {
				"strategy": "fusion",
				"judgeModel": "anthropic/claude-3-opus"
			}
		},
		"providerStrategies": {
			"deepseek": {
				"fallbackStrategy": "round-robin",
				"stickyRoundRobinLimit": 5,
				"proxyPoolId": "pool-ds"
			},
			"openai": {
				"rotateStrategy": "round-robin",
				"stickyLimit": 3
			}
		}
	}`

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	_, err := database.Exec(`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, settingsJSON)
	if err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}

	// Check global strategies
	if s.FallbackStrategy != "round-robin" || s.StickyRoundRobinLimit != 3 {
		t.Errorf("expected global provider fallbackStrategy 'round-robin' limit 3, got %q limit %d", s.FallbackStrategy, s.StickyRoundRobinLimit)
	}
	if s.ComboStrategy != "round-robin" || s.ComboStickyRoundRobinLimit != 2 {
		t.Errorf("expected global comboStrategy 'round-robin' limit 2, got %q limit %d", s.ComboStrategy, s.ComboStickyRoundRobinLimit)
	}

	// Check comboStrategies
	smartCombo, ok := s.ComboStrategies["smart-combo"]
	if !ok {
		t.Fatal("expected comboStrategy for smart-combo")
	}
	if smartCombo.Strategy != "round-robin" || smartCombo.StickyLimit != 1 || smartCombo.JudgeModel != "openai/gpt-4o" {
		t.Errorf("unexpected smart-combo: %+v", smartCombo)
	}

	fusionCombo, ok := s.ComboStrategies["fusion-combo"]
	if !ok {
		t.Fatal("expected comboStrategy for fusion-combo")
	}
	if fusionCombo.Strategy != "fusion" || fusionCombo.JudgeModel != "anthropic/claude-3-opus" {
		t.Errorf("unexpected fusion-combo: %+v", fusionCombo)
	}

	// Check providerStrategies
	dsStrat, ok := s.ProviderStrategies["deepseek"]
	if !ok {
		t.Fatal("expected providerStrategy for deepseek")
	}
	if dsStrat.RotateStrategy != "round-robin" || dsStrat.StickyLimit != 5 || dsStrat.ProxyPoolID != "pool-ds" {
		t.Errorf("unexpected deepseek strategy: %+v", dsStrat)
	}

	oaiStrat, ok := s.ProviderStrategies["openai"]
	if !ok {
		t.Fatal("expected providerStrategy for openai")
	}
	if oaiStrat.RotateStrategy != "round-robin" || oaiStrat.StickyLimit != 3 {
		t.Errorf("unexpected openai strategy: %+v", oaiStrat)
	}
}

func TestGetSettings_ProviderThinkingModeVocabulary(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)

	settingsJSON := `{
		"providerThinking": {
			"cline": {"mode": "HIGH"},
			"openai": {"mode": "banana"},
			"gemini": {"mode": "off"}
		}
	}`

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	if _, err := database.Exec(`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, settingsJSON); err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if settings == nil {
		t.Fatal("expected non-nil settings")
	}

	if got := settings.ProviderThinking["cline"].Mode; got != "high" {
		t.Errorf("cline mode = %q, want high (a mode is normalized)", got)
	}
	if got := settings.ProviderThinking["gemini"].Mode; got != "off" {
		t.Errorf("gemini mode = %q, want off", got)
	}
	if _, ok := settings.ProviderThinking["openai"]; ok {
		t.Errorf("a mode outside the vocabulary must be dropped, got %+v", settings.ProviderThinking["openai"])
	}
}

// TestGetSettingsReflectsAWrite pins the cache contract: the parsed row is
// reused only while the row content is unchanged, so a write is visible on
// the next read whatever wrote it.
func TestGetSettingsReflectsAWrite(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		`{"providerThinking":{"deepseek":{"mode":"off"}}}`,
	); err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	first, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if got := first.ProviderThinking["deepseek"].Mode; got != "off" {
		t.Fatalf("providerThinking = %+v, want the seeded value", first.ProviderThinking)
	}

	// A write through the Repo.
	updated := map[string]any{"providerThinking": map[string]any{"deepseek": map[string]any{"mode": "high"}}}
	if err := repo.UpdateSettingsRaw(updated); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}
	second, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after write: %v", err)
	}
	if got := second.ProviderThinking["deepseek"].Mode; got != "high" {
		t.Errorf("providerThinking = %+v, want the written value", second.ProviderThinking)
	}

	// A write that bypasses the Repo.
	if _, err := database.Exec(`UPDATE settings SET data = ? WHERE id = 1`,
		`{"providerThinking":{"deepseek":{"mode":"auto"}}}`); err != nil {
		t.Fatalf("failed to update settings: %v", err)
	}
	third, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after direct write: %v", err)
	}
	if got := third.ProviderThinking["deepseek"].Mode; got != "auto" {
		t.Errorf("providerThinking = %+v, want the directly written value", third.ProviderThinking)
	}
}

// TestGetSettingsCloneDoesNotShareMaps pins the cache contract: the parsed
// row the caller receives is its own copy, so a caller that writes into a map
// it was handed cannot change the answer the next reader sees.
func TestGetSettingsCloneDoesNotShareMaps(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		`{"providerThinking":{"deepseek":{"mode":"off"}}}`,
	); err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	repo := NewRepo(database)
	first, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	first.ProviderThinking["deepseek"] = ProviderThinking{Mode: "on"}

	second, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if got := second.ProviderThinking["deepseek"].Mode; got != "off" {
		t.Errorf("providerThinking = %q, want the stored value: the caller mutated the cached row", got)
	}
}

func TestGetSettingsCloneDoesNotShareProviderOverrideHeaders(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}
	if _, err := database.Exec(
		`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		`{"providerOverrides":{"deepseek":{"headers":{"X-Test":"one"}}}}`,
	); err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	repo := NewRepo(database)
	first, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	first.ProviderOverrides["deepseek"].Headers["X-Test"] = "poisoned"

	second, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if got := second.ProviderOverrides["deepseek"].Headers["X-Test"]; got != "one" {
		t.Errorf("providerOverrides headers = %q, want the stored value: the caller mutated the cached row", got)
	}
}

// TestUpdateSettingsRawRefusesAnUnreadableRow pins the write path: a row
// that cannot be read is not replaced. Writing back only the update would
// drop every other setting the operator had set, the dashboard password
// among them.
func TestUpdateSettingsRawRefusesAnUnreadableRow(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}
	broken := `{"password":"hash",`
	if _, err := database.Exec(
		`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`,
		broken,
	); err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	repo := NewRepo(database)
	if err := repo.UpdateSettingsRaw(map[string]any{"rtkEnabled": true}); err == nil {
		t.Fatal("a write against an unreadable row must be refused")
	}
	var stored string
	if err := database.QueryRow(`SELECT data FROM settings WHERE id = 1`).Scan(&stored); err != nil {
		t.Fatalf("read settings row: %v", err)
	}
	if stored != broken {
		t.Errorf("the stored row = %q, want it untouched", stored)
	}
}

// TestConcurrentSettingsWritesDoNotLoseKeys pins the write lock: the
// settings row is one JSON blob, and two writers that interleave lose one
// another's keys.
func TestConcurrentSettingsWritesDoNotLoseKeys(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	repo := NewRepo(database)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := repo.UpdateSettingsRaw(map[string]any{fmt.Sprintf("key%d", i): i}); err != nil {
				t.Errorf("UpdateSettingsRaw: %v", err)
			}
		}(i)
	}
	wg.Wait()

	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, ok := raw[fmt.Sprintf("key%d", i)]; !ok {
			t.Errorf("key%d was lost by a concurrent write", i)
		}
	}
}

func TestSetComboAndProviderStrategy_PreservesExistingSettings(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)

	// Seed initial settings with custom fields (e.g. password, rtkEnabled)
	if err := repo.UpdateSettingsRaw(map[string]any{
		"password":   "secret-hashed",
		"rtkEnabled": true,
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw failed: %v", err)
	}

	// Set combo strategy
	if err := repo.SetComboStrategy("my-combo", ComboStrategy{
		Strategy:    "round-robin",
		StickyLimit: 3,
		JudgeModel:  "openai/gpt-4o",
	}); err != nil {
		t.Fatalf("SetComboStrategy failed: %v", err)
	}

	// Set provider strategy
	if err := repo.SetProviderStrategy("anthropic", ProviderStrategy{
		RotateStrategy: "round-robin",
		StickyLimit:    2,
		ProxyPoolID:    "pool-a",
	}); err != nil {
		t.Fatalf("SetProviderStrategy failed: %v", err)
	}

	// Verify raw settings still preserve password and rtkEnabled
	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("GetSettingsRaw failed: %v", err)
	}
	if raw["password"] != "secret-hashed" || raw["rtkEnabled"] != true {
		t.Errorf("settings clobbered: %+v", raw)
	}

	// Verify typed settings reflect the updates
	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if s.ComboStrategies["my-combo"].Strategy != "round-robin" || s.ComboStrategies["my-combo"].StickyLimit != 3 {
		t.Errorf("unexpected combo strategy: %+v", s.ComboStrategies["my-combo"])
	}
	if s.ProviderStrategies["anthropic"].RotateStrategy != "round-robin" || s.ProviderStrategies["anthropic"].StickyLimit != 2 {
		t.Errorf("unexpected provider strategy: %+v", s.ProviderStrategies["anthropic"])
	}
}

// SetComboStrategy persists and reads back the combo window mode fields.
func TestSetComboStrategy_WindowModeRoundTrips(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)
	if err := repo.SetComboStrategy("my-combo", ComboStrategy{
		Strategy:          "fallback",
		ContextWindowMode: ComboWindowModeMax,
		ContextWindow:     1000000,
	}); err != nil {
		t.Fatalf("SetComboStrategy failed: %v", err)
	}

	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	cs := s.ComboStrategies["my-combo"]
	if cs.ContextWindowMode != ComboWindowModeMax {
		t.Errorf("ContextWindowMode = %q, want %q", cs.ContextWindowMode, ComboWindowModeMax)
	}
	if cs.ContextWindow != 1000000 {
		t.Errorf("ContextWindow = %d, want 1000000", cs.ContextWindow)
	}

	// Clearing via zero-value write leaves the fields unset: a second call
	// that only sets the strategy overwrites nothing else, so an empty mode
	// string keeps the stored value.
	if err := repo.SetComboStrategy("my-combo", ComboStrategy{Strategy: "round-robin"}); err != nil {
		t.Fatalf("SetComboStrategy clear: %v", err)
	}
	s, err = repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	cs = s.ComboStrategies["my-combo"]
	if cs.Strategy != "round-robin" || cs.ContextWindowMode != ComboWindowModeMax || cs.ContextWindow != 1000000 {
		t.Errorf("unexpected combo strategy after partial overwrite: %+v", cs)
	}
}

// ComboStrategy parsing accepts valid modes and rejects anything else.
func TestComboStrategies_WindowModeParsing(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)
	if err := repo.UpdateSettingsRaw(map[string]any{
		"comboStrategies": map[string]any{
			"valid-max":      map[string]any{"contextWindowMode": "max", "contextWindow": 1000000},
			"valid-min":      map[string]any{"contextWindowMode": "min"},
			"valid-custom":   map[string]any{"contextWindowMode": "custom", "contextWindow": 2000000},
			"invalid-mode":   map[string]any{"contextWindowMode": "bogus", "contextWindow": 1000000},
			"invalid-window": map[string]any{"contextWindowMode": "custom", "contextWindow": -5},
		},
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw failed: %v", err)
	}

	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}

	if s.ComboStrategies["valid-max"].ContextWindowMode != ComboWindowModeMax ||
		s.ComboStrategies["valid-max"].ContextWindow != 1000000 {
		t.Errorf("valid-max = %+v", s.ComboStrategies["valid-max"])
	}
	if s.ComboStrategies["valid-min"].ContextWindowMode != ComboWindowModeMin {
		t.Errorf("valid-min = %+v", s.ComboStrategies["valid-min"])
	}
	if s.ComboStrategies["valid-custom"].ContextWindowMode != ComboWindowModeCustom ||
		s.ComboStrategies["valid-custom"].ContextWindow != 2000000 {
		t.Errorf("valid-custom = %+v", s.ComboStrategies["valid-custom"])
	}
	// Bogus mode is dropped; the window is stored but inert (it only applies
	// when mode is custom).
	if s.ComboStrategies["invalid-mode"].ContextWindowMode != "" ||
		s.ComboStrategies["invalid-mode"].ContextWindow != 1000000 {
		t.Errorf("invalid-mode = %+v", s.ComboStrategies["invalid-mode"])
	}
	// Negative window is dropped.
	if s.ComboStrategies["invalid-window"].ContextWindow != 0 {
		t.Errorf("invalid-window = %+v", s.ComboStrategies["invalid-window"])
	}
}

func TestSettings_ADHD(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := NewRepo(database)

	// DefaultSettings verification
	defaults := DefaultSettings()
	if defaults.ADHDEnabled {
		t.Errorf("expected default ADHDEnabled=false, got true")
	}
	if defaults.ADHDLevel != "full" {
		t.Errorf("expected default ADHDLevel='full', got %q", defaults.ADHDLevel)
	}

	// UpdateSettingsRaw with adhdEnabled and adhdLevel
	if err := repo.UpdateSettingsRaw(map[string]any{
		"adhdEnabled": true,
		"adhdLevel":   "lite",
	}); err != nil {
		t.Fatalf("UpdateSettingsRaw failed: %v", err)
	}

	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if !settings.ADHDEnabled {
		t.Errorf("expected ADHDEnabled=true, got false")
	}
	if settings.ADHDLevel != "lite" {
		t.Errorf("expected ADHDLevel='lite', got %q", settings.ADHDLevel)
	}
}

func TestGetSettings_ObservabilityAndRetention(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}

	settingsJSON := `{
		"enableObservability": true,
		"observabilityMode": "errors_only",
		"retentionDays": 14,
		"maxRequestRecords": 2500
	}`
	if _, err := database.Exec(`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, settingsJSON); err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}

	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if !s.EnableObservability {
		t.Errorf("EnableObservability = false, want true")
	}
	if s.ObservabilityMode != "errors_only" {
		t.Errorf("ObservabilityMode = %q, want 'errors_only'", s.ObservabilityMode)
	}
	if s.RetentionDays != 14 {
		t.Errorf("RetentionDays = %d, want 14", s.RetentionDays)
	}
	if s.MaxRequestRecords != 2500 {
		t.Errorf("MaxRequestRecords = %d, want 2500", s.MaxRequestRecords)
	}
}

// newSettingsRepoForBudgetTest inserts one settings document and returns the
// repo to read it back, for the parser-bound tests.
func newSettingsRepoForBudgetTest(t *testing.T, settingsJSON string) *Repo {
	t.Helper()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(`INSERT INTO settings (id, data) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data`, settingsJSON); err != nil {
		t.Fatalf("insert settings: %v", err)
	}
	return NewRepo(database)
}

// TestParseSettings_CompactAndPromptCacheFlags pins the two new saver
// switches: each parses on its own, and neither implies the other.
func TestParseSettings_CompactAndPromptCacheFlags(t *testing.T) {
	for _, tc := range []struct {
		raw          string
		wantCompact  bool
		wantPrompt   bool
		wantSemantic bool
	}{
		{`{}`, false, false, false},
		{`{"compactEnabled":true}`, true, false, false},
		{`{"promptCacheEnabled":true}`, false, true, false},
		{`{"compactEnabled":true,"promptCacheEnabled":true}`, true, true, false},
		{`{"compactEnabled":"yes"}`, false, false, false},
		{`{"semanticCacheEnabled":true}`, false, false, true},
	} {
		s, ok := parseSettings(tc.raw)
		if !ok {
			t.Fatalf("parse failed for %s", tc.raw)
		}
		if s.CompactEnabled != tc.wantCompact {
			t.Errorf("%s: CompactEnabled = %v, want %v", tc.raw, s.CompactEnabled, tc.wantCompact)
		}
		if s.PromptCacheEnabled != tc.wantPrompt {
			t.Errorf("%s: PromptCacheEnabled = %v, want %v", tc.raw, s.PromptCacheEnabled, tc.wantPrompt)
		}
		if s.SemanticCacheEnabled != tc.wantSemantic {
			t.Errorf("%s: SemanticCacheEnabled = %v, want %v", tc.raw, s.SemanticCacheEnabled, tc.wantSemantic)
		}
	}
}

// TestDefaultSettings_NewSaversStartOff pins the default: both the compaction
// stage and the exact-match cache ship disabled, like every other lossy or
// response-caching saver before it.
func TestDefaultSettings_NewSaversStartOff(t *testing.T) {
	s := DefaultSettings()
	if s.CompactEnabled {
		t.Error("CompactEnabled must default to false")
	}
	if s.PromptCacheEnabled {
		t.Error("PromptCacheEnabled must default to false")
	}
}

// TestBudgetCallsCappedAtParse pins that a ceiling above the accepted maximum is
// refused rather than stored as a wrapped negative.
//
// A JSON number arrives as float64, so an unvalidated value past the int range
// converts to a negative int — and the gate reads a non-positive ceiling as
// "unlimited" (internal/handlers/chat combo_budget.go), so a budget that asked
// for a cap would silently disarm itself. The window already had this bound;
// the ceiling did not.
func TestBudgetCallsCappedAtParse(t *testing.T) {
	settingsJSON := `{
		"comboStrategies": {
			"within-cap":   {"budgetCalls": 1000000},
			"above-cap":    {"budgetCalls": 1000001},
			"wrapped":      {"budgetCalls": 9223372036854775808},
			"fractional":   {"budgetCalls": 10.5},
			"zero":         {"budgetCalls": 0},
			"negative":     {"budgetCalls": -5}
		}
	}`
	repo := newSettingsRepoForBudgetTest(t, settingsJSON)
	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	cases := []struct {
		combo string
		want  int
	}{
		{"within-cap", 1000000},
		// Above the cap: dropped, which leaves the gate off rather than
		// storing a ceiling the operator did not ask for.
		{"above-cap", 0},
		// Past the int64 range: dropped. Storing it would have made the gate
		// read "unlimited" for a combo the operator capped.
		{"wrapped", 0},
		{"fractional", 0},
		{"zero", 0},
		{"negative", 0},
	}
	for _, tc := range cases {
		got := s.ComboStrategies[tc.combo].BudgetCalls
		if got != tc.want {
			t.Errorf("combo %q BudgetCalls = %d, want %d", tc.combo, got, tc.want)
		}
		if got < 0 {
			t.Errorf("combo %q stored a negative ceiling %d — the gate reads that as unlimited", tc.combo, got)
		}
	}
}

func TestSettings_HeadroomAutostart(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	settingsJSON := `{
		"headroomEnabled": true,
		"headroomAutostart": true,
		"headroomUrl": "http://localhost:8787"
	}`
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create settings table: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO settings (id, data) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET data = excluded.data`, settingsJSON); err != nil {
		t.Fatalf("failed to insert settings: %v", err)
	}
	s, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if !s.HeadroomAutostart {
		t.Errorf("expected HeadroomAutostart to be true, got %v", s.HeadroomAutostart)
	}
}

// TestParseSettings_ClaudeCacheTTL pins the operator knob: only the two known
// windows survive a parse, and a row that never set it reads as the default 5m.
func TestParseSettings_ClaudeCacheTTL(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{}`, ""},
		{`{"claudeCacheTtl":"1h"}`, "1h"},
		{`{"claudeCacheTtl":"5m"}`, "5m"},
		{`{"claudeCacheTtl":"bogus"}`, ""},
		{`{"claudeCacheTtl":42}`, ""},
	} {
		s, ok := parseSettings(tc.raw)
		if !ok {
			t.Fatalf("parse failed for %s", tc.raw)
		}
		if s.ClaudeCacheTTL != tc.want {
			t.Errorf("%s: ClaudeCacheTTL = %q, want %q", tc.raw, s.ClaudeCacheTTL, tc.want)
		}
	}
}
