package budget

import (
	"context"
	"fmt"
	"math"
	"time"
)

// Team budget cadence (issue #2676): the 1d/7d/30d shared windows a team
// spends against. Unlike the per-key periods above, a team window is anchored
// at the instant the budget was enabled — not a calendar boundary — and rolls
// by whole durations from there, so editing the cap mid-window never restarts
// the window. The reset instant lives on the team row; this file only shapes
// the interval and reads it forward.

// TeamDurations are the accepted team budget durations, in the shape the
// teams table stores.
var TeamDurations = []string{"1d", "7d", "30d"}

// teamDurationMillis maps a duration to its window length in milliseconds.
var teamDurationMillis = map[string]int64{
	"1d":  24 * 60 * 60 * 1000,
	"7d":  7 * 24 * 60 * 60 * 1000,
	"30d": 30 * 24 * 60 * 60 * 1000,
}

// TeamDurationMillis reports the length of a team budget window and whether
// the duration is one the engine knows.
func TeamDurationMillis(d string) (int64, bool) {
	ms, ok := teamDurationMillis[d]
	return ms, ok
}

// ResolveTeamWindow maps a team's anchored reset instant and duration onto
// the window that covers now, advancing the reset by whole windows when it
// has passed. The returned Window.Since/Until are millisecond ISO strings in
// the teams table's own shape; the caller reformats them to the ledger's
// second-precision RFC3339 before a string comparison against ledger rows
// (db.SpendForTeamSince does this). ok is false when the duration is unknown
// or the reset instant is unparseable — the caller reports that rather than
// silently reading an unbounded window.
func ResolveTeamWindow(duration, resetAt string, now time.Time) (Window, bool) {
	durMs, ok := teamDurationMillis[duration]
	if !ok {
		return Window{}, false
	}
	reset, err := time.Parse(time.RFC3339, resetAt)
	if err != nil {
		return Window{}, false
	}
	// Go's integer division truncates toward zero; the floor keeps a future
	// reset from rolling (same rule as db.AdvanceTeamBudgetWindow).
	diff := now.UTC().UnixMilli() - reset.UTC().UnixMilli()
	shift := diff/durMs + 1
	if diff%durMs != 0 && diff < 0 {
		shift--
	}
	if shift <= 0 {
		// now is still inside the anchored window: the reset has not passed.
		return Window{
			Since:   reset.Add(time.Duration(-durMs) * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z"),
			Until:   reset.UTC().Format("2006-01-02T15:04:05.000Z"),
			ResetAt: reset,
		}, true
	}
	nextReset := reset.Add(time.Duration(shift*durMs) * time.Millisecond)
	return Window{
		Since:   nextReset.Add(time.Duration(-durMs) * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z"),
		Until:   nextReset.UTC().Format("2006-01-02T15:04:05.000Z"),
		ResetAt: nextReset,
	}, true
}

// TeamLimits is a team's shared budget. The team budget has one axis — USD
// cost, upstream's maxBudgetUsd — and no token ceiling.
type TeamLimits struct {
	LimitMicros int64
}

// Armed reports whether a team budget is configured.
func (l TeamLimits) Armed() bool { return l.LimitMicros > 0 }

// USDToMicros converts a USD amount to integer micros, saturating rather
// than overflowing an int64 on an absurd cap.
func USDToMicros(usd float64) int64 {
	if math.IsNaN(usd) || usd <= 0 {
		return 0
	}
	m := usd * 1_000_000
	if m >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Round(m))
}

// TeamReader is the team-level ledger read. *db.Repo satisfies it.
type TeamReader interface {
	SpendForTeamSince(ctx context.Context, teamID, since, until string) (Spend, error)
}

// TeamAssessment is the operator's view of one team's shared budget.
type TeamAssessment struct {
	Spend           Spend
	RemainingMicros int64
	Status          Status
	// Exceeded is true when the shared cap is spent — the state the wire
	// path would refuse on if team enforcement is wired in later.
	Exceeded    bool
	WindowStart string
	ResetAt     string
}

// AssessTeam measures a team's shared spend in its current window. A team
// with no budget armed returns an empty assessment without a read; a read
// failure is an error, not a zero, for the same reason Assess refuses to
// swallow one: the operator would rather see "could not read" than a fake
// fresh window.
func AssessTeam(ctx context.Context, r TeamReader, teamID string, limits TeamLimits, w Window) (TeamAssessment, error) {
	out := TeamAssessment{
		WindowStart: w.Since,
		ResetAt:     w.ResetAt.UTC().Format(time.RFC3339),
	}
	if !limits.Armed() {
		out.Status = StatusOK
		return out, nil
	}
	spend, err := r.SpendForTeamSince(ctx, teamID, w.Since, w.Until)
	if err != nil {
		return out, fmt.Errorf("assess team %s: %w", teamID, err)
	}
	out.Spend = spend
	out.RemainingMicros = limits.LimitMicros - spend.Micros
	if out.RemainingMicros < 0 {
		out.RemainingMicros = 0
	}
	if spend.Micros >= limits.LimitMicros {
		out.Status = StatusExhausted
		out.Exceeded = true
	} else {
		out.Status = StatusOK
	}
	return out, nil
}
