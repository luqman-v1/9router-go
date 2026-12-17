package schedule

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MatchesCron ports OmniRoute src/lib/jobs/cronMatch.ts: a dependency-free
// 5-field cron matcher (minute hour day-of-month month day-of-week),
// evaluated against local server time. It only answers "is `t` inside the
// window this expression describes" — the caller (the registry tick) decides
// when to ask.
//
// Day-of-week follows the issue #2708 contract (Vixie): 0-7, where 0 and 7
// are both Sunday. OmniRoute's matcher accepts 0-6 only; this is the
// deliberate widening recorded in the changelog fragment.
//
// An unparseable expression always returns false rather than panicking: a
// malformed schedule silently never fires, it never crashes the tick.

type cronField struct {
	min, max int
	// wrapAt folds one value onto min (day-of-week: 7 -> 0, Vixie Sunday).
	wrapAt int
}

var cronFields = [5]cronField{
	{min: 0, max: 59},           // minute
	{min: 0, max: 23},           // hour
	{min: 1, max: 31},           // day of month
	{min: 1, max: 12},           // month
	{min: 0, max: 7, wrapAt: 7}, // day of week, 0 and 7 = Sunday
}

// cronPartRe matches one comma-separated part: `*`, a range `a-b` or a single
// value, each with an optional `/step`. Same shape as cronMatch.ts's
// `^(\*|\d+-\d+|\d+)(?:\/(\d+))?$`.
var cronPartRe = regexp.MustCompile(`^(\*|\d+-\d+|\d+)(?:/(\d+))?$`)

func parseCronField(field string, f cronField) (map[int]bool, bool) {
	values := map[int]bool{}
	for _, part := range strings.Split(field, ",") {
		m := cronPartRe.FindStringSubmatch(part)
		if m == nil {
			return nil, false
		}
		step := 1
		if m[2] != "" {
			s, err := strconv.Atoi(m[2])
			if err != nil || s <= 0 {
				return nil, false
			}
			step = s
		}
		start, end := f.min, f.max
		if m[1] != "*" {
			if strings.Contains(m[1], "-") {
				bounds := strings.SplitN(m[1], "-", 2)
				a, errA := strconv.Atoi(bounds[0])
				b, errB := strconv.Atoi(bounds[1])
				if errA != nil || errB != nil || a > b {
					return nil, false
				}
				start, end = a, b
			} else {
				n, err := strconv.Atoi(m[1])
				if err != nil {
					return nil, false
				}
				start, end = n, n
				// Vixie `a/n`: start at a and step to the field max, the
				// way the issue #2708 contract reads the step form. (OmniRoute's
				// matcher degenerates this to {a}; deliberate divergence.)
				if step > 1 {
					end = f.max
				}
			}
		}
		if start < f.min || end > f.max {
			return nil, false
		}
		for v := start; v <= end; v += step {
			if f.wrapAt > 0 && v == f.wrapAt {
				values[f.min] = true
			} else {
				values[v] = true
			}
		}
	}
	return values, len(values) > 0
}

// MatchesCron reports whether t falls inside the window described by expr.
func MatchesCron(expr string, t time.Time) bool {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false
	}
	parsed := make([]map[int]bool, 5)
	for i, f := range fields {
		values, ok := parseCronField(f, cronFields[i])
		if !ok {
			return false
		}
		parsed[i] = values
	}
	if !parsed[0][t.Minute()] {
		return false
	}
	if !parsed[1][t.Hour()] {
		return false
	}
	if !parsed[3][int(t.Month())] {
		return false
	}

	// Standard cron semantics: when BOTH day-of-month and day-of-week are
	// restricted (not "*"), a date matching either one is sufficient (OR).
	// When only one is restricted, that one alone must match. The 7->0 fold
	// collapses Sunday's two spellings into one set entry, so the universe
	// the set size is compared against stays 7 days.
	domRestricted := len(parsed[2]) < cronFields[2].max-cronFields[2].min+1
	dowRestricted := len(parsed[4]) < 7
	domMatch := parsed[2][t.Day()]
	dowMatch := parsed[4][int(t.Weekday())]

	if domRestricted && dowRestricted {
		return domMatch || dowMatch
	}
	if domRestricted {
		return domMatch
	}
	if dowRestricted {
		return dowMatch
	}
	return true
}
