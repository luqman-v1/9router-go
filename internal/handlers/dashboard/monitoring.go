package dashboard

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/modelbreaker"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// Operator system-status summary: GET /api/monitoring (issue #2662, behaviour
// ported from 9router-pro v0.5.109-pro.29's src/app/api/monitoring/route.js).
// One GET aggregates host stats, entity counts, 7-day usage, the fastest
// provider and breaker/DB health, so an operator stops assembling system
// health from four different views. Payload discipline is names and numbers
// only: a key value, hash or token never enters the response.

// monitoringCacheTTL is how long a built payload is served as-is. The
// dashboard remounts the summary under StrictMode, and the usage/latency
// reads below scan the ledger — a short TTL makes remounts free.
const monitoringCacheTTL = 5 * time.Second

// processStart approximates process start for appUptimeSec: this package
// initializes when the binary boots, so time.Since(processStart) is the app
// uptime to within package-init jitter.
var processStart = time.Now()

// monitoringSystem is the host block. Free memory is Linux MemAvailable
// (free + reclaimable cache), not an os-level "free" — the latter makes RAM
// look nearly full on any busy VPS.
type monitoringSystem struct {
	CPUModel      string          `json:"cpuModel"`
	CPUCores      int             `json:"cpuCores"`
	Load          [3]float64      `json:"load"`
	MemTotalBytes uint64          `json:"memTotalBytes"`
	MemFreeBytes  uint64          `json:"memFreeBytes"`
	Disk          *monitoringDisk `json:"disk"`
	UptimeSec     int64           `json:"uptimeSec"`
	AppUptimeSec  int64           `json:"appUptimeSec"`
	OS            string          `json:"os"`
	Hostname      string          `json:"hostname"`
}

// monitoringDisk is the filesystem the gateway's data lives on.
type monitoringDisk struct {
	TotalBytes uint64 `json:"totalBytes"`
	UsedBytes  uint64 `json:"usedBytes"`
	AvailBytes uint64 `json:"availBytes"`
}

type monitoringProviders struct {
	Total  int `json:"total"`
	Active int `json:"active"`
}

// monitoringTotalOnly is the shape of the combos and keys blocks: one number.
type monitoringTotalOnly struct {
	Total int `json:"total"`
}

type monitoringProxies struct {
	Pools        int `json:"pools"`
	ActivePools  int `json:"activePools"`
	TotalProxies int `json:"totalProxies"`
}

// monitoringFastest is the provider with the lowest mean end-to-end latency
// over the retained requestDetails ring — the same read the node-health table
// folds. The reliability rule from Pro carries over: a provider with at least
// five samples is preferred over a faster but thinner one.
type monitoringFastest struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	MeanMs  int64  `json:"meanMs"`
	Samples int64  `json:"samples"`
}

type monitoringMostUsed struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Requests int    `json:"requests"`
	Tokens   int    `json:"tokens"`
	// SharePct is this provider's slice of the window's requests, or nil when
	// the window is empty.
	SharePct *int `json:"sharePct"`
}

// monitoringMostUsedKey names the busiest client key. The name falls back to
// the masked ledger form — the raw key value never leaves the server.
type monitoringMostUsedKey struct {
	Name     string `json:"name"`
	Requests int    `json:"requests"`
	Tokens   int    `json:"tokens"`
	SharePct *int   `json:"sharePct"`
}

type monitoringMostKeys struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Total    int    `json:"total"`
	Active   int    `json:"active"`
	SharePct *int   `json:"sharePct"`
}

type monitoringHealth struct {
	DB           string `json:"db"`
	BreakersOpen int    `json:"breakersOpen"`
}

type monitoringPayload struct {
	System        *monitoringSystem      `json:"system"`
	Providers     monitoringProviders    `json:"providers"`
	Proxies       monitoringProxies      `json:"proxies"`
	Combos        monitoringTotalOnly    `json:"combos"`
	Keys          monitoringTotalOnly    `json:"keys"`
	Fastest       *monitoringFastest     `json:"fastest"`
	MostUsed      *monitoringMostUsed    `json:"mostUsed"`
	MostUsedKey   *monitoringMostUsedKey `json:"mostUsedKey"`
	MostKeys      *monitoringMostKeys    `json:"mostKeys"`
	ProviderNames map[string]string      `json:"providerNames"`
	Health        monitoringHealth       `json:"health"`
}

// HandleGetMonitoring handles GET /api/monitoring.
//
// Answers inside the TTL are served from the last built snapshot. The
// response always carries Cache-Control: no-store: the payload is a live
// snapshot and this endpoint already enforces its own freshness.
func (h *DashboardHandler) HandleGetMonitoring(w http.ResponseWriter, r *http.Request) {
	now := h.monitoringClock()()
	h.monitoringMu.Lock()
	snap := h.monitoringSnap
	fresh := snap != nil && now.Sub(h.monitoringAt) < monitoringCacheTTL
	h.monitoringMu.Unlock()
	if fresh {
		writeMonitoring(w, snap)
		return
	}

	data := h.buildMonitoring(r.Context())

	h.monitoringMu.Lock()
	h.monitoringSnap, h.monitoringAt = data, h.monitoringClock()()
	h.monitoringMu.Unlock()
	writeMonitoring(w, data)
}

func writeMonitoring(w http.ResponseWriter, data *monitoringPayload) {
	w.Header().Set("Cache-Control", "no-store")
	handlerutil.WriteJSON(w, http.StatusOK, data)
}

func (h *DashboardHandler) buildMonitoring(ctx context.Context) *monitoringPayload {
	p := &monitoringPayload{
		System:        systemSnapshot(),
		ProviderNames: map[string]string{},
	}
	since := time.Now().UTC().AddDate(0, 0, -7).Format(time.RFC3339)

	conns := h.monitoringConnections()
	nodes := h.monitoringProviderNodes()
	nameOf := func(id string) string {
		if n, ok := nodes[id]; ok && n != "" {
			return n
		}
		if meta, ok := providers.GetProviderMeta(id); ok && meta.Name != "" {
			return meta.Name
		}
		return ""
	}

	for _, c := range conns {
		if c == nil {
			continue
		}
		p.Providers.Total++
		if c.IsActive != 0 {
			p.Providers.Active++
		}
	}
	p.Proxies = h.monitoringProxies()
	if h.Repo != nil {
		if combos, err := h.Repo.GetCombos(); err == nil {
			p.Combos.Total = len(combos)
		}
		if keys, err := h.Repo.GetApiKeys(); err == nil {
			p.Keys.Total = len(keys)
		}
	}
	p.Fastest = h.monitoringFastest(nameOf)
	p.MostUsed, p.MostUsedKey = h.monitoringUsage(since, nameOf)
	p.MostKeys = h.monitoringMostKeys(conns, nameOf)
	p.ProviderNames = nodes
	p.Health = monitoringHealth{
		DB:           h.monitoringDBHealth(ctx),
		BreakersOpen: monitoringOpenBreakers(),
	}
	return p
}

// monitoringDBHealth answers the database with the lightest read there is:
// a ping. A gateway whose ledger is unreachable must say so here rather than
// report zeros that look like an empty install.
func (h *DashboardHandler) monitoringDBHealth(ctx context.Context) string {
	if h.Repo == nil || h.Repo.RawDB() == nil {
		return "error"
	}
	if err := h.Repo.RawDB().PingContext(ctx); err != nil {
		return "error"
	}
	return "ok"
}

// monitoringConnections is a best-effort read: a failed read counts nothing
// rather than failing the whole snapshot.
func (h *DashboardHandler) monitoringConnections() []*models.ProviderConnection {
	if h.Repo == nil {
		return nil
	}
	conns, err := h.Repo.GetProviderConnections("", false)
	if err != nil {
		return nil
	}
	return conns
}

func (h *DashboardHandler) monitoringProviderNodes() map[string]string {
	out := map[string]string{}
	if h.Repo == nil {
		return out
	}
	nodes, err := h.Repo.GetProviderNodes()
	if err != nil {
		return out
	}
	for _, n := range nodes {
		if n == nil || n.ID == "" || n.Name == nil || *n.Name == "" {
			continue
		}
		out[n.ID] = *n.Name
	}
	return out
}

func (h *DashboardHandler) monitoringProxies() monitoringProxies {
	out := monitoringProxies{}
	if h.Repo == nil {
		return out
	}
	pools, err := h.Repo.ListProxyPools()
	if err != nil {
		return out
	}
	for _, pool := range pools {
		out.Pools++
		if active, _ := pool["isActive"].(bool); active {
			out.ActivePools++
		}
		if url := handlerutil.GetString(pool, "proxyUrl"); url != "" {
			out.TotalProxies += len(strings.FieldsFunc(url, func(r rune) bool {
				return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ',' || r == ';'
			}))
		}
	}
	return out
}

func (h *DashboardHandler) monitoringFastest(nameOf func(string) string) *monitoringFastest {
	if h.Repo == nil {
		return nil
	}
	aggs, err := h.Repo.GetModelLatency()
	if err != nil {
		return nil
	}
	type providerAcc struct{ ms, samples int64 }
	byProvider := map[string]*providerAcc{}
	for _, a := range aggs {
		if a.Samples <= 0 || a.TotalMs <= 0 {
			continue
		}
		acc := byProvider[a.Provider]
		if acc == nil {
			acc = &providerAcc{}
			byProvider[a.Provider] = acc
		}
		acc.ms += a.TotalMs * a.Samples
		acc.samples += a.Samples
	}
	type latencyEntry struct {
		id      string
		name    string
		mean    int64
		samples int64
	}
	entries := make([]latencyEntry, 0, len(byProvider))
	for id, acc := range byProvider {
		name := nameOf(id)
		if name == "" || acc.samples == 0 {
			continue
		}
		entries = append(entries, latencyEntry{id: id, name: name, mean: acc.ms / acc.samples, samples: acc.samples})
	}
	if len(entries) == 0 {
		return nil
	}
	// Pro's reliability rule: prefer providers with at least five samples so
	// one lucky request cannot crown a provider "fastest".
	pool := make([]latencyEntry, 0, len(entries))
	for _, e := range entries {
		if e.samples >= 5 {
			pool = append(pool, e)
		}
	}
	if len(pool) == 0 {
		pool = entries
	}
	sort.Slice(pool, func(i, j int) bool {
		if pool[i].mean != pool[j].mean {
			return pool[i].mean < pool[j].mean
		}
		return pool[i].id < pool[j].id
	})
	winner := pool[0]
	return &monitoringFastest{ID: winner.id, Name: winner.name, MeanMs: winner.mean, Samples: winner.samples}
}

func (h *DashboardHandler) monitoringUsage(since string, nameOf func(string) string) (*monitoringMostUsed, *monitoringMostUsedKey) {
	if h.Repo == nil {
		return nil, nil
	}
	rows, err := h.Repo.GetUsageGroupByProviderSince(since)
	if err != nil {
		return nil, nil
	}
	// The window's total counts every row, named or not: a share is a share
	// of what actually happened, not of what this endpoint can name.
	totalRequests := 0
	for _, row := range rows {
		totalRequests += row.Requests
	}
	var mostUsed *monitoringMostUsed
	for _, row := range rows {
		name := nameOf(row.Provider)
		if name == "" || row.Requests <= 0 {
			continue
		}
		if mostUsed == nil || row.Requests > mostUsed.Requests ||
			(row.Requests == mostUsed.Requests && row.Provider < mostUsed.ID) {
			mostUsed = &monitoringMostUsed{
				ID:       row.Provider,
				Name:     name,
				Requests: row.Requests,
				Tokens:   row.PromptTokens + row.CompletionTokens,
				SharePct: monitoringSharePct(row.Requests, totalRequests),
			}
		}
	}

	keyRows, err := h.Repo.GetUsageGroupByClientKeySince(since)
	if err != nil {
		return mostUsed, nil
	}
	keys := h.resolveUsageClientKeys()
	var mostUsedKey *monitoringMostUsedKey
	for _, row := range keyRows {
		// An empty client key is local no-key traffic, not a key an operator
		// sold — it is excluded here the way Pro excludes it.
		if row.ClientKey == "" || row.Requests <= 0 {
			continue
		}
		name := row.ClientKey
		if info, ok := keys.lookup(row.ClientKey); ok && info.name != "" {
			name = info.name
		}
		if mostUsedKey == nil || row.Requests > mostUsedKey.Requests {
			mostUsedKey = &monitoringMostUsedKey{
				Name:     name,
				Requests: row.Requests,
				Tokens:   row.PromptTokens + row.CompletionTokens,
				SharePct: monitoringSharePct(row.Requests, totalRequests),
			}
		}
	}
	return mostUsed, mostUsedKey
}

func (h *DashboardHandler) monitoringMostKeys(conns []*models.ProviderConnection, nameOf func(string) string) *monitoringMostKeys {
	type providerAcc struct{ total, active int }
	byProvider := map[string]*providerAcc{}
	total := 0
	for _, c := range conns {
		if c == nil {
			continue
		}
		total++
		acc := byProvider[c.Provider]
		if acc == nil {
			acc = &providerAcc{}
			byProvider[c.Provider] = acc
		}
		acc.total++
		if c.IsActive != 0 {
			acc.active++
		}
	}
	ids := make([]string, 0, len(byProvider))
	for id, acc := range byProvider {
		if nameOf(id) == "" || acc.total <= 0 {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	sort.Strings(ids)
	top := ids[0]
	for _, id := range ids {
		if byProvider[id].total > byProvider[top].total {
			top = id
		}
	}
	return &monitoringMostKeys{
		ID:       top,
		Name:     nameOf(top),
		Total:    byProvider[top].total,
		Active:   byProvider[top].active,
		SharePct: monitoringSharePct(byProvider[top].total, total),
	}
}

// monitoringSharePct rounds a share the way Pro's Math.round does; nil when
// the denominator is an empty window.
func monitoringSharePct(part, total int) *int {
	if total <= 0 {
		return nil
	}
	pct := int(math.Round(float64(part) / float64(total) * 100))
	return &pct
}

// monitoringOpenBreakers counts the pairs currently held back by the per-model
// breaker. This repo's breaker vocabulary has no "open": a pair that is
// cooling or disabled serves nothing, which is what Pro's open count means.
func monitoringOpenBreakers() int {
	open := 0
	for _, s := range modelbreaker.AllStatuses() {
		if s.State != modelbreaker.StateClosed {
			open++
		}
	}
	return open
}

// monitoringClock returns the cache clock; a test overrides it to prove the
// TTL without sleeping.
func (h *DashboardHandler) monitoringClock() func() time.Time {
	if h.monitoringNow != nil {
		return h.monitoringNow
	}
	return time.Now
}
