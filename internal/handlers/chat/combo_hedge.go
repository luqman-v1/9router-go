package chat

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// comboHedgeDelay is how long the first member of a streaming combo may stay
// silent — no response bytes committed to the client — before the next member
// starts in parallel as a hedge. The first member to commit a byte wins and
// the loser's upstream request is cancelled, closing its connection.
//
// Source: 9router-pro v0.5.109-pro.19 (opt82), COMBO_HEDGE_DELAY_MS = 15s in
// open-sse/config/runtimeConfig.js, raced by open-sse/services/comboHedge.js.
// That is a Pro operator default, not an upstream (decolua/9router) parity
// constant; the changelog fragment names the tag.
var comboHedgeDelay = 15 * time.Second

// comboHedgeDrain bounds how long the turn waits for a cancelled member to
// unwind. Pro caps the same drain at 5s: an upstream that ignores its
// cancellation must not hold the turn open, and its own budget timer still
// ends it in the background.
const comboHedgeDrain = 5 * time.Second

// The slots a raced request can occupy. The undecided state is what leaves the
// gate transparent for a member that never races.
const (
	comboHedgeUndecided = -1
	comboHedgePrimary   = 0
	comboHedgeHedge     = 1
)

// comboHedgeArms reports whether the delayed hedge may run for a member:
// streaming, a next member exists in this pass, and the hedge window fits
// inside the member's first-response budget. That budget is what bounds the
// loser, and Pro arms the race on exactly this condition (combo.js useHedge:
// hedgeDelayMs > 0 && hedgeDelayMs < attemptBudgetMs && a next member
// exists).
func comboHedgeArms(isStream bool, i, members int, budget time.Duration) bool {
	return isStream && i+1 < members && budget > 0 && comboHedgeDelay < budget
}

// comboHedgeRace is the first-byte-wins seam the two raced members write
// through. It relays the first bytes to the client, cancels the other
// member's upstream request at once, and drops every later byte from the
// loser, so exactly one member's stream reaches the client.
type comboHedgeRace struct {
	mu            sync.Mutex
	base          http.ResponseWriter
	winner        int
	armed         bool
	launched      bool
	started       bool
	cancelPrimary context.CancelFunc
	cancelHedge   context.CancelFunc
	done          chan struct{}
	// Per-member header maps: the two forward chains set headers
	// concurrently, and one shared map (the base's) is a data race. The
	// winner's map is copied into the base under mu when it claims the gate;
	// the loser's headers never reach the client.
	primaryHeader http.Header
	hedgeHeader   http.Header
	headersCopied bool
}

func newComboHedgeRace(base http.ResponseWriter, cancelPrimary context.CancelFunc) *comboHedgeRace {
	return &comboHedgeRace{
		base:          base,
		winner:        comboHedgeUndecided,
		cancelPrimary: cancelPrimary,
		done:          make(chan struct{}),
		primaryHeader: make(http.Header),
		hedgeHeader:   make(http.Header),
	}
}

// comboHedgeMember is one raced member's view of the gate. Each member writes
// through its own face, so the gate can tell the winner from the loser.
type comboHedgeMember struct {
	race   *comboHedgeRace
	member int
}

// memberHeader hands each raced member its own header map, the same shape
// comboResponseTimeout uses for its candidates.
func (r *comboHedgeRace) memberHeader(member int) http.Header {
	if member == comboHedgeHedge {
		return r.hedgeHeader
	}
	return r.primaryHeader
}

// copyHeadersLocked relays the winning member's headers into the base response
// before the first byte is written; r.mu must be held.
func (r *comboHedgeRace) copyHeadersLocked(member int) {
	base := r.base.Header()
	for key, values := range r.memberHeader(member) {
		base[key] = values
	}
}

func (m comboHedgeMember) Header() http.Header { return m.race.memberHeader(m.member) }

func (m comboHedgeMember) WriteHeader(code int) {
	if m.race.claim(m.member) {
		m.race.base.WriteHeader(code)
	}
}

func (m comboHedgeMember) Write(b []byte) (int, error) {
	if !m.race.claim(m.member) {
		// The loser's bytes are dropped, never relayed.
		return len(b), nil
	}
	return m.race.base.Write(b)
}

func (m comboHedgeMember) Flush() {
	// A flush is not a byte, so it must not decide the race.
	if f, ok := m.race.base.(http.Flusher); ok {
		f.Flush()
	}
}

// claim reports whether member may write. The first member to claim wins, the
// other member's upstream request is cancelled immediately, and every later
// write from the loser is swallowed. The winner's headers are copied into the
// base at the claim, so a member that never calls WriteHeader (an SSE chain
// that goes straight to the first byte) still commits them exactly once.
func (r *comboHedgeRace) claim(member int) bool {
	r.mu.Lock()
	transitioned := false
	if r.winner == comboHedgeUndecided {
		r.winner = member
		transitioned = true
	}
	won := r.winner == member
	if won && !r.headersCopied {
		r.copyHeadersLocked(member)
		r.headersCopied = true
	}
	r.mu.Unlock()
	if transitioned {
		r.cancelOther(member)
	}
	return won
}

func (r *comboHedgeRace) cancelOther(member int) {
	r.mu.Lock()
	cancel := r.cancelHedge
	if member == comboHedgeHedge {
		cancel = r.cancelPrimary
	}
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// primaryWriter is the face the member already in flight writes through.
func (r *comboHedgeRace) primaryWriter() http.ResponseWriter {
	return comboHedgeMember{race: r, member: comboHedgePrimary}
}

// hedgeWriter is the face the hedged member writes through.
func (r *comboHedgeRace) hedgeWriter() http.ResponseWriter {
	return comboHedgeMember{race: r, member: comboHedgeHedge}
}

// arm starts the hedge: it waits out the delay, then runs the next member
// under its own budget. A member that answers first cancels this one before
// its request is even sent.
func (r *comboHedgeRace) arm(parent context.Context, budget time.Duration, run func(context.Context)) {
	r.mu.Lock()
	if r.armed {
		r.mu.Unlock()
		return
	}
	r.armed = true
	r.launched = true
	ctx, cancel := context.WithCancel(parent)
	r.cancelHedge = cancel
	r.mu.Unlock()
	go r.hedge(ctx, budget, run)
}

func (r *comboHedgeRace) hedge(ctx context.Context, budget time.Duration, run func(context.Context)) {
	defer close(r.done)
	defer r.cancelHedgeFn()
	select {
	case <-time.After(comboHedgeDelay):
	case <-ctx.Done():
		return
	}
	r.mu.Lock()
	r.started = true
	r.mu.Unlock()
	// The loser carries its own budget, started when it starts: the hedge
	// window is spent waiting, not generating.
	budgetCtx, budgetCancel := context.WithTimeout(ctx, budget)
	defer budgetCancel()
	run(budgetCtx)
}

// settle ends the race from the candidate's side and reports whether the next
// member was actually spent, so the caller can skip it instead of sending the
// same request twice. A hedge still inside its delay window has sent nothing,
// so it is cancelled at once and the entry advances as usual — Pro's
// raceWithHedge returns the same way once every started member has settled.
// One that did start is waited for, because it may still answer the client,
// and its own budget bounds that wait.
func (r *comboHedgeRace) settle() bool {
	r.mu.Lock()
	launched, started := r.launched, r.started
	r.mu.Unlock()
	if !launched {
		return false
	}
	r.cancelHedgeFn()
	select {
	case <-r.done:
		return started
	case <-time.After(comboHedgeDrain):
		// The loser is unwinding slowly: treat it as spent rather than risk a
		// second request beside a live one.
		return true
	}
}

// stop is the deferred counterpart of settle for the paths that leave the
// entry early: whatever the race still runs is cancelled and waited for.
func (r *comboHedgeRace) stop() {
	r.mu.Lock()
	launched := r.launched
	r.mu.Unlock()
	if !launched {
		return
	}
	r.cancelHedgeFn()
	select {
	case <-r.done:
	case <-time.After(comboHedgeDrain):
	}
}

// abort ends a race that must not run: a custom JSON node is a business call
// whose operation may not be repeated, so a second member may never be sent
// beside it.
func (r *comboHedgeRace) abort() {
	r.cancelHedgeFn()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armed = false
	if r.winner == comboHedgeUndecided {
		r.winner = comboHedgePrimary
	}
}

func (r *comboHedgeRace) isArmed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.armed
}

// wonByHedge reports that the hedged member answered first: the client
// already has its stream, so this candidate's output is discarded and nothing
// it did may cool an account — it never served a byte.
func (r *comboHedgeRace) wonByHedge() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.winner == comboHedgeHedge
}

func (r *comboHedgeRace) cancelHedgeFn() {
	r.mu.Lock()
	cancel := r.cancelHedge
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
