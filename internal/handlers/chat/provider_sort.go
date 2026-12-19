package chat

import (
	"context"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/modelintel"
	"9router/proxy/internal/pricing"
)

// provider.sort is the one field of OpenRouter's provider preferences
// object this gateway reserved and then landed: the other steers filter
// which providers may answer, while sort ranks the ones left standing by
// a measurement the gateway already takes. It lives here, beside the
// preference struct, because the ranking is part of the same steer —
// same call sites, same fail-open parse, same cache key.

// The metrics a client may name. One string on the wire, normalized to
// one of these at parse (normalizeSort), so the rest of the gateway only
// ever compares against a value it knows.
const (
	sortMetricPrice      = "price"
	sortMetricLatency    = "latency"
	sortMetricThroughput = "throughput"
)

// normalizeSort lowercases, trims and validates a client-spelled metric.
// An unknown value renders as absent: sort is a preference, and a typo
// in one must not take a working request down — the same fail-open
// shape the max_price ceiling already uses for a malformed axis.
func normalizeSort(sort string) string {
	normalized := strings.ToLower(strings.TrimSpace(sort))
	switch normalized {
	case sortMetricPrice, sortMetricLatency, sortMetricThroughput:
		return normalized
	}
	return ""
}

// sortMetricSource is the repo half the snapshot reads. It is an
// interface so the cache can be exercised without a live SQLite store.
type sortMetricSource interface {
	GetModelLatency() ([]db.ModelLatencyAgg, error)
	GetModelTPSSince(ctx context.Context, since string) (map[string]float64, error)
	// GetIntelligenceScores resolves the synced model-intelligence scores
	// (issue #2678) under the stored precedence, one batched read per fold.
	GetIntelligenceScores(ctx context.Context, category string) (map[string]float64, error)
}

// sortIntelligenceCategory is the task category ordering-time reads use:
// the text leaderboard's general fit, absent any per-request task type.
const sortIntelligenceCategory = "default"

// sortMetrics is one ranked snapshot of the two database-backed metrics.
// Price is absent on purpose: it reads the in-memory pricing table at
// rank time, so a price-ranked request never touches the database.
//
// A zero value is an empty snapshot: every candidate ranks unknown and
// keeps its relative order, which is the documented degradation.
type sortMetrics struct {
	latency map[string]float64 // "provider|model" → mean latency.total ms
	tps     map[string]float64 // "provider|model" → tokens per second
	// intel is the synced model-intelligence index (model → score, higher
	// is better). It never ranks on its own: it breaks exact ties of the
	// metric above, behind every signal the client or the operator asked
	// for first.
	intel modelintel.ScoreIndex
}

// providerSortMetricsTTL bounds how long one snapshot is served. The
// aggregates read the retention-bounded requestDetails ring — the same
// fold the dashboard node-health table runs — and ranking on data a few
// minutes stale is no worse than the health taps operators already run
// on. A minute cap also keeps a burst of steered requests to at most
// one fold per window.
const providerSortMetricsTTL = time.Minute

// providerSortMetricsWindow is how far back the throughput aggregate
// looks: recent, because a provider's tokens/second is the metric most
// likely to have moved.
const providerSortMetricsWindow = 24 * time.Hour

// load fills the snapshot from source, best-effort. A failed read leaves
// that metric empty (every candidate unknown → no reordering) rather
// than failing the request: ranking is a preference, not a gate.
func (m *sortMetrics) load(src sortMetricSource) {
	if src == nil {
		return
	}
	if lats, err := src.GetModelLatency(); err == nil {
		m.latency = make(map[string]float64, len(lats))
		for _, l := range lats {
			if l.TotalMs > 0 && l.Model != "" {
				m.latency[l.Provider+"|"+l.Model] = float64(l.TotalMs)
			}
		}
	}
	since := time.Now().UTC().Add(-providerSortMetricsWindow).Format(time.RFC3339)
	if tps, err := src.GetModelTPSSince(context.Background(), since); err == nil {
		m.tps = make(map[string]float64, len(tps))
		for key, v := range tps {
			provider, model, ok := splitModelParenthesizedProvider(key)
			if ok && v > 0 {
				m.tps[provider+"|"+model] = v
			}
		}
	}
	// The intelligence index rides the same fold. A failed read leaves it
	// nil: every candidate then ties unknown and the sort degrades to the
	// metric alone (ranking is a preference, not a gate).
	if scores, err := src.GetIntelligenceScores(context.Background(), sortIntelligenceCategory); err == nil && len(scores) > 0 {
		m.intel = modelintel.ScoreIndex(scores)
	}
}

// splitModelParenthesizedProvider unpacks the aggregate's second
// spelling, "<model> (<provider>)", into the "provider|model" key this
// snapshot stores. The bare "<model>" key aggregates providers and is
// dropped: a rank must never answer a provider-specific question with a
// cross-provider average.
func splitModelParenthesizedProvider(key string) (provider, model string, ok bool) {
	open := strings.Index(key, "(")
	if !strings.HasSuffix(key, ")") || open < 0 {
		return "", "", false
	}
	model = strings.TrimSpace(key[:open])
	provider = strings.TrimSpace(key[open+1 : len(key)-1])
	if model == "" || provider == "" {
		return "", "", false
	}
	return provider, model, true
}

// value returns one candidate's sort value for the metric. Lower is
// better for every metric, so throughput is negated rather than ranked
// with a second comparison. ok=false means unmeasured: the candidate
// sorts after every measured one.
func (m sortMetrics) value(metric, provider, model string) (v float64, ok bool) {
	switch metric {
	case sortMetricPrice:
		rates, priced := pricing.GetPricingForModel(provider, model)
		if !priced {
			return 0, false
		}
		// Blended rate, the middle of the two axes: the price ceiling
		// already judges each axis independently, and a rank needs one
		// number. A model priced zero (free) naturally sorts first.
		return (rates.InputPer1M + rates.OutputPer1M) / 2, true
	case sortMetricLatency:
		return m.lookup(m.latency, provider, model)
	case sortMetricThroughput:
		if v, ok := m.lookup(m.tps, provider, model); ok {
			return -v, true
		}
		return 0, false
	}
	return 0, false
}

// lookup resolves one provider/model pair, tolerating the two shapes an
// entry can arrive in: "provider/model" (any entry, including a custom
// node's prefix spelling) and a bare "provider" entry with no model.
func (m sortMetrics) lookup(table map[string]float64, provider, model string) (float64, bool) {
	if len(table) == 0 {
		return 0, false
	}
	if v, ok := table[provider+"|"+model]; ok {
		return v, true
	}
	if model == "" {
		// A bare entry names only a provider; there is no model to
		// measure, so it stays unmeasured rather than borrowing a
		// sibling model's number.
		return 0, false
	}
	return 0, false
}

// sortTailByMetric ranks the candidates Order left unpinned. Order's
// own sequence is never touched: it is the client's pinned choice, so
// the head is preserved verbatim and only the tail is ranked.
func sortTailByMetric(entries, order []string, prefixToNode map[string]string, metric string, m sortMetrics) []string {
	if metric == "" || len(entries) < 2 {
		return entries
	}
	pinned := providerIDSet(order)
	if len(pinned) == 0 {
		return sortEntriesByMetric(entries, prefixToNode, metric, m)
	}
	head := make([]string, 0, len(entries))
	tail := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entryMatchesAny(pinned, entry, prefixToNode) {
			head = append(head, entry)
		} else {
			tail = append(tail, entry)
		}
	}
	return append(head, sortEntriesByMetric(tail, prefixToNode, metric, m)...)
}

// sortEntriesByMetric stably ranks a list by one metric. Stability is
// the contract: equal ranks keep the order the operator's strategy gave
// them, and a client that asked for a ranking never sees its list
// shuffled beyond the ranking. Unmeasured candidates sort after every
// measured one and keep their relative order among themselves — the
// request degrades to the strategy's order for them, it is never
// dropped. Ranking is a reordering only: sortMetrics never filters.
//
// Exact ties of the metric — including two unmeasured candidates — break
// by the synced model-intelligence score (issue #2678), higher first. The
// intelligence signal sits strictly BEHIND the requested metric: it never
// outranks a measured difference, and an unscored candidate keeps the
// stored order against another unscored one.
func sortEntriesByMetric(entries []string, prefixToNode map[string]string, metric string, m sortMetrics) []string {
	if len(entries) < 2 || metric == "" {
		return entries
	}
	value := func(entry string) (float64, bool) {
		spelledProvider, model := splitProviderModel(entry)
		// A custom-node entry spells its provider as a display prefix;
		// resolve it to the node's id before pricing, exactly as the
		// ceiling and the membership checks do.
		provider := entryProviderID(entry, prefixToNode)
		if provider == "" {
			provider = spelledProvider
		}
		return m.value(metric, provider, model)
	}
	out := append([]string(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool {
		vi, oki := value(out[i])
		vj, okj := value(out[j])
		if oki != okj {
			return oki // measured before unmeasured
		}
		if vi != vj {
			return vi < vj
		}
		// Metric tie: the synced intelligence score breaks it.
		si, siOk := m.scoreFor(out[i])
		sj, sjOk := m.scoreFor(out[j])
		if siOk != sjOk {
			return siOk // scored before unscored
		}
		return si > sj
	})
	return out
}

// scoreFor resolves one candidate's intelligence score through the
// bridging rule, on the model part of the "provider/model" entry. The
// score is model-keyed (OmniRoute §8): it qualifies the model, never the
// provider, so no candidate is ever re-homed to another provider.
func (m sortMetrics) scoreFor(entry string) (float64, bool) {
	if len(m.intel) == 0 {
		return 0, false
	}
	_, model := splitProviderModel(entry)
	if model == "" {
		model = entry
	}
	return modelintel.MatchScore(m.intel, model)
}

// providerSortMetrics returns the TTL-cached snapshot a steered request
// sorts with, or the empty snapshot when the metric needs no database.
func (h *ChatHandler) providerSortMetrics(metric string) sortMetrics {
	if metric != sortMetricLatency && metric != sortMetricThroughput {
		return sortMetrics{}
	}
	if h.Repo == nil {
		return sortMetrics{}
	}
	return h.sortSnapshot(h.Repo)
}

// sortSnapshot serves the cached fold, loading it once per TTL window
// under the handler's lock so a concurrent burst of steered requests
// costs one fold, not one per request, and it never holds the lock
// across a caller.
func (h *ChatHandler) sortSnapshot(src sortMetricSource) sortMetrics {
	if src == nil {
		return sortMetrics{}
	}
	h.sortMu.Lock()
	defer h.sortMu.Unlock()
	if !h.sortSnapAt.IsZero() && time.Since(h.sortSnapAt) < providerSortMetricsTTL {
		return h.sortSnap
	}
	snap := sortMetrics{}
	snap.load(src)
	h.sortSnap = snap
	h.sortSnapAt = time.Now()
	return snap
}
