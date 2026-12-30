package budget

import (
	"sync"
	"time"
)

var sessionIdleEvictTTL = 24 * time.Hour

var (
	sessMu    sync.Mutex
	sessState = map[string]*sessionUsage{}
)

type sessionUsage struct {
	Micros     int64
	Iterations int
	LastActive time.Time
}

// SessionDim is the dimension one session budget measures: the key's raw key
// and the session id, the pair the gate reads. It joins KeyDim, TagDim and
// ModelDim in the reservation registry, so an in-flight request's estimate is
// visible to the next one's check.
func SessionDim(rawKey, session string) string {
	return "session\x1f" + rawKey + "\x1f" + session
}

// SessionUsage is one session's measured consumption: the settled spend in
// USD micros and the admitted iteration count.
type SessionUsage struct {
	Micros     int64
	Iterations int
}

// SessionUsageFor reads one session's counters. An unknown session reads as
// zero — the same "no history" answer SpendFor gives a key with no ledger
// rows — and so does a pair idle past the eviction TTL: its window is over.
func SessionUsageFor(rawKey, session string) SessionUsage {
	if rawKey == "" || session == "" {
		return SessionUsage{}
	}
	sessMu.Lock()
	defer sessMu.Unlock()
	now := time.Now()
	sessPruneLocked(now)
	if s, ok := sessState[SessionDim(rawKey, session)]; ok {
		return SessionUsage{Micros: s.Micros, Iterations: s.Iterations}
	}
	return SessionUsage{}
}

// ChargeSession adds one served request's settled cost to the session's
// counter. A non-positive charge is ignored — a free turn protects nothing —
// and a pair idle past the TTL starts a fresh window.
func ChargeSession(rawKey, session string, micros int64) {
	if rawKey == "" || session == "" || micros <= 0 {
		return
	}
	sessMu.Lock()
	defer sessMu.Unlock()
	now := time.Now()
	sessPruneLocked(now)
	k := SessionDim(rawKey, session)
	s, ok := sessState[k]
	if !ok {
		s = &sessionUsage{}
		sessState[k] = s
	}
	s.Micros += micros
	s.LastActive = now
}

// AdmitSessionIteration checks the session's iteration ceiling and charges
// one iteration in the same critical section, so two concurrent requests of
// one loop cannot both read "one left" and both take it. It reports false
// when the session is already at or past max, leaving the counter untouched
// so the refusal is stable under retries. max <= 0 arms nothing and admits.
func AdmitSessionIteration(rawKey, session string, max int) bool {
	if rawKey == "" || session == "" || max <= 0 {
		return true
	}
	sessMu.Lock()
	defer sessMu.Unlock()
	now := time.Now()
	sessPruneLocked(now)
	k := SessionDim(rawKey, session)
	s, ok := sessState[k]
	if !ok {
		s = &sessionUsage{}
		sessState[k] = s
	}
	if s.Iterations >= max {
		return false
	}
	s.Iterations++
	s.LastActive = now
	return true
}

func sessPruneLocked(now time.Time) {
	for k, s := range sessState {
		if now.Sub(s.LastActive) >= sessionIdleEvictTTL {
			delete(sessState, k)
		}
	}
}
