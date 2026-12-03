package dashboard

import (
	"strings"

	"9router/proxy/internal/codexplan"
)

// applyCodexPlanOrderUpdate normalizes the two Codex plan-order keys in place,
// the same way the sidebar ids and the display currency are normalized before
// the write: the stored value must only hold what the router can act on.
//
// The tier list is lower-cased, trimmed, deduplicated (first occurrence wins)
// and restricted to tiers the resolver knows how to rank — an unknown label
// would rank nothing and still be echoed back forever. A payload that carries
// no list at all is left alone, so a partial update cannot wipe the operator's
// order.
func applyCodexPlanOrderUpdate(updates map[string]any) {
	raw, ok := updates["codexPlanOrderTiers"]
	if !ok || raw == nil {
		return
	}
	items, ok := raw.([]any)
	if !ok {
		// A non-array is a client bug, not an order: drop the key rather than
		// storing a shape the router cannot read.
		delete(updates, "codexPlanOrderTiers")
		return
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		label, ok := item.(string)
		if !ok {
			continue
		}
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" || !codexplan.IsRankableTier(label) {
			continue
		}
		if containsString(out, label) {
			continue
		}
		out = append(out, label)
	}
	updates["codexPlanOrderTiers"] = out
}

// containsString is a tiny helper rather than a dependency for one call: the
// list is a handful of tiers, so the linear scan is cheaper than a set.
func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
