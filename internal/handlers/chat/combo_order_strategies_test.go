package chat

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// heads schedules a strategy n times and returns the member that led each
// order — the one the combo loop tries first.
func heads(h *ChatHandler, strategy string, models []string, comboName string, n int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, h.ApplyComboStrategy(context.Background(), strategy, models, comboName, 1)[0])
	}
	return out
}

func TestComboOrderStrategies_LkgpKeepsLastHeadFirst(t *testing.T) {
	h := NewChatHandler(nil)
	models := []string{"p/a", "p/b", "p/c"}

	// First order: no last-known-good yet, stored order stands.
	first := h.ApplyComboStrategy(context.Background(), "lkgp", models, "lkgp-combo", 1)
	if !slices.Equal(first, models) {
		t.Fatalf("first order: got %v, want %v", first, models)
	}

	// p/a led; reorder the stored chain and it must still lead, with the rest
	// keeping their new stored order.
	shuffled := []string{"p/b", "p/c", "p/a"}
	got := h.ApplyComboStrategy(context.Background(), "lkgp", shuffled, "lkgp-combo", 1)
	want := []string{"p/a", "p/b", "p/c"}
	if !slices.Equal(got, want) {
		t.Fatalf("lkgp order: got %v, want %v", got, want)
	}

	// A member the combo no longer holds cannot lead.
	got = h.ApplyComboStrategy(context.Background(), "lkgp", []string{"p/x", "p/y"}, "lkgp-combo", 1)
	if got[0] != "p/x" {
		t.Fatalf("lkgp after membership change: got %v, want p/x first", got)
	}

	// A different combo keeps its own last-known-good.
	other := h.ApplyComboStrategy(context.Background(), "lkgp", []string{"p/c", "p/b", "p/a"}, "lkgp-combo-2", 1)
	if other[0] != "p/c" {
		t.Fatalf("second combo first order: got %v, want p/c first", other)
	}
}

func TestComboOrderStrategies_LeastUsedSpreadsTheChain(t *testing.T) {
	h := NewChatHandler(nil)
	models := []string{"p/a", "p/b", "p/c"}

	got := heads(h, "least-used", models, "lu-combo", 9)
	want := []string{"p/a", "p/b", "p/c", "p/a", "p/b", "p/c", "p/a", "p/b", "p/c"}
	if !slices.Equal(got, want) {
		t.Fatalf("least-used heads: got %v, want %v", got, want)
	}

	// Ties keep the stored order, so a single member is not starved by luck.
	two := heads(h, "least-used", []string{"p/a", "p/b"}, "lu-two", 4)
	wantTwo := []string{"p/a", "p/b", "p/a", "p/b"}
	if !slices.Equal(two, wantTwo) {
		t.Fatalf("least-used two members: got %v, want %v", two, wantTwo)
	}
}

func TestComboOrderStrategies_RandomPermutesTheChain(t *testing.T) {
	h := NewChatHandler(nil)
	models := []string{"p/a", "p/b", "p/c", "p/d"}

	one := h.ApplyComboStrategy(context.Background(), "random", models, "rand-combo", 1)
	sorted := slices.Clone(one)
	slices.Sort(sorted)
	if !slices.Equal(sorted, []string{"p/a", "p/b", "p/c", "p/d"}) {
		t.Fatalf("random order lost a member: %v", one)
	}

	// Over many draws every member leads at least once.
	seen := map[string]bool{}
	for _, head := range heads(h, "random", models, "rand-combo", 200) {
		seen[head] = true
	}
	if len(seen) != len(models) {
		t.Fatalf("random heads covered %d of %d members", len(seen), len(models))
	}
}

func TestComboOrderStrategies_StrictRandomLeadsEveryMemberOncePerDeck(t *testing.T) {
	h := NewChatHandler(nil)
	models := []string{"p/a", "p/b", "p/c"}

	got := heads(h, "strict-random", models, "sr-combo", 3)
	gotSorted := slices.Clone(got)
	slices.Sort(gotSorted)
	wantSorted := []string{"p/a", "p/b", "p/c"}
	if !slices.Equal(gotSorted, wantSorted) {
		t.Fatalf("strict-random first deck: got %v, want each member exactly once", got)
	}

	// The second deck reshuffles: every member leads again before repeats.
	got = heads(h, "strict-random", models, "sr-combo", 3)
	if !slices.Equal(slices.Sorted(slices.Values(got)), wantSorted) {
		t.Fatalf("strict-random second deck: got %v, want each member exactly once", got)
	}

	// A membership change reshuffles the deck.
	got = heads(h, "strict-random", []string{"p/a", "p/b"}, "sr-combo", 2)
	gotSorted = slices.Clone(got)
	slices.Sort(gotSorted)
	if !slices.Equal(gotSorted, []string{"p/a", "p/b"}) {
		t.Fatalf("strict-random after membership change: got %v, want each member exactly once", got)
	}
}

func TestComboOrderStrategies_SingleMemberCombosUntouched(t *testing.T) {
	h := NewChatHandler(nil)
	for _, strategy := range []string{"lkgp", "least-used", "random", "strict-random"} {
		got := h.ApplyComboStrategy(context.Background(), strategy, []string{"p/only"}, "single-"+strategy, 1)
		if !slices.Equal(got, []string{"p/only"}) {
			t.Fatalf("%s single member: got %v, want [p/only]", strategy, got)
		}
	}
}

// TestComboOrderStrategies_PruneDropsIdleState asserts the TTL bound the
// order-state constants promise: once the map reaches the cap, an entry idle
// past orderStateTTL is evicted while a live one is kept. Without this the
// 30-minute bound in the comment is dead code a lint run rejects.
func TestComboOrderStrategies_PruneDropsIdleState(t *testing.T) {
	h := NewChatHandler(nil)
	h.strategyMu.Lock()
	h.strategyState = make(map[string]*comboOrderState, orderStateMax+8)
	for i := 0; i < orderStateMax+4; i++ {
		h.strategyState[fmt.Sprintf("c-%d", i)] = &comboOrderState{Uses: make(map[string]int)}
	}
	h.strategyState["idle"] = &comboOrderState{
		Uses:     make(map[string]int),
		LastUsed: time.Now().Add(-orderStateTTL - time.Minute),
	}
	h.pruneOrderStateLocked()
	_, idleGone := h.strategyState["idle"]
	h.strategyMu.Unlock()
	if idleGone {
		t.Fatal("prune kept an entry idle past orderStateTTL")
	}
	if len(h.strategyState) == 0 {
		t.Fatal("prune evicted everything, including live entries")
	}
}

// TestComboOrderStrategies_UsageBasedRanksByMeasuredConsumption pins the
// usage-based strategy (#2714): LiteLLM's usage-based-routing adapted to a
// gateway with no per-member TPM/RPM limits — rank by measured consumption
// from the usageHistory ledger, tokens first, cost as the tiebreak, and
// zero-usage members keeping the stored order ahead of used ones.
func TestComboOrderStrategies_UsageBasedRanksByMeasuredConsumption(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	h := NewChatHandler(repo)

	seedUsageRow := func(provider, model string, prompt, completion int, cost float64) {
		t.Helper()
		if err := repo.InsertUsageHistory(provider, model, "", "", "/v1/chat/completions", prompt, completion, cost, "success", prompt+completion, "{}", "{}"); err != nil {
			t.Fatalf("seed usage row %s/%s: %v", provider, model, err)
		}
	}

	// p/b burned the most tokens, p/a the least, p/c nothing in the window.
	seedUsageRow("p", "b", 400, 100, 0.9)
	seedUsageRow("p", "a", 80, 20, 0.1)
	seedUsageRow("p", "a", 80, 20, 0.1)

	models := []string{"p/a", "p/b", "p/c"}
	got := h.ApplyComboStrategy(context.Background(), "usage-based", models, "ub-combo", 1)
	want := []string{"p/c", "p/a", "p/b"}
	if !slices.Equal(got, want) {
		t.Fatalf("usage-based order: got %v, want %v (zero-usage keeps stored order, then least consumed)", got, want)
	}

	// An equal token spend is broken by cost, not by luck.
	seedUsageRow("p", "x", 100, 0, 0.50)
	seedUsageRow("p", "y", 100, 0, 0.01)
	two := h.ApplyComboStrategy(context.Background(), "usage-based", []string{"p/x", "p/y"}, "ub-tie", 1)
	if !slices.Equal(two, []string{"p/y", "p/x"}) {
		t.Fatalf("usage-based cost tiebreak: got %v, want p/y first (same tokens, cheaper)", two)
	}

	// A handler without a repo has no ledger to read; the stored order stands.
	bare := NewChatHandler(nil).ApplyComboStrategy(context.Background(), "usage-based", models, "ub-bare", 1)
	if !slices.Equal(bare, models) {
		t.Fatalf("usage-based without a repo: got %v, want the stored order %v", bare, models)
	}
}

// BenchmarkApplyComboStrategy prices the opt-in ordering path the perf gate
// asks about: one ApplyComboStrategy call per request for every stateful
// strategy over a comma-joined 20-member chain. It exists to answer AGENTS.md
// §4.G with a number, not to detect a regression.
func BenchmarkApplyComboStrategy(b *testing.B) {
	h := NewChatHandler(nil)
	models := make([]string, 20)
	for i := range models {
		models[i] = "p/m" + strconv.Itoa(i)
	}
	for _, strategy := range []string{"lkgp", "least-used", "random", "strict-random"} {
		b.Run(strategy, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				h.ApplyComboStrategy(context.Background(), strategy, models, "bench-combo", 1)
			}
		})
	}
}
