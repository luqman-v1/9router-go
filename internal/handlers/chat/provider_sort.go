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

const (
	sortMetricPrice      = "price"
	sortMetricLatency    = "latency"
	sortMetricThroughput = "throughput"
)

func normalizeSort(sort string) string {
	normalized := strings.ToLower(strings.TrimSpace(sort))
	switch normalized {
	case sortMetricPrice, sortMetricLatency, sortMetricThroughput:
		return normalized
	}
	return ""
}

type sortMetricSource interface {
	GetModelLatency() ([]db.ModelLatencyAgg, error)
	GetModelTPSSince(ctx context.Context, since string) (map[string]float64, error)
	// GetIntelligenceScores resolves the synced model-intelligence scores
	// (issue #2678) under the stored precedence, one batched read per fold.
	GetIntelligenceScores(ctx context.Context, category string) (map[string]float64, error)
}

const sortIntelligenceCategory = "default"

type sortMetrics struct {
	latency map[string]float64 // "provider|model" → mean latency.total ms
	tps     map[string]float64 // "provider|model" → tokens per second
	// intel is the synced model-intelligence index (model → score, higher
	// is better). It never ranks on its own: it breaks exact ties of the
	// metric above, behind every signal the client or the operator asked
	// for first.
	intel modelintel.ScoreIndex
}

const providerSortMetricsTTL = time.Minute

const providerSortMetricsWindow = 24 * time.Hour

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

func (h *ChatHandler) providerSortMetrics(metric string) sortMetrics {
	if metric != sortMetricLatency && metric != sortMetricThroughput {
		return sortMetrics{}
	}
	if h.Repo == nil {
		return sortMetrics{}
	}
	return h.sortSnapshot(h.Repo)
}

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
