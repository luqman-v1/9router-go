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

const orderStateTTL = 30 * time.Minute

const orderStateMax = 512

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

const usageRoutingWindow = time.Hour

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

func orderRandom(models []string) []string {
	out := slices.Clone(models)
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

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
