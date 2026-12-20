// Package headerquota captures quota readings that an upstream returns in
// response headers of the normal chat call (issue #2137).
//
// Some OpenAI-compatible providers carry the account's daily quota in the
// response itself — MegaSeek is the current example:
//
//	x-quota-limit     tokens allowed per UTC day
//	x-quota-used      tokens used today before this request
//	x-quota-remaining tokens left until the next reset
//	x-quota-reset     next reset (00:00 UTC) as Unix seconds
//
// The gateway already has those numbers on every forwarded response, so the
// capture is free: parse the headers when a response arrives and keep the
// latest reading per connection for the dashboard quota tracker. Nothing
// here writes to the database or adds a request; a process restart drops
// the cache until the next chat request repaints it.
//
// The header names are configuration, not constants: providers spell them
// differently. A provider opts in by declaring HeaderQuotaNames on its
// ProviderConfig, and an operator can override the names per connection
// through providerSpecificData.quotaHeaders. HeaderQuotaNames.Enabled is
// the one gate — an empty config captures nothing.
package headerquota

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/quota"
)

// HeaderQuotaNames is providers.HeaderQuotaNames, aliased so callers in
// the proxy and dashboard lanes do not need a second import for the type.
type HeaderQuotaNames = providers.HeaderQuotaNames

// Snapshot is one parsed quota reading for a connection.
//
// Used/Total are derived, never stored raw from the wire: Total comes from
// the limit header (or used+remaining when no limit header exists), Used
// comes from the used header (or total-remaining). HasUsed/HasTotal mark
// which side was actually observed so a partial set never synthesizes a
// number the upstream did not send. ResetAt is the canonical RFC3339 form
// the dashboard quota rows already use.
type Snapshot struct {
	Used      float64
	Total     float64
	HasUsed   bool
	HasTotal  bool
	ResetAt   string
	UpdatedAt time.Time
}

// Fresh reports whether the reading is still worth serving: a complete
// window (a total is known) whose reset has not passed, or one updated
// within the last day when the upstream sent no reset. A partial reading
// is never fresh: the dashboard would render it as a complete quota.
func (s Snapshot) Fresh(now time.Time) bool {
	if !s.HasTotal || !s.HasUsed || s.Total <= 0 {
		return false
	}
	if s.ResetAt != "" {
		if tm, err := time.Parse(time.RFC3339, s.ResetAt); err == nil {
			return tm.After(now)
		}
	}
	return now.Sub(s.UpdatedAt) < 24*time.Hour
}

// ctxKey is the context key carrying the connection a forwarded request
// belongs to, so the capture inside proxy.ForwardOpenAI knows which
// connection a response's headers describe without a new parameter on
// every forwarder.
type ctxKey struct{}

// WithConnectionID stamps the connection id onto ctx. An empty id stamps
// nothing: the capture then has nowhere to file the reading and the
// forward proceeds exactly as before.
func WithConnectionID(ctx context.Context, connectionID string) context.Context {
	if strings.TrimSpace(connectionID) == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, connectionID)
}

// ConnectionIDFromContext returns the stamped connection id, or "".
func ConnectionIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value(ctxKey{}).(string); ok {
		return id
	}
	return ""
}

// namesFromPSD reads an operator's per-connection override:
//
//	"providerSpecificData": {"quotaHeaders": {"limit": "x-quota-limit", ...}}
//
// Keys follow the JSON tags on HeaderQuotaNames, with the short field names
// ("limit", "used", "remaining", "reset") accepted as well so a hand-written
// blob does not need the long spellings. Unknown keys are ignored.
func namesFromPSD(psd map[string]any) (HeaderQuotaNames, bool) {
	if psd == nil {
		return HeaderQuotaNames{}, false
	}
	raw, ok := psd["quotaHeaders"].(map[string]any)
	if !ok {
		return HeaderQuotaNames{}, false
	}
	get := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := raw[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	names := HeaderQuotaNames{
		Limit:     get("limit"),
		Used:      get("used"),
		Remaining: get("remaining"),
		Reset:     get("reset"),
	}
	return names, names.Enabled()
}

// ResolveNames picks the header names for one connection: the operator's
// per-connection override wins over the provider config, because the same
// provider can front several upstreams with different spellings.
func ResolveNames(cfg *providers.ProviderConfig, psd map[string]any) HeaderQuotaNames {
	if names, ok := namesFromPSD(psd); ok {
		return names
	}
	if cfg == nil {
		return HeaderQuotaNames{}
	}
	return cfg.QuotaHeaders
}

// Parse reads the configured headers out of one upstream response and
// folds them into a snapshot. ok is false when the response carried
// nothing usable — no names configured, every header absent, or every
// value malformed — in which case the caller keeps the last known reading.
//
// Merge rule for partial sets: fields merge by window. When the response
// carries a reset different from prev's, the window rolled over and prev's
// used/total belong to the old window, so they are dropped rather than
// spliced into the new one. A partial set inside prev's window updates
// only the fields it actually sent.
func Parse(h http.Header, names HeaderQuotaNames, prev Snapshot, now time.Time) (Snapshot, bool) {
	if h == nil || !names.Enabled() {
		return prev, false
	}
	limit, hasLimit := headerNum(h, names.Limit)
	used, hasUsed := headerNum(h, names.Used)
	remaining, hasRemaining := headerNum(h, names.Remaining)
	resetAt := ""
	hasReset := false
	if _, present := lookupHeader(h, names.Reset); present {
		if parsed := parseReset(h.Get(names.Reset)); parsed != "" {
			resetAt, hasReset = parsed, true
		}
	}
	if !hasLimit && !hasUsed && !hasRemaining && !hasReset {
		return prev, false
	}

	next := prev
	if hasReset && next.ResetAt != "" && resetAt != next.ResetAt {
		// New window: counters from the old one must not be paired with it,
		// or the tracker would render "nearly exhausted" right after a
		// reset. Drop them; a response that also carries new counters fills
		// them in below, and a reset-only response leaves the reading
		// incomplete so Fresh() rejects it and the dashboard falls back to
		// the live fetcher.
		next = Snapshot{ResetAt: resetAt, UpdatedAt: now}
	} else if hasReset {
		next.ResetAt = resetAt
	}

	// Total: limit header first, else used+remaining reconstructs it.
	switch {
	case hasLimit:
		next.Total, next.HasTotal = limit, true
	case hasUsed && hasRemaining:
		next.Total, next.HasTotal = used+remaining, true
	}
	// Used: used header first, else total-remaining.
	switch {
	case hasUsed:
		next.Used, next.HasUsed = used, true
	case hasRemaining && next.HasTotal:
		next.Used, next.HasUsed = next.Total-remaining, true
	}
	// A limit that moved up/down re-derives nothing else; but a stale used
	// from a previous window with a different total would be nonsense, so
	// when the limit itself changed and this response sent no used or
	// remaining, drop the used side instead of pairing it with the new total.
	if hasLimit && !hasUsed && !hasRemaining && prev.HasTotal && prev.Total != limit {
		next.Used, next.HasUsed = 0, false
	}
	if next.Used < 0 {
		next.Used = 0
	}
	next.UpdatedAt = now
	return next, true
}

func lookupHeader(h http.Header, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || h == nil {
		return "", false
	}
	if v := h.Get(name); v != "" {
		return v, true
	}
	// http.Header.Get canonicalizes, but a header built by hand (tests, a
	// proxy transport) may carry a non-canonical key; walk once more.
	for k, vs := range h {
		if strings.EqualFold(k, name) && len(vs) > 0 {
			return vs[0], true
		}
	}
	return "", false
}

func headerNum(h http.Header, name string) (float64, bool) {
	raw, present := lookupHeader(h, name)
	if !present {
		return 0, false
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return f, true
}

// parseReset accepts the spellings dashboard quota rows already accept:
// Unix seconds or milliseconds, or an RFC3339 timestamp.
func parseReset(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 {
		ms := f
		if ms < 1e12 {
			ms *= 1000
		}
		return time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339)
	}
	if tm, err := time.Parse(time.RFC3339, s); err == nil {
		return tm.UTC().Format(time.RFC3339)
	}
	return ""
}

// Capture parses h with names and, when the response carried something
// usable, files the reading under connectionID. It is the one call the
// forward path makes; everything defensive lives inside Parse, so capture
// can never fail or delay the request it rides on.
func Capture(connectionID string, h http.Header, names HeaderQuotaNames) {
	connectionID = strings.TrimSpace(connectionID)
	if connectionID == "" || !names.Enabled() {
		return
	}
	Update(connectionID, h, names)
}

// store is the process-local snapshot cache, keyed by connection id. It
// mirrors the codex/antigravity quota caches in internal/handlers/chat:
// dropped on restart, and pruned of ids that stopped being updated —
// connection removal has no hook here, so Update sweeps entries older
// than snapshotRetention under its lock instead.
var store = newStore()

// snapshotRetention bounds how long a connection's last reading is kept.
// Nothing removes an entry when a connection is deleted, so without a sweep
// every id that ever carried a quota header would live until restart; a
// reading this old is useless long before it expires — Snapshot.Fresh
// already rejects readings older than a day when no reset was sent.
const snapshotRetention = 7 * 24 * time.Hour

// pruneStaleLocked drops readings older than snapshotRetention. Callers must
// hold store.mu; the sweep rides Update so dead ids drain without a dedicated
// goroutine, the way the antigravity quota caches sweep under their lock.
func pruneStaleLocked(now time.Time) {
	for id, snap := range store.snapshots {
		if now.Sub(snap.UpdatedAt) > snapshotRetention {
			delete(store.snapshots, id)
		}
	}
}

type quotaStore struct {
	mu        sync.RWMutex
	snapshots map[string]Snapshot
}

func newStore() *quotaStore {
	return &quotaStore{snapshots: make(map[string]Snapshot)}
}

// Update merges one response's headers into the stored snapshot for
// connectionID and returns the merged reading.
func Update(connectionID string, h http.Header, names HeaderQuotaNames) (Snapshot, bool) {
	if strings.TrimSpace(connectionID) == "" {
		return Snapshot{}, false
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	now := time.Now().UTC()
	pruneStaleLocked(now)
	prev := store.snapshots[connectionID]
	next, ok := Parse(h, names, prev, now)
	if !ok {
		return prev, false
	}
	store.snapshots[connectionID] = next
	// Burn-rate observation (issue #2680): only a complete reading with a
	// parseable reset observes — the estimator keys every rate on the window
	// it applies to.
	if next.HasTotal && next.HasUsed && next.Total > 0 && next.ResetAt != "" {
		pct := 100 * (1 - next.Used/next.Total)
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		if resetTs, err := time.Parse(time.RFC3339, next.ResetAt); err == nil {
			quota.Observe(connectionID+"/daily", pct, resetTs, now)
		}
	}
	return next, true
}

// SnapshotFor returns the last reading captured for a connection.
func SnapshotFor(connectionID string) (Snapshot, bool) {
	if strings.TrimSpace(connectionID) == "" {
		return Snapshot{}, false
	}
	store.mu.RLock()
	defer store.mu.RUnlock()
	snap, ok := store.snapshots[connectionID]
	return snap, ok
}

// Clear drops one connection's reading (tests, connection removal).
func Clear(connectionID string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	delete(store.snapshots, connectionID)
}

// ClearAll drops every reading (tests).
func ClearAll() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.snapshots = make(map[string]Snapshot)
}
