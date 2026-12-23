package chat

import (
	"sync"
	"time"

	"9router/proxy/internal/models"
)

const (
	// latencyEWMAAlpha is the weight one new sample carries. 0.25 smooths a
	// single slow turn without letting one outlier pin a key for long.
	latencyEWMAAlpha = 0.25

	// latencySampleMaxEntries caps the map, as leastBusyMaxEntries does: a
	// provider fleet can hold thousands of keys, and the map must not grow
	// with every connection ever seen.
	latencySampleMaxEntries = 4096

	// latencySampleIdleAfter bounds how long one sample stays fresh. Idle
	// entries are dropped lazily on write when the map is at cap, so a key
	// that stopped serving cannot outvote a live one forever.
	latencySampleIdleAfter = 6 * time.Hour
)

type latencySample struct {
	ewmaMs    float64
	samples   int
	updatedAt time.Time
}

var (
	latencySampleMu sync.Mutex
	latencySamples  = make(map[string]*latencySample)
)

func recordConnectionLatency(connID string, latencyMs int64) {
	if connID == "" || latencyMs <= 0 {
		return
	}
	now := time.Now()
	latencySampleMu.Lock()
	defer latencySampleMu.Unlock()
	if e, ok := latencySamples[connID]; ok {
		e.ewmaMs += latencyEWMAAlpha * (float64(latencyMs) - e.ewmaMs)
		e.samples++
		e.updatedAt = now
		return
	}
	if len(latencySamples) >= latencySampleMaxEntries {
		for id, e := range latencySamples {
			if now.Sub(e.updatedAt) > latencySampleIdleAfter {
				delete(latencySamples, id)
			}
		}
	}
	latencySamples[connID] = &latencySample{ewmaMs: float64(latencyMs), samples: 1, updatedAt: now}
}

func connectionLatencyMs(connID string) (float64, bool) {
	if connID == "" {
		return 0, false
	}
	latencySampleMu.Lock()
	defer latencySampleMu.Unlock()
	e, ok := latencySamples[connID]
	if !ok || e.samples == 0 {
		return 0, false
	}
	return e.ewmaMs, true
}

func lruOlder(a, b *models.ProviderConnection) bool {
	if a == nil || b == nil {
		return false
	}
	if a.LastUsedAt == nil {
		return b.LastUsedAt != nil
	}
	if b.LastUsedAt == nil {
		return false
	}
	return *a.LastUsedAt < *b.LastUsedAt
}

func pickLatencyWeighted(conns []*models.ProviderConnection) int {
	winner := -1
	var winnerLatency float64
	for i, c := range conns {
		if c == nil {
			continue
		}
		latency, ok := connectionLatencyMs(c.ID)
		if !ok {
			continue
		}
		switch {
		case winner < 0:
		case latency < winnerLatency:
		case latency == winnerLatency:
			if !lruOlder(c, conns[winner]) {
				continue
			}
		default:
			continue
		}
		winner, winnerLatency = i, latency
	}
	return winner
}
