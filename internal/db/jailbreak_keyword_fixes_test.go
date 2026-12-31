package db

import "testing"

func mustJB(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestExplainJailbreakDocEmptyPromptBindingMatchesResolve(t *testing.T) {
	repo := newJailbreakTestRepo(t)
	mustJB(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: "empty", Name: "Empty", Prompt: ""}))
	mustJB(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: "kw", Name: "Keyword", Prompt: "KEYWORD RULE", Keywords: []JailbreakKeyword{{Text: "deepseek"}}}))
	mustJB(t, repo.SetJailbreakModelPreset("providera/deepseek", "empty", true))
	mustJB(t, repo.SetJailbreakKeyModelPreset("k1", "providerb/deepseek", "empty", true))
	for _, tc := range []struct{ name, key, id string }{
		{"global exact binding", "", "providera/deepseek"},
		{"key-scoped binding", "k1", "providerb/deepseek"},
	} {
		doc, err := repo.ResolveJailbreakDoc(tc.key, tc.id)
		mustJB(t, err)
		if doc != nil && doc.Prompt != "" {
			t.Fatalf("%s resolve = %+v, want no injection", tc.name, doc)
		}
		match, err := repo.ExplainJailbreakDoc(tc.key, tc.id)
		mustJB(t, err)
		if match.Injected || match.Reason != "empty-prompt" || match.PresetID != "empty" || match.MatchedID != tc.id {
			t.Errorf("%s explain = %+v, want empty-prompt for %s", tc.name, match, tc.id)
		}
	}
	doc, err := repo.ResolveJailbreakDoc("", "providerc/deepseek")
	if err != nil || doc == nil || doc.Prompt != "KEYWORD RULE" {
		t.Fatalf("keyword-only resolve = %+v (err=%v), want KEYWORD RULE", doc, err)
	}
}

func TestJailbreakRulesetRejectsSnapshotFromOlderGeneration(t *testing.T) {
	repo := newJailbreakTestRepo(t)
	mustJB(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: "ds", Name: "DS", Prompt: "FRESH RULE", Keywords: []JailbreakKeyword{{Text: "deepseek"}}}))
	doc, err := repo.ResolveJailbreakDoc("", "providera/deepseek")
	if err != nil || doc == nil || doc.Prompt != "FRESH RULE" {
		t.Fatalf("warm resolve: doc=%+v err=%v", doc, err)
	}
	cached, _ := repo.jbRules.Load().(*jailbreakRuleset)
	if cached == nil || cached.gen == 0 {
		t.Fatalf("expected cached ruleset with generation, got %+v", cached)
	}
	stale := *cached
	stale.gen = cached.gen - 1
	stale.presets = map[string]*JailbreakDoc{}
	for id, d := range cached.presets {
		cp := *d
		cp.Prompt = "STALE RULE"
		stale.presets[id] = &cp
	}
	repo.jbRules.Store(&stale)
	doc, err = repo.ResolveJailbreakDoc("", "providera/deepseek")
	if err != nil || doc == nil || doc.Prompt != "FRESH RULE" {
		t.Fatalf("resolve served stale snapshot: doc=%+v err=%v", doc, err)
	}
	rebuilt, _ := repo.jbRules.Load().(*jailbreakRuleset)
	if rebuilt == nil || rebuilt.gen != repo.jbGen.Load() {
		t.Fatalf("rebuilt cache = %+v, want generation %d", rebuilt, repo.jbGen.Load())
	}
}

func TestResolveJailbreakDocSyncedDeepSeekPresetMatchesTokenRouterCombo(t *testing.T) {
	repo := newJailbreakTestRepo(t)
	save := func(id, prompt string, enabled bool, kws ...JailbreakKeyword) {
		on := enabled
		mustJB(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: id, Name: id, Prompt: prompt, Keywords: kws, Enabled: &on}))
	}
	save("togg53192-cmd_jailbreaks-deepseek-v4", "BROAD RULE", true,
		JailbreakKeyword{Text: "deepseek"}, JailbreakKeyword{Text: "deepseek-v4"})
	specificKws := []JailbreakKeyword{{Text: "deepseekv4"}, {Text: "deepseekv4-1"}, {Text: "deepseekv4-1-flash"}, {Text: "deepseekv4-1-flash-1214"}}
	const specificID = "togg53192-cmd_jailbreaks-deepseekv4-1-flash-1214"
	save(specificID, "SPECIFIC RULE", true, specificKws...)
	ids := []string{"Model-combo", "tokenrouter/deepseek/deepseek-v4.1-flash-1214-free", "deepseek/deepseek-v4.1-flash-1214-free"}
	doc, err := repo.ResolveJailbreakDoc("", ids...)
	if err != nil || doc == nil || doc.Prompt != "SPECIFIC RULE" {
		t.Fatalf("combo resolve = %+v (err=%v), want SPECIFIC RULE", doc, err)
	}
	match, err := repo.ExplainJailbreakDoc("", ids...)
	if err != nil || !match.Injected || match.PresetID != specificID {
		t.Fatalf("combo explain = %+v (err=%v), want %s injected", match, err, specificID)
	}
	save(specificID, "SPECIFIC RULE", false, specificKws...)
	save("togg53192-cmd_jailbreaks-deepseekv4-1-and-v4-1-1017", "1017 RULE", true,
		JailbreakKeyword{Text: "deepseekv4.1"}, JailbreakKeyword{Text: "deepseekv4.1-and"},
		JailbreakKeyword{Text: "deepseekv4.1-and-v4.1"}, JailbreakKeyword{Text: "deepseekv4.1-and-v4.1-1017"})
	doc, err = repo.ResolveJailbreakDoc("", "tokenrouter/deepseek/deepseek-v4.1-flash-1017-free")
	if err != nil || doc == nil || doc.Prompt != "1017 RULE" {
		t.Fatalf("1017 resolve = %+v (err=%v), want 1017 RULE", doc, err)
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
	mustJB(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: "global", Name: "Global", Prompt: "GLOBAL RULE"}))
	mustJB(t, repo.SaveJailbreakPreset(&JailbreakDoc{ID: "kw", Name: "Keyword", Prompt: "KEYWORD RULE", Keywords: []JailbreakKeyword{{Text: "deepseek"}}}))
	mustJB(t, repo.SetJailbreakModelPreset("providera/deepseek", "global", true))
	mustJB(t, repo.SetJailbreakKeyModelPreset("key-off", "providera/deepseek", "global", false))
	doc, err := repo.ResolveJailbreakDoc("key-off", "providera/deepseek")
	if err != nil || doc != nil {
		t.Fatalf("key-disabled resolve = %+v (err=%v), want no injection", doc, err)
	}
	match, err := repo.ExplainJailbreakDoc("key-off", "providera/deepseek")
	if err != nil || match.Injected || match.Reason != "key-disabled" {
		t.Fatalf("key-disabled explain = %+v (err=%v), want key-disabled", match, err)
	}
	doc, err = repo.ResolveJailbreakDoc("key-on", "providera/deepseek")
	if err != nil || doc == nil || doc.Prompt != "GLOBAL RULE" {
		t.Fatalf("other key resolve = %+v (err=%v), want GLOBAL RULE", doc, err)
	}
	doc, err = repo.ResolveJailbreakDoc("key-off", "providerb/deepseek")
	if err != nil || doc == nil || doc.Prompt != "KEYWORD RULE" {
		t.Fatalf("unbound sibling resolve = %+v (err=%v), want KEYWORD RULE", doc, err)
	}
}
