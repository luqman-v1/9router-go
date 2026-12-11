package headerquota

import (
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

var megaNames = HeaderQuotaNames{
	Limit:     "x-quota-limit",
	Used:      "x-quota-used",
	Remaining: "x-quota-remaining",
	Reset:     "x-quota-reset",
}

func quotaHeader(limit, used, remaining, reset string) http.Header {
	h := http.Header{}
	set := func(name, v string) {
		if v != "" {
			h.Set(name, v)
		}
	}
	set("x-quota-limit", limit)
	set("x-quota-used", used)
	set("x-quota-remaining", remaining)
	set("x-quota-reset", reset)
	return h
}

func TestParseCompleteSet(t *testing.T) {
	now := time.Unix(1795000000, 0).UTC()
	got, ok := Parse(quotaHeader("100000000", "37412880", "62587120", "1795910400"), megaNames, Snapshot{}, now)
	if !ok {
		t.Fatal("complete set must parse")
	}
	if !got.HasTotal || got.Total != 100000000 {
		t.Errorf("total = %v (has %v), want 100000000", got.Total, got.HasTotal)
	}
	if !got.HasUsed || got.Used != 37412880 {
		t.Errorf("used = %v (has %v), want 37412880", got.Used, got.HasUsed)
	}
	wantReset := time.Unix(1795910400, 0).UTC().Format(time.RFC3339)
	if got.ResetAt != wantReset {
		t.Errorf("resetAt = %q, want %q", got.ResetAt, wantReset)
	}
	if !got.UpdatedAt.Equal(now) {
		t.Errorf("updatedAt = %v, want %v", got.UpdatedAt, now)
	}
}

// TestParsePartialSetKeepsWhatWasThere pins the issue's rule: a partial set
// must not be treated as a complete quota. Only the sent fields move.
func TestParsePartialSetKeepsWhatWasThere(t *testing.T) {
	prev := Snapshot{Used: 40, Total: 100, HasUsed: true, HasTotal: true, ResetAt: "2026-12-11T00:00:00Z"}
	now := time.Unix(1795000000, 0).UTC()

	got, ok := Parse(quotaHeader("", "55", "", ""), megaNames, prev, now)
	if !ok {
		t.Fatal("one usable header must still parse")
	}
	if got.Used != 55 || got.Total != 100 {
		t.Errorf("used/total = %v/%v, want 55/100 (total kept)", got.Used, got.Total)
	}
	if got.ResetAt != prev.ResetAt {
		t.Errorf("resetAt = %q, want the previous %q", got.ResetAt, prev.ResetAt)
	}

	// A response with nothing but a reset for the SAME window moves only the
	// reset; a different window is covered by TestParseNewWindowDropsOldCounters.
	got, ok = Parse(quotaHeader("", "", "", prev.ResetAt), megaNames, prev, now)
	if !ok {
		t.Fatal("reset alone must parse")
	}
	if got.Used != prev.Used || got.Total != prev.Total {
		t.Errorf("counters changed on a same-window reset-only response: %+v", got)
	}
}

// TestParseNewWindowDropsOldCounters: when the reset moves, the previous
// used/total belong to the old window and must not be spliced into the new.
func TestParseNewWindowDropsOldCounters(t *testing.T) {
	prev := Snapshot{Used: 99, Total: 100, HasUsed: true, HasTotal: true, ResetAt: "2026-12-10T00:00:00Z"}
	got, ok := Parse(quotaHeader("", "", "", "1795910400"), megaNames, prev, time.Now())
	if !ok {
		t.Fatal("reset must parse")
	}
	if got.HasUsed || got.HasTotal {
		t.Errorf("old window counters survived a rollover: %+v", got)
	}
	if got.ResetAt == prev.ResetAt {
		t.Error("resetAt did not move")
	}

	// A reset-only response for the SAME window keeps the reading.
	now := time.Unix(1795000000, 0).UTC()
	got, ok = Parse(quotaHeader("", "", "", prev.ResetAt), megaNames, prev, now)
	if !ok || got.Used != prev.Used || got.Total != prev.Total {
		t.Errorf("same-window reset-only changed counters: %+v", got)
	}
}

func TestParseMalformedValuesAreIgnored(t *testing.T) {
	cases := []struct{ name, limit, used, remaining, reset string }{
		{"non-numeric", "abc", "", "", ""},
		{"negative", "-5", "", "", ""},
		{"nan", "NaN", "", "", ""},
		{"inf", "Inf", "", "", ""},
		{"blank", " ", "", "", ""},
		{"garbage reset", "", "", "", "not-a-date"},
	}
	for _, c := range cases {
		got, ok := Parse(quotaHeader(c.limit, c.used, c.remaining, c.reset), megaNames, Snapshot{}, time.Now())
		if ok {
			t.Errorf("%s: malformed-only headers parsed as %+v", c.name, got)
		}
	}
}

// TestParseUsedAndRemainingWithoutLimit: total reconstructs from the pair.
func TestParseUsedAndRemainingWithoutLimit(t *testing.T) {
	got, ok := Parse(quotaHeader("", "40", "60", ""), megaNames, Snapshot{}, time.Now())
	if !ok {
		t.Fatal("used+remaining must parse")
	}
	if got.Total != 100 || got.Used != 40 {
		t.Errorf("used/total = %v/%v, want 40/100", got.Used, got.Total)
	}
}

func TestParseNoHeaderNamesConfiguredIsNoop(t *testing.T) {
	if _, ok := Parse(quotaHeader("1", "1", "1", "1"), HeaderQuotaNames{}, Snapshot{}, time.Now()); ok {
		t.Error("empty names must capture nothing")
	}
	if _, ok := Parse(nil, megaNames, Snapshot{}, time.Now()); ok {
		t.Error("nil header must capture nothing")
	}
}

func TestParseResetInMillis(t *testing.T) {
	got, ok := Parse(quotaHeader("", "", "", "1795910400000"), megaNames, Snapshot{}, time.Now())
	if !ok {
		t.Fatal("millis reset must parse")
	}
	if got.ResetAt != time.Unix(1795910400, 0).UTC().Format(time.RFC3339) {
		t.Errorf("resetAt = %q", got.ResetAt)
	}
}

func TestSnapshotFresh(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	future := now.Add(12 * time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)

	if !(Snapshot{Used: 1, Total: 10, HasUsed: true, HasTotal: true, ResetAt: future, UpdatedAt: now}).Fresh(now) {
		t.Error("complete reading in its window must be fresh")
	}
	if (Snapshot{Used: 1, Total: 10, HasUsed: true, HasTotal: true, ResetAt: past, UpdatedAt: now}).Fresh(now) {
		t.Error("reading past its reset must not be fresh")
	}
	if (Snapshot{Used: 1, Total: 10, HasUsed: true, HasTotal: true, UpdatedAt: now.Add(-25 * time.Hour)}).Fresh(now) {
		t.Error("a day-old reading with no reset must not be fresh")
	}
	if (Snapshot{Total: 10, HasTotal: true, UpdatedAt: now}).Fresh(now) {
		t.Error("a partial reading (no used) must not be fresh")
	}
}

func TestUpdateAndSnapshotFor(t *testing.T) {
	t.Cleanup(ClearAll)
	Update("conn-1", quotaHeader("100", "25", "", ""), megaNames)
	snap, ok := SnapshotFor("conn-1")
	if !ok || snap.Total != 100 || snap.Used != 25 {
		t.Fatalf("SnapshotFor = %+v, %v", snap, ok)
	}
	// A malformed follow-up keeps the last good reading.
	Update("conn-1", quotaHeader("bad", "", "", ""), megaNames)
	snap, _ = SnapshotFor("conn-1")
	if snap.Total != 100 {
		t.Errorf("malformed response overwrote the reading: %+v", snap)
	}
	Clear("conn-1")
	if _, ok := SnapshotFor("conn-1"); ok {
		t.Error("Clear did not drop the reading")
	}
}

func TestResolveNamesPSDOverrideWins(t *testing.T) {
	cfg := &providers.ProviderConfig{QuotaHeaders: megaNames}
	psd := map[string]any{"quotaHeaders": map[string]any{"limit": "x-custom-limit"}}
	got := ResolveNames(cfg, psd)
	if got.Limit != "x-custom-limit" || got.Used != "" {
		t.Errorf("override = %+v, want only the custom limit", got)
	}
	if got := ResolveNames(cfg, nil); got != megaNames {
		t.Errorf("without an override the preset must win: %+v", got)
	}
	if got := ResolveNames(&providers.ProviderConfig{}, nil); got.Enabled() {
		t.Errorf("no preset and no override must stay disabled: %+v", got)
	}
}

func TestWithConnectionIDRoundTrip(t *testing.T) {
	ctx := WithConnectionID(t.Context(), "conn-9")
	if got := ConnectionIDFromContext(ctx); got != "conn-9" {
		t.Errorf("connection id = %q", got)
	}
	if got := ConnectionIDFromContext(WithConnectionID(t.Context(), " ")); got != "" {
		t.Errorf("blank id must stamp nothing, got %q", got)
	}
	if got := ConnectionIDFromContext(t.Context()); got != "" {
		t.Errorf("unstamped ctx = %q", got)
	}
}
