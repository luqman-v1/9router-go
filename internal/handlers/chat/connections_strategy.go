package chat

import (
	"math/rand/v2"
	"strings"

	"9router/proxy/internal/db"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
)

// ApplyConnectionStrategy rotates candidate connections according to the provider's configured strategy.
func (h *ChatHandler) ApplyConnectionStrategy(conns []*models.ProviderConnection, strat db.ProviderStrategy) []*models.ProviderConnection {
	return h.applyConnectionStrategy(conns, strat)
}

func (h *ChatHandler) applyConnectionStrategy(conns []*models.ProviderConnection, strat db.ProviderStrategy) []*models.ProviderConnection {
	if len(conns) <= 1 {
		return conns
	}

	switch strings.ToLower(strings.TrimSpace(strat.RotateStrategy)) {
	case "round-robin", "roundrobin", "sticky":
		stickyLimit := strat.StickyLimit
		if stickyLimit <= 0 {
			stickyLimit = 1
		}
		return h.selectByRecency(conns, stickyLimit)

	case "random":
		offset := rand.IntN(len(conns))
		rotated := make([]*models.ProviderConnection, len(conns))
		for i := range conns {
			rotated[i] = conns[(offset+i)%len(conns)]
		}
		return rotated

	case "least-busy", "leastbusy":
		// Spread a burst across keys by current load instead of by position:
		// the in-flight counts are the ones the forward path noted for turns
		// still running, so a long streaming reply keeps its key out of the
		// next pick (see leastbusy.go).
		return leastBusy.order(conns)

	default:
		// "none", "fallback", or empty: keep DB priority order
		return conns
	}
}

// selectByRecency implements persistent round-robin, ported from upstream
// getProviderCredentials (src/sse/services/auth.js:151-189). Upstream keeps no
// in-memory rotation index: it picks the most recently used row, holds it while
// its consecutive-use count is below the sticky limit, otherwise moves to the
// least recently used one, and writes the winner's stamp back. The Go port
// instead held a positional index keyed only by provider, which reset to the
// top account on every restart and advanced on every internal selection rather
// than once per request.
func (h *ChatHandler) selectByRecency(conns []*models.ProviderConnection, stickyLimit int) []*models.ProviderConnection {
	// Most recently used wins the tie-break by list order, which is priority
	// order, so two rows stamped in the same second rotate deterministically.
	currentIdx := -1
	for i, c := range conns {
		if c == nil || c.LastUsedAt == nil {
			continue
		}
		if currentIdx < 0 || *conns[currentIdx].LastUsedAt <= *c.LastUsedAt {
			currentIdx = i
		}
	}

	winner := -1
	consecutive := 1
	if currentIdx >= 0 {
		count := 0
		if conns[currentIdx].ConsecutiveUseCount != nil {
			count = *conns[currentIdx].ConsecutiveUseCount
		}
		if count < stickyLimit {
			// Still inside the sticky window: keep serving the same account.
			winner = currentIdx
			consecutive = count + 1
		}
	}

	if winner < 0 {
		// Latency-weighted pick inside the rotation window: the sticky
		// incumbent just spent its window, so choose the next key by
		// measured latency, ties on least-recently-used order. Re-pinning
		// the incumbent on latency alone would collapse the rotation onto
		// one key, so the incumbent is not a weighted candidate. A pool
		// with no latency samples falls through to the least-recently-used
		// pick below unchanged, so a latency-free pool rotates exactly as
		// before.
		if w := pickLatencyWeighted(conns); w >= 0 && w != currentIdx {
			winner = w
		} else {
			// Least recently used; a row that has never served sorts first,
			// and rows stamped in the same pass keep priority order.
			var oldest *string
			for i, c := range conns {
				if c == nil {
					continue
				}
				if c.LastUsedAt == nil {
					winner = i
					break
				}
				if oldest == nil || *c.LastUsedAt < *oldest {
					winner = i
					oldest = c.LastUsedAt
				}
			}
		}
		consecutive = 1
	}

	// Fall back to the largest stamp already in the pool rather than a bare
	// clock read: if the write fails, the in-memory row still has to advance
	// past its neighbours, or this same request's rotation would repeat on the
	// next pick.
	highest := ""
	for _, c := range conns {
		if c != nil && c.LastUsedAt != nil && *c.LastUsedAt > highest {
			highest = *c.LastUsedAt
		}
	}
	stamp := db.NextRotationStamp(highest)
	if h.Repo != nil {
		persisted, err := h.Repo.TouchConnectionRotation(conns[winner].ID, consecutive)
		if err != nil {
			log.Warn("connections", "persist round-robin stamp failed", "conn", conns[winner].ID, "error", err)
		} else {
			stamp = persisted
		}
	}
	conns[winner].LastUsedAt = &stamp
	conns[winner].ConsecutiveUseCount = &consecutive

	rotated := make([]*models.ProviderConnection, 0, len(conns))
	rotated = append(rotated, conns[winner])
	for i, c := range conns {
		if i != winner {
			rotated = append(rotated, c)
		}
	}
	return rotated
}
