package chat

import (
	"context"
)

// providerPreferencesFromContext returns the request's preferences, set by
// withProviderPreferences. The combo fallback loop reads it so the client's
// order outranks the strategy's ranking.
func providerPreferencesFromContext(ctx context.Context) providerPreferences {
	if prefs, ok := ctx.Value(providerPrefsKey{}).(providerPreferences); ok {
		return prefs
	}
	return providerPreferences{}
}

type providerPrefsKey struct{}

func withProviderPreferences(ctx context.Context, prefs providerPreferences) context.Context {
	if !prefs.active() {
		return ctx
	}
	return context.WithValue(ctx, providerPrefsKey{}, prefs)
}

// reorder applies just the ordering half of the preferences to an already
// filtered candidate list. The combo fallback loop runs the operator's
// strategy (smart, tokenmaxxing, cascade, rotation) after resolution, and
// any of them can reorder again — the client's steer is the
// highest-priority rule, so it is reapplied last. A prefix-map failure
// degrades to the strategy's order: ordering is a preference, not a
// safety property, and the exclusion checks already ran fail-closed.
//
// metrics carries the sort measurements the caller pre-fetched (empty
// unless the request armed sort: "latency" or "throughput"); see
// provider_sort.go. Order is applied first, then sort ranks only the
// candidates Order left unpinned.
func (p providerPreferences) reorder(candidates []string, prefixToNode map[string]string, metrics sortMetrics) []string {
	if !p.active() || len(candidates) < 2 {
		return candidates
	}
	ordered := orderCandidates(candidates, providerIDList(p.Order), prefixToNode)
	if p.Sort == "" {
		return ordered
	}
	return sortTailByMetric(ordered, p.Order, prefixToNode, p.Sort, metrics)
}
