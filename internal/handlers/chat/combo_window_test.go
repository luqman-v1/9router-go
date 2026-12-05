package chat

import (
	"testing"
	"time"

	"9router/proxy/internal/db"
)

func at(offset time.Duration) time.Time {
	return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC).Add(offset)
}

// TestOrderMembersByPace ranks a window that cannot carry its remainder forward
// ahead of one that can, which is the whole point of the mode.
func TestOrderMembersByPace(t *testing.T) {
	now := at(0)
	// A short window with most of its quota untapped beats a long window that is
	// nearly spent: the short one renews in five hours and cannot carry the rest.
	windows := map[string]comboWindow{
		"a/fast":  {Remaining: 900, RenewsAt: at(5 * time.Hour), HasQuota: true},
		"b/slow":  {Remaining: 1000, RenewsAt: at(7 * 24 * time.Hour), HasQuota: true},
		"c/empty": {Remaining: 0, RenewsAt: at(time.Hour), HasQuota: true},
		"d/none":  {Remaining: 10, HasQuota: false},
	}
	got := OrderMembersByPace([]string{"a/fast", "b/slow", "c/empty", "d/none"}, windows, now)
	if got[0] != "a/fast" {
		t.Errorf("pace led with %q, want a/fast (900 left, renews in 5h)", got[0])
	}
	if got[1] != "b/slow" {
		t.Errorf("pace followed with %q, want b/slow", got[1])
	}
	// An exhausted member is out, and a member with no window keeps its place.
	if got[2] != "c/empty" && got[3] != "d/none" {
		t.Errorf("an exhausted or windowless member was reordered: %v", got)
	}
}

// TestOrderMembersBySmart spends the window that is about to reset first.
func TestOrderMembersBySmart(t *testing.T) {
	now := at(0)
	windows := map[string]comboWindow{
		"a/soon":   {Remaining: 100, RenewsAt: at(2 * time.Hour), HasQuota: true},
		"b/later":  {Remaining: 10000, RenewsAt: at(48 * time.Hour), HasQuota: true},
		"c/spent":  {Remaining: 0, RenewsAt: at(time.Hour), HasQuota: true},
		"d/free":   {Remaining: 5, HasQuota: false},
		"e/nodate": {Remaining: 50, HasQuota: true},
	}
	got := OrderMembersBySmart([]string{"b/later", "a/soon", "c/spent", "d/free", "e/nodate"}, windows, now)
	if got[0] != "a/soon" {
		t.Errorf("smart led with %q, want a/soon (renews soonest, quota left)", got[0])
	}
	if got[1] != "b/later" {
		t.Errorf("smart followed with %q, want b/later", got[1])
	}
}

// TestWindowOrderingLeavesAWindowlessComboAlone pins that a combo whose members
// carry no windows is served exactly as it is today, so a strategy that cannot
// see anything changes nothing.
func TestWindowOrderingLeavesAWindowlessComboAlone(t *testing.T) {
	members := []string{"a/1", "b/2", "c/3"}
	now := at(0)
	if got := OrderMembersByPace(members, nil, now); !equalStrings(got, members) {
		t.Errorf("pace with no windows reordered %v to %v", members, got)
	}
	if got := OrderMembersBySmart(members, map[string]comboWindow{}, now); !equalStrings(got, members) {
		t.Errorf("smart with no windows reordered %v to %v", members, got)
	}
	// A member with a quota but no known renewal has no window to rank.
	got := OrderMembersByPace(members, map[string]comboWindow{
		"a/1": {Remaining: 500, HasQuota: true},
	}, now)
	if !equalStrings(got, members) {
		t.Errorf("a quota without a renewal reordered %v to %v", members, got)
	}
}

// TestRemainingPerHourPinsTheComparable pins the hour floor: a window renewing
// within the hour is not divided toward zero, which would make it look richest.
func TestRemainingPerHourPinsTheComparable(t *testing.T) {
	now := at(0)
	soon := comboWindow{Remaining: 200, RenewsAt: at(30 * time.Minute), HasQuota: true}
	if got := soon.remainingPerHour(now); got < 200 {
		t.Errorf("a window renewing in 30m read %.2f per hour, want at least 200", got)
	}
	// A window holding more, renewing sooner, is always richer per hour.
	rich := comboWindow{Remaining: 9000, RenewsAt: at(5 * time.Hour), HasQuota: true}
	poor := comboWindow{Remaining: 900, RenewsAt: at(5 * time.Hour), HasQuota: true}
	if rich.remainingPerHour(now) <= poor.remainingPerHour(now) {
		t.Error("a window holding more quota at the same renewal read as poorer")
	}
}

// TestComboWindowForReadsOnlyWhatIsThere pins that a node with no quota, no
// renewal timestamp, and a node with both read as the window they describe.
func TestComboWindowForReadsOnlyWhatIsThere(t *testing.T) {
	now := at(0)
	if w := comboWindowFor(db.ProviderLimits{TokenQuota: 0}, now); w.usable() {
		t.Errorf("a node with no quota read as usable: %+v", w)
	}
	if w := comboWindowFor(db.ProviderLimits{TokenQuota: 1000, ContractExpiresAt: "2026-12-05T18:00:00Z"}, now); !w.usable() || w.Remaining != 1000 {
		t.Errorf("a configured node read as %+v, want remaining 1000 and usable", w)
	}
	// An unparseable timestamp is not a window, not a zero window.
	if w := comboWindowFor(db.ProviderLimits{TokenQuota: 1000, ContractExpiresAt: "not a time"}, now); w.usable() {
		t.Errorf("an unparseable renewal read as usable: %+v", w)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
