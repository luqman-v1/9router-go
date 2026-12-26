package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Resolve and Explain must agree on an exact binding whose preset has no
// prompt: the binding is an authoritative "inject nothing" answer for both, so
// Explain must not claim an injection and must not fall through to a keyword.
func TestExplainJailbreakDocEmptyPromptBindingMatchesResolve(t *testing.T) {
	repo := newJailbreakTestRepo(t)
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "empty", Name: "Empty", Prompt: ""}); err != nil {
		t.Fatalf("save empty preset: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{
		ID: "kw", Name: "Keyword", Prompt: "KEYWORD RULE",
		Keywords: []JailbreakKeyword{{Text: "deepseek"}},
	}); err != nil {
		t.Fatalf("save keyword preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("providera/deepseek", "empty", true); err != nil {
		t.Fatalf("bind model: %v", err)
	}
	if err := repo.SetJailbreakKeyModelPreset("k1", "providerb/deepseek", "empty", true); err != nil {
		t.Fatalf("bind keyed model: %v", err)
	}

	for _, tc := range []struct {
		name    string
		apiKey  string
		id      string
		matched string
		preset  string
	}{
		{"global exact binding", "", "providera/deepseek", "providera/deepseek", "empty"},
		{"key-scoped binding", "k1", "providerb/deepseek", "providerb/deepseek", "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := repo.ResolveJailbreakDoc(tc.apiKey, tc.id)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if doc != nil && doc.Prompt != "" {
				t.Fatalf("resolve returned %+v, want no injection", doc)
			}
			match, err := repo.ExplainJailbreakDoc(tc.apiKey, tc.id)
			if err != nil {
				t.Fatalf("explain: %v", err)
			}
			if match.Injected {
				t.Errorf("explain Injected = true, want false: %+v", match)
			}
			if match.Reason != "empty-prompt" {
				t.Errorf("explain Reason = %q, want empty-prompt", match.Reason)
			}
			if match.PresetID != tc.preset {
				t.Errorf("explain PresetID = %q, want %q", match.PresetID, tc.preset)
			}
			if match.MatchedID != tc.matched {
				t.Errorf("explain MatchedID = %q, want %q", match.MatchedID, tc.matched)
			}
		})
	}

	// Without the empty binding the keyword still resolves, proving the
	// binding is what suppresses injection rather than a missing rule.
	doc, err := repo.ResolveJailbreakDoc("", "providerc/deepseek")
	if err != nil {
		t.Fatalf("resolve keyword-only: %v", err)
	}
	if doc == nil || doc.Prompt != "KEYWORD RULE" {
		t.Fatalf("keyword-only resolve got %+v, want KEYWORD RULE", doc)
	}
}

// A snapshot stored with an older generation must be ignored on load, even if
// it raced an invalidation and landed in jbRules after the clear.
func TestJailbreakRulesetRejectsSnapshotFromOlderGeneration(t *testing.T) {
	repo := newJailbreakTestRepo(t)
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{
		ID: "ds", Name: "DS", Prompt: "FRESH RULE",
		Keywords: []JailbreakKeyword{{Text: "deepseek"}},
	}); err != nil {
		t.Fatalf("save preset: %v", err)
	}
	doc, err := repo.ResolveJailbreakDoc("", "providera/deepseek")
	if err != nil || doc == nil || doc.Prompt != "FRESH RULE" {
		t.Fatalf("warm resolve: doc=%+v err=%v", doc, err)
	}
	cached := repo.cachedJailbreakRuleset()
	if cached == nil || cached.gen == 0 {
		t.Fatalf("expected cached ruleset with non-zero generation, got %+v (jbGen=%d)", cached, repo.jbGen.Load())
	}
	stale := *cached
	stale.gen = cached.gen - 1
	stale.presets = make(map[string]*JailbreakDoc, len(cached.presets))
	for id, d := range cached.presets {
		cp := *d
		cp.Prompt = "STALE RULE"
		stale.presets[id] = &cp
	}
	repo.jbRules.Store(&stale)

	doc, err = repo.ResolveJailbreakDoc("", "providera/deepseek")
	if err != nil {
		t.Fatalf("resolve after stale snapshot: %v", err)
	}
	if doc == nil || doc.Prompt != "FRESH RULE" {
		t.Fatalf("resolve served stale snapshot: got %+v, want FRESH RULE", doc)
	}
	if cached := repo.cachedJailbreakRuleset(); cached == nil || cached.gen != repo.jbGen.Load() {
		t.Fatalf("rebuilt cache generation = %+v, want current %d", cached, repo.jbGen.Load())
	}
}

func TestJailbreakUsageBatchesFlushesAndMergesAcrossRepos(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	countRows := func() int {
		t.Helper()
		var n int
		if err := database.QueryRow(
			`SELECT COUNT(*) FROM kv WHERE scope = ? AND key LIKE ?`,
			jailbreakScope, jailbreakUsagePrefix+"%",
		).Scan(&n); err != nil {
			t.Fatalf("count usage rows: %v", err)
		}
		return n
	}

	if err := repo.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("record deepseek: %v", err)
	}
	if err := repo.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("record deepseek again: %v", err)
	}
	if err := repo.RecordJailbreakUsage("soul"); err != nil {
		t.Fatalf("record soul: %v", err)
	}
	if got := countRows(); got != 0 {
		t.Fatalf("pending usage was flushed immediately: %d rows", got)
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("read pending usage: %v", err)
	}
	if usage["deepseek"] != 2 || usage["soul"] != 1 {
		t.Fatalf("pending usage = %+v, want deepseek=2 soul=1", usage)
	}

	repo.FlushJailbreakUsage("deepseek")
	if got := countRows(); got != 1 {
		t.Fatalf("after flushing deepseek: %d rows, want 1", got)
	}
	usage, err = repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("usage after single flush: %v", err)
	}
	if usage["deepseek"] != 2 || usage["soul"] != 1 {
		t.Fatalf("usage after single flush = %+v, want deepseek=2 soul=1", usage)
	}

	// A record after the interval elapses flushes its own pending delta
	// automatically, resetting the count without double-writing it.
	repo.jbUsageMu.Lock()
	repo.jbUsage["soul"].lastFlush = time.Now().Add(-2 * jailbreakUsageFlushInterval)
	repo.jbUsageMu.Unlock()
	if err := repo.RecordJailbreakUsage("soul"); err != nil {
		t.Fatalf("record soul after interval: %v", err)
	}
	if got := countRows(); got != 2 {
		t.Fatalf("after auto flush: %d rows, want 2", got)
	}
	var raw string
	if err := database.QueryRow(
		`SELECT value FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakUsagePrefix+"soul",
	).Scan(&raw); err != nil {
		t.Fatalf("read stored soul usage: %v", err)
	}
	if raw != "2" {
		t.Fatalf("stored soul usage = %q, want 2", raw)
	}

	// Two Repo instances flushing the same preset must add in SQL, not
	// overwrite one another's totals.
	other := NewRepo(database)
	if err := other.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("other record 1: %v", err)
	}
	if err := other.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("other record 2: %v", err)
	}
	other.FlushAllJailbreakUsage()
	if err := database.QueryRow(
		`SELECT value FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakUsagePrefix+"deepseek",
	).Scan(&raw); err != nil {
		t.Fatalf("read stored deepseek usage: %v", err)
	}
	if raw != "4" {
		t.Fatalf("stored deepseek usage = %q, want 4 after additive flush", raw)
	}
	usage, err = repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("final usage: %v", err)
	}
	if usage["deepseek"] != 4 || usage["soul"] != 2 {
		t.Fatalf("final usage = %+v, want deepseek=4 soul=2", usage)
	}
}

func TestDeleteJailbreakPresetCleansManyBindingsInChunks(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "bulk", Name: "Bulk", Prompt: "BULK RULE"}); err != nil {
		t.Fatalf("save preset: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "keep", Name: "Keep", Prompt: "KEEP RULE"}); err != nil {
		t.Fatalf("save keep preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("bulk/model-0000", "bulk", true); err != nil {
		t.Fatalf("bind warm model: %v", err)
	}
	if doc, err := repo.ResolveJailbreakDoc("", "bulk/model-0000"); err != nil || doc == nil {
		t.Fatalf("warm resolve: doc=%+v err=%v", doc, err)
	}

	const extra = jailbreakDeleteChunkSize + 37 // forces more than one DELETE chunk
	tx, err := database.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	for i := 1; i <= extra; i++ {
		raw, _ := json.Marshal(JailbreakModelConfig{Enabled: true, PresetID: "bulk"})
		key := jailbreakModelPrefix + fmt.Sprintf("bulk/model-%04d", i)
		if _, err := tx.ExecContext(context.Background(),
			`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`,
			jailbreakScope, key, string(raw)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert binding %d: %v", i, err)
		}
	}
	if _, err := tx.ExecContext(context.Background(),
		`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`,
		jailbreakScope, jailbreakModelPrefix+"keep/model-1", `{"enabled":true,"presetId":"keep"}`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert keep binding: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed bindings: %v", err)
	}

	if err := repo.DeleteJailbreakPreset("bulk"); err != nil {
		t.Fatalf("delete preset: %v", err)
	}
	var remaining int
	if err := database.QueryRow(
		`SELECT COUNT(*) FROM kv WHERE scope = ? AND key LIKE ?`,
		jailbreakScope, jailbreakModelPrefix+"%",
	).Scan(&remaining); err != nil {
		t.Fatalf("count remaining bindings: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("remaining bindings = %d, want 1 (the keep binding)", remaining)
	}
	if doc, err := repo.GetJailbreakPreset("bulk"); err != nil || doc.Prompt != "" {
		t.Fatalf("deleted preset still readable: doc=%+v err=%v", doc, err)
	}
	if doc, err := repo.ResolveJailbreakDoc("", "bulk/model-0000"); err != nil || doc != nil {
		t.Fatalf("deleted binding still resolves: doc=%+v err=%v", doc, err)
	}
	if doc, err := repo.ResolveJailbreakDoc("", "keep/model-1"); err != nil || doc == nil || doc.ID != "keep" {
		t.Fatalf("unrelated binding lost: doc=%+v err=%v", doc, err)
	}
}

func TestReorderJailbreakPresetsUpdatesDefaultPreset(t *testing.T) {
	t.Run("canonical default key", func(t *testing.T) {
		database, cleanup := setupTestDB(t)
		defer cleanup()
		repo := NewRepo(database)

		if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "default", Name: "Default", Prompt: "DEFAULT RULE"}); err != nil {
			t.Fatalf("save default: %v", err)
		}
		if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "coder", Name: "Coder", Prompt: "CODER RULE"}); err != nil {
			t.Fatalf("save coder: %v", err)
		}
		if err := repo.ReorderJailbreakPresets([]string{"default", "coder"}); err != nil {
			t.Fatalf("reorder: %v", err)
		}
		def, err := repo.GetJailbreakPreset("default")
		if err != nil {
			t.Fatalf("get default: %v", err)
		}
		if def.Order != 1 || def.Prompt != "DEFAULT RULE" {
			t.Fatalf("default after reorder = %+v, want order 1 and prompt preserved", def)
		}
		coder, err := repo.GetJailbreakPreset("coder")
		if err != nil {
			t.Fatalf("get coder: %v", err)
		}
		if coder.Order != 2 {
			t.Fatalf("coder order = %d, want 2", coder.Order)
		}
	})

	t.Run("legacy doc:default row", func(t *testing.T) {
		database, cleanup := setupTestDB(t)
		defer cleanup()
		repo := NewRepo(database)
		raw, _ := json.Marshal(JailbreakDoc{ID: "default", Name: "Default", Prompt: "LEGACY RULE"})
		if _, err := database.Exec(
			`INSERT INTO kv (scope, key, value) VALUES (?, ?, ?)`,
			jailbreakScope, jailbreakDocPrefix+"default", string(raw)); err != nil {
			t.Fatalf("insert legacy default: %v", err)
		}
		if err := repo.ReorderJailbreakPresets([]string{"default"}); err != nil {
			t.Fatalf("reorder legacy default: %v", err)
		}
		doc, found, err := repo.lookupJailbreakDocByKey(jailbreakDocPrefix + "default")
		if err != nil || !found {
			t.Fatalf("read legacy default: found=%v err=%v", found, err)
		}
		if doc.Order != 1 || doc.Prompt != "LEGACY RULE" {
			t.Fatalf("legacy default after reorder = %+v, want order 1 and prompt preserved", doc)
		}
	})
}

func TestListJailbreakModelConfigsPropagatesPresetQueryError(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)
	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	_, err := repo.ListJailbreakModelConfigs()
	if err == nil {
		t.Fatal("ListJailbreakModelConfigs swallowed a preset query error")
	}
	if !strings.Contains(err.Error(), "list jailbreak presets") {
		t.Fatalf("error = %v, want wrapped list jailbreak presets failure", err)
	}
}

// Synced DeepSeek preset names are derived from upstream file names such as
// "deepseekv4-1-flash-1214.md", while tokenrouter serves the same model as
// "deepseek/deepseek-v4.1-flash-1214-free". The punctuation in the derived
// keyword chain must not stop an enabled preset from matching the combo leg.
func TestResolveJailbreakDocSyncedDeepSeekPresetMatchesTokenRouterCombo(t *testing.T) {
	repo := newJailbreakTestRepo(t)
	on := true
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{
		ID: "togg53192-cmd_jailbreaks-deepseek-v4", Name: "deepseek v4", Prompt: "BROAD RULE",
		Keywords: []JailbreakKeyword{{Text: "deepseek"}, {Text: "deepseek-v4"}},
		Enabled:  &on,
	}); err != nil {
		t.Fatalf("save broad preset: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{
		ID: "togg53192-cmd_jailbreaks-deepseekv4-1-flash-1214", Name: "deepseekv4-1-flash-1214", Prompt: "SPECIFIC RULE",
		Keywords: []JailbreakKeyword{
			{Text: "deepseekv4"},
			{Text: "deepseekv4-1"},
			{Text: "deepseekv4-1-flash"},
			{Text: "deepseekv4-1-flash-1214"},
		},
		Enabled: &on,
	}); err != nil {
		t.Fatalf("save specific preset: %v", err)
	}

	ids := []string{
		"Model-combo",
		"tokenrouter/deepseek/deepseek-v4.1-flash-1214-free",
		"deepseek/deepseek-v4.1-flash-1214-free",
	}
	doc, err := repo.ResolveJailbreakDoc("", ids...)
	if err != nil {
		t.Fatalf("resolve combo legs: %v", err)
	}
	if doc == nil || doc.Prompt != "SPECIFIC RULE" {
		t.Fatalf("resolved = %+v, want the specific DeepSeek preset", doc)
	}
	match, err := repo.ExplainJailbreakDoc("", ids...)
	if err != nil {
		t.Fatalf("explain combo legs: %v", err)
	}
	if !match.Injected || match.PresetID != "togg53192-cmd_jailbreaks-deepseekv4-1-flash-1214" {
		t.Fatalf("explain = %+v, want specific preset injected", match)
	}

	// The sibling upstream spelling with a dot in the keychain also matches
	// only through the punctuation-insensitive rule. Disable the 1214 preset
	// first: its longer keyword would otherwise win the specificity tie.
	off := false
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{
		ID: "togg53192-cmd_jailbreaks-deepseekv4-1-flash-1214", Name: "deepseekv4-1-flash-1214", Prompt: "SPECIFIC RULE",
		Keywords: []JailbreakKeyword{
			{Text: "deepseekv4"},
			{Text: "deepseekv4-1"},
			{Text: "deepseekv4-1-flash"},
			{Text: "deepseekv4-1-flash-1214"},
		},
		Enabled: &off,
	}); err != nil {
		t.Fatalf("disable 1214 preset: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{
		ID: "togg53192-cmd_jailbreaks-deepseekv4-1-and-v4-1-1017", Name: "deepseekv4.1 and v4.1-1017", Prompt: "1017 RULE",
		Keywords: []JailbreakKeyword{
			{Text: "deepseekv4.1"},
			{Text: "deepseekv4.1-and"},
			{Text: "deepseekv4.1-and-v4.1"},
			{Text: "deepseekv4.1-and-v4.1-1017"},
		},
		Enabled: &on,
	}); err != nil {
		t.Fatalf("save 1017 preset: %v", err)
	}
	doc, err = repo.ResolveJailbreakDoc("", "tokenrouter/deepseek/deepseek-v4.1-flash-1017-free")
	if err != nil {
		t.Fatalf("resolve 1017 leg: %v", err)
	}
	if doc == nil || doc.Prompt != "1017 RULE" {
		t.Fatalf("1017 resolve = %+v, want the 1017 preset", doc)
	}
}
