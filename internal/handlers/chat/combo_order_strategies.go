package chat

import (
	"context"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/db"
)

// Order-only combo strategies.
//
// These decide the order the existing single-pass fallback loop walks a combo's
// chain; escalation on failure stays the loop's job, which is what lets each
// strategy remain a one-line addition to applyComboStrategyForConversation
// instead of a second dispatch loop to keep in step with the first.
//
// The state they need is per combo (plus conversation, where the caller passes
// one) and lives behind strategyMu. least-used and strict-random count what the
// ordering scheduled — the member that led the chain — not what the upstream
// confirmed: the combo loop escalates on failure and records nothing back here,
// so the head is the member that served in the common case and the approximation
// is stated in the strategy's doc comment rather than pretended away.

// orderStateTTL bounds how long per-combo order state survives an idle combo.
// Same rationale as pruneComboStickyLocked: the map is keyed by conversation
// fingerprints when one is present, which is client-driven and unbounded.
const orderStateTTL = 30 * time.Minute

// orderStateMax is the entry count at which idle entries are evicted. A combo
// chain holds tens of members, so this is thousands of live orderings.
const orderStateMax = 512

// comboOrderState is the per-key state behind lkgp, least-used and
// strict-random.
type comboOrderState struct {
	// LastGood is the member that led the previous order (lkgp).
	LastGood string
	// Uses counts how often each member was scheduled to lead (least-used).
	Uses map[string]int
	// Deck is the strict-random deal; refilled (reshuffled) when exhausted.
	Deck    []string
	DeckSig string
	// LastUsed stamps the last ordering this state produced.
	LastUsed time.Time
}

// orderStateKey identifies one combo's ordering state. "" combo reads as the
// default key rather than colliding every unnamed combo.
func orderStateKey(comboName, convKey string) string {
	key := comboName
	if key == "" {
		key = "__default__"
	}
	if convKey != "" {
		key += "\x00" + convKey
	}
	return key
}

// orderStateFor returns the state for key, creating it and pruning idle
// entries first. The caller holds strategyMu.
func (h *ChatHandler) orderStateForLocked(key string) *comboOrderState {
	if h.strategyState == nil {
		h.strategyState = make(map[string]*comboOrderState)
	}
	s, ok := h.strategyState[key]
	if !ok {
		h.pruneOrderStateLocked()
		s = &comboOrderState{Uses: make(map[string]int)}
		h.strategyState[key] = s
	}
	s.LastUsed = time.Now()
	return s
}

// pruneOrderStateLocked evicts idle order state. The caller holds
// strategyMu. The shape mirrors pruneComboStickyLocked: a combo's ordering is
// only needed while the combo is live, idle entries drop at the TTL once the
// map reaches the cap, and deleting the oldest quarter keeps the cost amortised
// instead of a prune on every request.
func (h *ChatHandler) pruneOrderStateLocked() {
	if len(h.strategyState) < orderStateMax {
		return
	}
	now := time.Now()
	for k, v := range h.strategyState {
		if !v.LastUsed.IsZero() && now.Sub(v.LastUsed) > orderStateTTL {
			delete(h.strategyState, k)
		}
	}
	if len(h.strategyState) < orderStateMax {
		return
	}
	type aged struct {
		key string
		at  time.Time
	}
	entries := make([]aged, 0, len(h.strategyState))
	for k, s := range h.strategyState {
		entries = append(entries, aged{k, s.LastUsed})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	for i := 0; i < len(entries)/4; i++ {
		delete(h.strategyState, entries[i].key)
	}
}

// orderLkgp puts the member that led the previous order first: the
// last-known-good path. The rest keep their stored order.
func (h *ChatHandler) orderLkgp(key string, models []string) []string {
	h.strategyMu.Lock()
	defer h.strategyMu.Unlock()
	s := h.orderStateForLocked(key)
	out := make([]string, 0, len(models))
	// A member the combo no longer holds must not lead — prepending it would
	// inject a phantom entry into the chain.
	if s.LastGood != "" && slices.Contains(models, s.LastGood) {
		out = append(out, s.LastGood)
	}
	for _, m := range models {
		if m != s.LastGood {
			out = append(out, m)
		}
	}
	s.LastGood = out[0]
	return out
}

// orderLeastUsed ranks members by how often each was scheduled to lead, so a
// combo spreads requests across its chain instead of hammering the first
// member. Ties keep the stored order, and the new head's count is charged on
// scheduling, not on a confirmed success (see the package comment).
func (h *ChatHandler) orderLeastUsed(key string, models []string) []string {
	h.strategyMu.Lock()
	defer h.strategyMu.Unlock()
	s := h.orderStateForLocked(key)
	if s.Uses == nil {
		s.Uses = make(map[string]int, len(models))
	}
	out := slices.Clone(models)
	count := s.Uses
	sort.SliceStable(out, func(i, j int) bool { return count[out[i]] < count[out[j]] })
	count[out[0]]++
	return out
}

// usageRoutingWindow is the rolling window the usage-based strategy reads:
// long enough to smooth a single request's spike, short enough that a member
// left idle recovers its rank within the hour.
const usageRoutingWindow = time.Hour

// orderUsageBased ranks members by measured consumption — tokens, cost as the
// tiebreak — inside usageRoutingWindow: the LiteLLM usage-based-routing
// adaptation for a gateway with no per-member TPM/RPM limits to compute
// headroom against. Zero-usage members keep the stored order first, so a
// fresh member leads, and sort.SliceStable keeps ties in the operator's
// arrangement. The read is the ledger as it stands at ordering time: usage
// rows land on a background writer (usage_writer.go), so the request that
// just finished is not in the window yet — an approximation stated here
// rather than pretended away, like the schedule-count approximation
// orderLeastUsed makes. A read failure falls back to the stored order: a
// ranking read must not fail the request it was meant to order.
func (h *ChatHandler) orderUsageBased(ctx context.Context, models []string) []string {
	out := slices.Clone(models)
	if h.Repo == nil {
		return out
	}
	// Node-prefixed members resolve to the node id they dispatch through,
	// which is the provider the usage row names; the map lookup errors are
	// swallowed deliberately — a nil map only degrades registry-alias
	// matching, which entryProviderID still answers.
	prefixToNode, _ := h.nodePrefixToIDMap()
	usage, err := h.Repo.UsageByModelSince(ctx, time.Now().Add(-usageRoutingWindow).UTC().Format(time.RFC3339))
	if err != nil || len(usage) == 0 {
		return out
	}
	rank := func(entry string) db.UsageRank {
		_, model := splitProviderModel(entry)
		return usage[entryProviderID(entry, prefixToNode)+"\x00"+model]
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := rank(out[i]), rank(out[j])
		if a.Tokens != b.Tokens {
			return a.Tokens < b.Tokens
		}
		return a.Cost < b.Cost
	})
	return out
}

// orderRandom shuffles the chain per request.
func orderRandom(models []string) []string {
	out := slices.Clone(models)
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// orderStrictRandom deals from a shuffled deck: every member leads the chain
// once before any member leads again. A membership change reshuffles the deck,
// so a combo edited between requests does not deal cards for models it no
// longer holds.
func (h *ChatHandler) orderStrictRandom(key string, models []string) []string {
	h.strategyMu.Lock()
	defer h.strategyMu.Unlock()
	s := h.orderStateForLocked(key)
	sig := strings.Join(models, "\x00")
	if s.DeckSig != sig || len(s.Deck) == 0 {
		deck := slices.Clone(models)
		rand.Shuffle(len(deck), func(i, j int) { deck[i], deck[j] = deck[j], deck[i] })
		s.Deck, s.DeckSig = deck, sig
	}
	head := s.Deck[0]
	s.Deck = s.Deck[1:]
	out := make([]string, 0, len(models))
	out = append(out, head)
	for _, m := range models {
		if m != head {
			out = append(out, m)
		}
	}
	return out
}
