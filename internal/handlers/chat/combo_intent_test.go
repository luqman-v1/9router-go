package chat

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestParseIntentLabelReadsWhatTheClassifierSaid covers both answer shapes a
// classifier uses, and refuses anything outside the vocabulary.
func TestParseIntentLabelReadsWhatTheClassifierSaid(t *testing.T) {
	vocab := []string{"cheap", "standard", "strong"}
	tests := []struct {
		name  string
		reply string
		want  string
		ok    bool
	}{
		{"a bare label", "strong", "strong", true},
		{"a label in prose", "This is a quick question, so route it cheap.", "cheap", true},
		{"a JSON answer", `{"label":"standard"}`, "standard", true},
		{"a word outside the vocabulary", `{"label":"warp-speed"}`, "", false},
		{"an empty reply", ``, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseIntentLabel([]byte(tt.reply), vocab)
			if ok != tt.ok || got != tt.want {
				t.Errorf("parseIntentLabel(%q) = (%q,%v), want (%q,%v)", tt.reply, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestNarrowMembersByIntentKeepsAnUnlabelledMember pins that a member which
// declares no labels serves every label, so narrowing never removes a candidate
// the combo relied on.
func TestNarrowMembersByIntentKeepsAnUnlabelledMember(t *testing.T) {
	members := []string{"a/strong", "b/cheap", "c/unlabelled"}
	labels := map[string][]string{
		"a/strong": {"strong"},
		"b/cheap":  {"cheap"},
	}
	got, changed := narrowMembersByIntent(members, labels, "cheap")
	if !changed {
		t.Fatal("narrowing to cheap changed nothing")
	}
	for _, want := range []string{"b/cheap", "c/unlabelled"} {
		if !contains(got, want) {
			t.Errorf("narrowing to cheap dropped %q: %v", want, got)
		}
	}
	if contains(got, "a/strong") {
		t.Errorf("narrowing to cheap kept the strong-only member: %v", got)
	}
}

// TestNarrowMembersByIntentFailsOpen pins the rule the issue is named for: a
// label no member serves returns the whole combo rather than failing the turn.
func TestNarrowMembersByIntentFailsOpen(t *testing.T) {
	members := []string{"a/strong", "b/cheap"}
	labels := map[string][]string{"a/strong": {"strong"}, "b/cheap": {"cheap"}}

	got, changed := narrowMembersByIntent(members, labels, "warp-speed")
	if changed {
		t.Error("an unserved label reported a change")
	}
	if len(got) != len(members) {
		t.Fatalf("an unserved label narrowed %v to %v, want the whole combo", members, got)
	}

	// No labels declared at all is the same verdict.
	if got, changed := narrowMembersByIntent(members, nil, "strong"); changed || len(got) != len(members) {
		t.Errorf("no declarations gave (%v,%v), want the whole combo and no change", got, changed)
	}
}

// TestNarrowMembersByIntentLeavesASingleMemberAlone pins that a one-member combo
// is not narrowed, because there is nothing to narrow to and the turn must not
// fail over routing.
func TestNarrowMembersByIntentLeavesASingleMemberAlone(t *testing.T) {
	got, changed := narrowMembersByIntent([]string{"a/strong"}, map[string][]string{"a/strong": {"cheap"}}, "cheap")
	if changed || len(got) != 1 || got[0] != "a/strong" {
		t.Errorf("a one-member combo became (%v,%v), want (a/strong,false)", got, changed)
	}
}

// TestLabelsFromMembersJSONReadsWhatTheComboCarries pins the shape an operator
// edits, and that a member absent from it declares nothing.
func TestLabelsFromMembersJSONReadsWhatTheComboCarries(t *testing.T) {
	got, err := labelsFromMembersJSON(`{"openai/gpt-4o":["strong"],"deepseek/v3":["cheap","standard"]}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got["deepseek/v3"]) != 2 {
		t.Errorf("deepseek/v3 labels = %v, want two", got["deepseek/v3"])
	}
	if _, ok := got["absent/model"]; ok {
		t.Error("a member absent from the JSON declared labels")
	}
	if got, err := labelsFromMembersJSON(""); err != nil || got != nil {
		t.Errorf("an empty blob gave (%v,%v), want (nil,nil)", got, err)
	}
	if _, err := labelsFromMembersJSON("not json"); err == nil {
		t.Error("an unparseable blob was accepted")
	}
}

// TestIntentBodyForClassifierCarriesTheVocabulary pins that the classifier is
// shown the labels it may answer with, so it cannot route outside them.
func TestIntentBodyForClassifierCarriesTheVocabulary(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	got, err := intentBodyForClassifier(body, []string{"cheap", "strong"})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, want := range []string{`"messages"`, `"vocabulary"`, `"cheap"`, `"strong"`} {
		if !strings.Contains(string(got), want) {
			t.Errorf("classifier body %s lacks %q", got, want)
		}
	}
	if _, err := intentBodyForClassifier([]byte("not json"), nil); err == nil {
		t.Error("an unreadable body was accepted")
	}
}

// TestIntentVocabularySplitsAndTrims pins the operator-facing format.
func TestIntentVocabularySplitsAndTrims(t *testing.T) {
	got := intentVocabulary(" cheap , strong ,, standard ")
	if len(got) != 3 || got[0] != "cheap" || got[2] != "standard" {
		t.Errorf("vocabulary = %v, want [cheap strong standard]", got)
	}
	if intentVocabulary("") != nil || intentVocabulary(" , ") != nil {
		t.Error("an empty vocabulary produced entries")
	}
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}

// TestApplyIntentRoutingDegradesEveryWayItCan pins the ways this feature declines
// to act, and that each one is today's routing rather than an error: no classifier
// wired, an unconfigured combo, a classifier that fails, and a classifier that
// answers outside the vocabulary.
func TestApplyIntentRoutingDegradesEveryWayItCan(t *testing.T) {
	h := &ChatHandler{}
	members := []string{"a/strong", "b/cheap"}
	wantUntouched := func(t *testing.T, got []string, label string, changed bool, why string) {
		t.Helper()
		if changed || len(got) != len(members) || label != "" {
			t.Errorf("%s: got (%v,%q,%v), want the whole combo untouched", why, got, label, changed)
		}
	}

	got, label, changed := h.applyIntentRouting(context.Background(), "c", members, nil)
	wantUntouched(t, got, label, changed, "no classifier wired")

	prev := intentClassifier
	defer func() { intentClassifier = prev }()
	intentClassifier = func(body []byte, vocabulary []string) ([]byte, error) {
		return []byte("strong"), nil
	}
	got, label, changed = h.applyIntentRouting(context.Background(), "c", members, nil)
	wantUntouched(t, got, label, changed, "an unconfigured combo")

	intentClassifier = func(body []byte, vocabulary []string) ([]byte, error) {
		return nil, errors.New("classifier unavailable")
	}
	got, label, changed = h.applyIntentRouting(context.Background(), "c", members, nil)
	wantUntouched(t, got, label, changed, "a failing classifier")

	intentClassifier = func(body []byte, vocabulary []string) ([]byte, error) {
		return []byte("warp-speed"), nil
	}
	got, label, changed = h.applyIntentRouting(context.Background(), "c", members, nil)
	wantUntouched(t, got, label, changed, "an invented word")
}
