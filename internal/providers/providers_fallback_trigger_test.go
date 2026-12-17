package providers

import (
	"net/http"
	"reflect"
	"testing"
)

// TestFallbackTriggerSet pins the per-combo override resolution (issue #2690):
// an empty, absent, blank, or unparseable override resolves to the global
// RetryableStatusCodes map, and a stored list is a full replacement — the
// resolved set contains exactly the listed codes, so a combo may both widen
// (add 400) and narrow (drop 429) the global set.
func TestFallbackTriggerSet(t *testing.T) {
	for _, blank := range []string{"", "[]", "null", "  ", "[400,]", `{"a":1}`} {
		if got := FallbackTriggerSet(blank); !reflect.DeepEqual(got, RetryableStatusCodes) {
			t.Errorf("override %q: want the global map, got %v", blank, got)
		}
	}

	got := FallbackTriggerSet("[400,418]")
	want := map[int]bool{400: true, 418: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("override [400,418] = %v, want %v", got, want)
	}
	// A narrowed set no longer carries the global entries.
	if got := FallbackTriggerSet("[400]"); got[http.StatusTooManyRequests] {
		t.Errorf("override [400] still triggers on 429; want the global codes replaced")
	}
}
