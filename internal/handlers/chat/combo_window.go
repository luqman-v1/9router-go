package chat

import (
	"context"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/db"
)

type comboWindow struct {
	// Remaining is the quota left in the current window.
	Remaining int
	// RenewsAt is when the window resets. The zero time means unknown.
	RenewsAt time.Time
	// HasQuota reports whether a quota was configured at all. A node with no
	// quota is unlimited, which must not read as "zero left".
	HasQuota bool
}

func (w comboWindow) usable() bool {
	return w.HasQuota && !w.RenewsAt.IsZero()
}

func (w comboWindow) remainingPerHour(now time.Time) float64 {
	hours := w.RenewsAt.Sub(now).Hours()
	if hours < 1 {
		hours = 1
	}
	return float64(w.Remaining) / hours
}

// OrderMembersByPace ranks a combo's members by how much quota each window
// still holds per hour until it renews, richest first.
//
// That is magpie's `pace` mode. Routing by weight spends every account evenly
// and throws away the part of a window that was going to renew anyway; routing
// by failure waits for the 429 that ends it. This spends the window that cannot
// carry its remainder forward, which is the quota the operator would otherwise
// lose at the reset.
//
// Members without a usable window keep the order they arrived in, so a new or
// unconfigured connection is served exactly as it is today rather than dropped
// to the back of the chain.
func OrderMembersByPace(members []string, windows map[string]comboWindow, now time.Time) []string {
	return rankByWindow(members, windows, now, func(a, b comboWindow) bool {
		return a.remainingPerHour(now) > b.remainingPerHour(now)
	})
}

// OrderMembersBySmart ranks a combo's members by which window renews soonest,
// soonest first, among those with quota left.
//
// That is magpie's `smart` mode. A window about to reset is quota about to be
// lost, so it is the one worth spending first; a window that renews in a week
// can wait. A member with no quota left is out of the running entirely, which is
// the same verdict an exhausted account earns today.
func OrderMembersBySmart(members []string, windows map[string]comboWindow, now time.Time) []string {
	return rankByWindow(members, windows, now, func(a, b comboWindow) bool {
		return a.RenewsAt.Before(b.RenewsAt)
	})
}

func rankByWindow(members []string, windows map[string]comboWindow, now time.Time, less func(a, b comboWindow) bool) []string {
	out := make([]string, 0, len(members))
	var windowless []string
	for _, m := range members {
		w, ok := windows[m]
		if ok && w.usable() && w.Remaining > 0 {
			out = append(out, m)
		} else {
			windowless = append(windowless, m)
		}
	}
	if len(out) > 1 {
		sort.SliceStable(out, func(i, j int) bool {
			return less(windows[out[i]], windows[out[j]])
		})
	}
	return append(out, windowless...)
}

func comboWindowFor(limits db.ProviderLimits, now time.Time) comboWindow {
	w := comboWindow{HasQuota: limits.TokenQuota > 0}
	if !w.HasQuota {
		return w
	}
	if renews, err := time.Parse(time.RFC3339, strings.TrimSpace(limits.ContractExpiresAt)); err == nil {
		w.RenewsAt = renews
	}
	w.Remaining = limits.TokenQuota
	return w
}

func (h *ChatHandler) orderByWindow(strategy string, stateKey string, models []string) []string {
	if h.Repo == nil || len(models) <= 1 {
		out := make([]string, len(models))
		copy(out, models)
		return out
	}
	windows, err := h.comboWindowsFor(models)
	if err != nil || len(windows) == 0 {
		out := make([]string, len(models))
		copy(out, models)
		return out
	}
	now := time.Now()
	if strategy == "smart" {
		return OrderMembersBySmart(models, windows, now)
	}
	return OrderMembersByPace(models, windows, now)
}

func (h *ChatHandler) comboWindowsFor(members []string) (map[string]comboWindow, error) {
	// The strategy chain does not carry a context, so this bounded, indexed read
	// runs on its own. It is one short statement per member and a failure of it
	// degrades to today's order, so nothing here needs to outlive the call.
	now := time.Now()
	out := make(map[string]comboWindow, len(members))
	for _, entry := range members {
		provider, _ := splitCascadeEntry(entry)
		if provider == "" {
			continue
		}
		limits, err := h.Repo.GetProviderLimits(context.Background(), provider)
		if err != nil {
			continue
		}
		w := comboWindowFor(limits, now)
		// The window is what is left, not the configured size: usage since the
		// node's quota watermark is what the current window has spent. A
		// failed usage read fails open to the configured quota, the same rule
		// the dispatch gate's provider verdict follows.
		if w.HasQuota {
			if used, uerr := h.Repo.ProviderTokenUsage(context.Background(), provider); uerr == nil {
				w.Remaining = max(limits.TokenQuota-used, 0)
			}
		}
		out[entry] = w
	}
	return out, nil
}
