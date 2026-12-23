package budget

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	// resZero counts active holds, so the common case — nothing in flight —
	// answers HeldMicros without taking the lock on a hot path.
	resZero  atomic.Int64
	resMu    sync.Mutex
	resNext  int64
	resHolds = map[int64]*reservationHold{}
	resDims  = map[string]int64{}
)

type reservationHold struct {
	dims   []string
	micros int64
}

// KeyDim is the dimension the key budget measures: the raw client key, the
// same attribution SpendFor reads the ledger with.
func KeyDim(rawKey string) string { return "key\x1f" + rawKey }

// TagDim is the dimension one tag budget measures: the key's raw key and the
// normalized tag, the pair CheckTag reads.
func TagDim(rawKey, tag string) string { return "tag\x1f" + rawKey + "\x1f" + tag }

// ModelDim is the dimension the model budget measures, canonical over the
// model's ledger spellings (sorted, joined) so a hold recorded from one
// spelling order is the same entry the gate reads from another.
func ModelDim(rawKey string, models []string) string {
	ordered := slices.Clone(models)
	slices.Sort(ordered)
	return "model\x1f" + rawKey + "\x1f" + strings.Join(ordered, "\x1f")
}

// HeldMicros reports the total in-flight hold recorded on one dimension.
func HeldMicros(dim string) int64 {
	if resZero.Load() == 0 {
		return 0
	}
	resMu.Lock()
	defer resMu.Unlock()
	return resDims[dim]
}

// Reserve records a hold of micros against every dim and returns its id; 0
// means nothing was held. A non-positive hold is not recorded: the estimate
// prices at zero and there is nothing to protect.
func Reserve(dims []string, micros int64) int64 {
	if micros <= 0 || len(dims) == 0 {
		return 0
	}
	resMu.Lock()
	defer resMu.Unlock()
	resNext++
	id := resNext
	resHolds[id] = &reservationHold{dims: slices.Clone(dims), micros: micros}
	for _, dim := range dims {
		resDims[dim] += micros
	}
	resZero.Add(1)
	return id
}

// Settle releases the hold and returns what it held. Idempotent: an unknown
// id is a no-op, so the handler's release-on-return backstop and any explicit
// settle cannot double-release.
func Settle(id int64) int64 {
	if id == 0 {
		return 0
	}
	resMu.Lock()
	defer resMu.Unlock()
	hold, ok := resHolds[id]
	if !ok {
		return 0
	}
	delete(resHolds, id)
	for _, dim := range hold.dims {
		resDims[dim] -= hold.micros
		if resDims[dim] <= 0 {
			delete(resDims, dim)
		}
	}
	resZero.Add(-1)
	return hold.micros
}
