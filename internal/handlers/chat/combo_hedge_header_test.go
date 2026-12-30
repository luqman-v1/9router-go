package chat

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
)

// Both raced members used to write headers through one shared map: Header()
// handed each member the base writer's map, so the hedged member's forward
// chain mutated the same http.Header the primary's chain was mutating — a data
// race — and the loser's headers landed on the committed response. Each member
// now owns a header map that is copied into the base under the race mutex only
// after it claims the gate (the comboResponseTimeout shape).
func TestComboHedgeMemberHeadersDoNotShareBaseMap(t *testing.T) {
	rec := httptest.NewRecorder()
	race := newComboHedgeRace(rec, nil)

	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, member := range []int{comboHedgePrimary, comboHedgeHedge} {
		wg.Add(1)
		go func(member int) {
			defer wg.Done()
			w := race.primaryWriter()
			if member == comboHedgeHedge {
				w = race.hedgeWriter()
			}
			<-start
			w.Header().Set("X-Hedge-Member", strconv.Itoa(member))
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"member " + strconv.Itoa(member) + "\"}}]}\n\n"))
		}(member)
	}
	close(start)
	wg.Wait()

	winner := rec.Header().Get("X-Hedge-Member")
	if winner != "0" && winner != "1" {
		t.Fatalf("committed response is missing the winner's header, got X-Hedge-Member=%q", winner)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("committed response lost Content-Type, got %q", got)
	}
}

// The loser's headers must never reach the client: only the member that claims
// the gate copies its headers into the base response.
func TestComboHedgeLoserHeadersNeverReachBase(t *testing.T) {
	rec := httptest.NewRecorder()
	race := newComboHedgeRace(rec, nil)

	primary := race.primaryWriter()
	primary.Header().Set("X-Hedge-Member", "0")
	primary.WriteHeader(http.StatusOK)
	if _, err := primary.Write([]byte("data: primary\n\n")); err != nil {
		t.Fatalf("primary write failed: %v", err)
	}

	hedge := race.hedgeWriter()
	hedge.Header().Set("X-Hedge-Member", "1")
	hedge.Header().Set("X-Loser-Only", "leak")
	hedge.WriteHeader(http.StatusOK)
	_, _ = hedge.Write([]byte("data: hedge\n\n"))

	if got := rec.Header().Get("X-Hedge-Member"); got != "0" {
		t.Fatalf("loser header leaked onto the committed response: X-Hedge-Member=%q", got)
	}
	if got := rec.Header().Get("X-Loser-Only"); got != "" {
		t.Fatalf("loser-only header leaked onto the committed response: %q", got)
	}
	if got := rec.Body.String(); got != "data: primary\n\n" {
		t.Fatalf("the gate relayed %q, want %q", got, "data: primary\n\n")
	}
}
