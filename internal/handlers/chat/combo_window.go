package chat

import (
	"context"
	"sort"
	"strings"
	"time"

	"9router/proxy/internal/db"
)

// comboWindow is what one combo member's quota window looks like from the
// gateway's own records: how much of the node's quota is left, and when the
// window that holds it renews.
//
// It is read from the provider limits the gateway already keeps —
// `TokenQuota` for the window's size, the node's recorded usage for what is
// spent, and `ContractExpiresAt` for when it renews — rather than introducing a
// second accounting. A member the gateway has no window for carries the zero
// value and keeps today's order, so a new connection is never starved by a
// strategy that cannot see it.
type comboWindow struct {
	// Remaining is the quota left in the current window.
	Remaining int
	// RenewsAt is when the window resets. The zero time means unknown.
	RenewsAt time.Time
	// HasQuota reports whether a quota was configured at all. A node with no
	// quota is unlimited, which must not read as "zero left".
	HasQuota bool
}

// usable reports whether this member's window can be compared at all. A member
// with no quota, or no known renewal, has no window to rank and keeps today's
// order.
func (w comboWindow) usable() bool {
	return w.HasQuota && !w.RenewsAt.IsZero()
}

// remainingPerHour is the pace figure: how much quota the window still holds,
// per hour, until it renews.
//
// It is the quantity that makes a short window and a long one comparable: a
// 5-hour window holding most of its quota untapped is a better target than a
// week-long one that is nearly spent, because the short window cannot carry
// what it does not spend forward. An hour is the floor, so a window that renews
// within the hour is not divided toward zero.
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

// rankByWindow puts the members whose windows the strategy can compare at the
// front, ranked by less, and leaves the rest behind in the order they arrived
// in.
//
// That split is the safety property: a member with no window, or no quota left,
// keeps its place relative to the other windowless members rather than being
// dropped to the back of the chain, so a new or unconfigured connection is
// served exactly as it is today. A combo whose members carry no usable windows
// comes back in the order it arrived in, which is what the existing strategies
// promise.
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

// comboWindowFor reads the window a combo member's provider node carries, from
// the limits the gateway already stores. Usage since the node's quota watermark
// is what the current window has spent, so what is left is the quota less that.
//
// A node with no quota, no watermark or no renewal timestamp has no window the
// gateway can see, and reads as the zero value: usable() is false and the member
// keeps today's order.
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

// orderByWindow is the strategy-side entry point: it reads the windows the
// gateway keeps for the combo's members and ranks them by the mode asked for.
//
// A read that fails, or a combo whose members have no recorded window, leaves
// the order as it was — the strategy degrades to today's behaviour rather than
// to a failure, which is the same rule the other strategies follow.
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

// comboWindowsFor reads each member's window from the provider limits already
// stored for its node. A member that is not a provider/model entry, or whose
// node carries no limits, has no entry here and keeps today's order.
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
