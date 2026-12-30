package db

import "testing"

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

func TestJailbreakWordMatchIgnoresPunctuationAndVersionSpelling(t *testing.T) {
	for _, tc := range []struct {
		id, kw string
		want   bool
	}{
		{"tokenrouter/deepseek/deepseek-v4.1-flash-1214-free", "deepseekv4-1-flash-1214", true},
		{"tokenrouter/deepseek/deepseek-v4.1-flash-1017-free", "deepseekv4.1", true},
		{"providerx/DeepSeek-4-Pro", "deepseek-4", true},
		{"deepseekia", "deepseek", false},
		{"providerx/deepseek-4-pro", "deepseek-pro", false},
		{"providerx/deepseekx4-pro", "deepseek-4", false},
	} {
		if got := jailbreakWordMatch(tc.id, tc.kw); got != tc.want {
			t.Errorf("jailbreakWordMatch(%q, %q) = %v, want %v", tc.id, tc.kw, got, tc.want)
		}
	}
}

func TestResolveJailbreakDocKeyDisabledBlocksGlobalAndKeyword(t *testing.T) {
	repo := newJailbreakTestRepo(t)
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "global", Name: "Global", Prompt: "GLOBAL RULE"}); err != nil {
		t.Fatalf("save global preset: %v", err)
	}
	if err := repo.SaveJailbreakPreset(&JailbreakDoc{
		ID: "kw", Name: "Keyword", Prompt: "KEYWORD RULE",
		Keywords: []JailbreakKeyword{{Text: "deepseek"}},
	}); err != nil {
		t.Fatalf("save keyword preset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("providera/deepseek", "global", true); err != nil {
		t.Fatalf("bind global model: %v", err)
	}
	if err := repo.SetJailbreakKeyModelPreset("key-off", "providera/deepseek", "global", false); err != nil {
		t.Fatalf("disable key model: %v", err)
	}

	doc, err := repo.ResolveJailbreakDoc("key-off", "providera/deepseek")
	if err != nil {
		t.Fatalf("resolve key-disabled: %v", err)
	}
	if doc != nil {
		t.Fatalf("key-disabled resolve = %+v, want no injection", doc)
	}
	match, err := repo.ExplainJailbreakDoc("key-off", "providera/deepseek")
	if err != nil {
		t.Fatalf("explain key-disabled: %v", err)
	}
	if match.Injected || match.Reason != "key-disabled" {
		t.Fatalf("explain key-disabled = %+v, want key-disabled with no injection", match)
	}

	// Other keys still follow the global and keyword rules.
	doc, err = repo.ResolveJailbreakDoc("key-on", "providera/deepseek")
	if err != nil || doc == nil || doc.Prompt != "GLOBAL RULE" {
		t.Fatalf("other key resolve = %+v, err=%v; want GLOBAL RULE", doc, err)
	}
	doc, err = repo.ResolveJailbreakDoc("key-off", "providerb/deepseek")
	if err != nil || doc == nil || doc.Prompt != "KEYWORD RULE" {
		t.Fatalf("unbound sibling resolve = %+v, err=%v; want KEYWORD RULE", doc, err)
	}
}
