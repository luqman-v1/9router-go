package dashboard

import (
	"strings"

	"9router/proxy/internal/codexplan"
)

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

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
