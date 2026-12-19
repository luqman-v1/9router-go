package smart

import (
	"testing"
)

// Auto-picked order (issue #2678): when the caller carries synced
// model-intelligence scores on the candidates, a rule's matched members
// rank by score (higher first) instead of alphabetically; unscored members
// follow in the alphabetical order the empty-table behavior kept.

func ruleOne() Rule {
	return Rule{ID: "r1", Pattern: "*", Mode: ModeGlob, Effect: EffectInclude, Enabled: true}
}

func TestReconcileAutoPickedOrderRanksByScore(t *testing.T) {
	candidates := []Candidate{
		{ID: "p/alpha", Bare: "alpha", Kind: KindLLM, Addable: true, Live: true, Score: 0.5, Scored: true},
		{ID: "p/bravo", Bare: "bravo", Kind: KindLLM, Addable: true, Live: true, Score: 0.9, Scored: true},
		{ID: "p/charlie", Bare: "charlie", Kind: KindLLM, Addable: true, Live: true, Score: 0.7, Scored: true},
	}
	models, _, _, err := Reconcile(nil, []Rule{ruleOne()}, candidates)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	want := []string{"p/bravo", "p/charlie", "p/alpha"}
	for i := range want {
		if models[i] != want[i] {
			t.Fatalf("members = %v, want score order %v", models, want)
		}
	}
}

func TestReconcileAutoPickedOrderUnscoredFollowScored(t *testing.T) {
	candidates := []Candidate{
		{ID: "p/unmeasured", Bare: "unmeasured", Kind: KindLLM, Addable: true, Live: true},
		{ID: "p/alpha", Bare: "alpha", Kind: KindLLM, Addable: true, Live: true, Score: 0.5, Scored: true},
		{ID: "p/zulu", Bare: "zulu", Kind: KindLLM, Addable: true, Live: true, Score: 0.4, Scored: true},
	}
	models, _, _, err := Reconcile(nil, []Rule{ruleOne()}, candidates)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// Scored members lead by score; the unscored one follows, alphabetically
	// behind them — a low score never hides behind "unscored ranks as zero".
	want := []string{"p/alpha", "p/zulu", "p/unmeasured"}
	for i := range want {
		if models[i] != want[i] {
			t.Fatalf("members = %v, want %v", models, want)
		}
	}
}

func TestReconcileAutoPickedOrderNoScoresStaysAlphabetical(t *testing.T) {
	candidates := []Candidate{
		{ID: "p/charlie", Bare: "charlie", Kind: KindLLM, Addable: true, Live: true},
		{ID: "p/alpha", Bare: "alpha", Kind: KindLLM, Addable: true, Live: true},
		{ID: "p/bravo", Bare: "bravo", Kind: KindLLM, Addable: true, Live: true},
	}
	models, _, _, err := Reconcile(nil, []Rule{ruleOne()}, candidates)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// No candidate carries a score: the pre-intelligence alphabetical
	// order, byte for byte.
	want := []string{"p/alpha", "p/bravo", "p/charlie"}
	for i := range want {
		if models[i] != want[i] {
			t.Fatalf("members = %v, want the alphabetical %v", models, want)
		}
	}
}

func TestReconcileCapPrefersHigherScores(t *testing.T) {
	rule := ruleOne()
	rule.MaxMembers = 2
	candidates := []Candidate{
		{ID: "p/low", Bare: "low", Kind: KindLLM, Addable: true, Live: true, Score: 0.3, Scored: true},
		{ID: "p/high", Bare: "high", Kind: KindLLM, Addable: true, Live: true, Score: 0.9, Scored: true},
		{ID: "p/mid", Bare: "mid", Kind: KindLLM, Addable: true, Live: true, Score: 0.6, Scored: true},
	}
	models, _, _, err := Reconcile(nil, []Rule{rule}, candidates)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// The cap keeps the head of the score order: the weakest member is the
	// one that drops, not whichever sorted first alphabetically.
	if len(models) != 2 || models[0] != "p/high" || models[1] != "p/mid" {
		t.Fatalf("members = %v, want the two best-scored under the cap", models)
	}
}

func TestPreviewAutoPickedOrderMatchesReconcile(t *testing.T) {
	candidates := []Candidate{
		{ID: "p/alpha", Bare: "alpha", Kind: KindLLM, Addable: true, Live: true, Score: 0.5, Scored: true},
		{ID: "p/bravo", Bare: "bravo", Kind: KindLLM, Addable: true, Live: true, Score: 0.9, Scored: true},
	}
	result, err := Preview(nil, []Rule{ruleOne()}, candidates)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(result.Models) != 2 || result.Models[0] != "p/bravo" {
		t.Fatalf("preview models = %v, want the score order the reconcile writes", result.Models)
	}
}
