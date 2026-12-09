package db

import (
	"context"
	"strconv"
	"sync"

	"9router/proxy/internal/models"
)

// requestConnectionsKey types the context key that carries this request's
// provider-connection memo.
type requestConnectionsKey struct{}

// requestConnectionsHolder memoizes the providerConnections list for one
// request, keyed by (provider, activeOnly) — the only two inputs
// GetProviderConnections takes. Model resolution, the access gate, the
// fallback loop and the connection picker each ask for the same list: one
// bare-model request read the table six times before this holder existed
// (issue #1702). The list is still read fresh on the next request, so a
// connection the dashboard adds, removes or disables between two requests is
// never served stale.
//
// mu guards the map: one request's context is shared across goroutines (the
// fusion panels each run on the request ctx), so two readers can land here
// at once.
type requestConnectionsHolder struct {
	mu    sync.Mutex
	rows  map[string]*memoizedConnections
	avail map[string]bool
}

type memoizedConnections struct {
	conns []*models.ProviderConnection
	// err is memoized too: the same input cannot start succeeding
	// mid-request, and a failed read must not be retried once per helper.
	err error
}

func requestConnectionsCacheKey(provider string, activeOnly bool) string {
	// NUL separates the two fields: no provider id contains it, so
	// ("a\x00b", false) and ("a", true) with provider "b" cannot collide.
	return provider + "\x00" + strconv.FormatBool(activeOnly)
}

// WithRequestConnections returns ctx carrying an empty connections holder:
// the one read every request-path connection lookup goes through.
//
// Installing it twice is a no-op — the second install keeps the holder the
// first one created. A context that never went through one still answers
// correctly: the lookup pays a row read per call, exactly as it did before
// this holder existed.
func WithRequestConnections(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestConnectionsKey{}).(*requestConnectionsHolder); ok {
		return ctx
	}
	return context.WithValue(ctx, requestConnectionsKey{}, &requestConnectionsHolder{
		rows:  map[string]*memoizedConnections{},
		avail: map[string]bool{},
	})
}

// ProviderConnectionsForRequest is GetProviderConnections memoized for the
// request: one read per distinct (provider, activeOnly), fresh next request.
//
// Each caller gets its own slice of shallow struct copies. The chat path
// mutates handed-out connections — the round-robin winner stamps
// LastUsedAt/ConsecutiveUseCount (connections.go) — so a shared pointer
// would let one caller poison what the next caller of the same request sees.
// The underlying fields are value types or read-only pointers, so a struct
// copy is enough; Data (the credential JSON) is an immutable string here.
//
// With no holder installed it behaves like GetProviderConnections for this
// one call.
func (r *Repo) ProviderConnectionsForRequest(ctx context.Context, provider string, activeOnly bool) ([]*models.ProviderConnection, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	holder, ok := ctx.Value(requestConnectionsKey{}).(*requestConnectionsHolder)
	if !ok || holder == nil {
		return r.GetProviderConnections(provider, activeOnly)
	}
	key := requestConnectionsCacheKey(provider, activeOnly)
	holder.mu.Lock()
	memo, hit := holder.rows[key]
	holder.mu.Unlock()
	if !hit {
		conns, err := r.GetProviderConnections(provider, activeOnly)
		holder.mu.Lock()
		memo = &memoizedConnections{conns: conns, err: err}
		holder.rows[key] = memo
		holder.mu.Unlock()
	}
	if memo.err != nil {
		return nil, memo.err
	}
	return cloneConnections(memo.conns), nil
}

// cloneConnections hands out a fresh slice of shallow copies so a caller's
// field replacement never reaches the memo or the next caller.
func cloneConnections(conns []*models.ProviderConnection) []*models.ProviderConnection {
	if conns == nil {
		return nil
	}
	out := make([]*models.ProviderConnection, len(conns))
	for i, c := range conns {
		if c == nil {
			continue
		}
		cp := *c
		out[i] = &cp
	}
	return out
}

// ProviderAvailableForRequest is IsProviderAvailable memoized for the
// request, keyed on (provider, model). The health pre-check runs once per
// combo candidate per pass, so a fallback over one provider's accounts paid
// one availability read per attempt. The answer is a function of the same
// rows the connection memo holds, and a fresh request re-reads it: a lock the
// dashboard writes between two requests is never served stale.
//
// With no holder installed it behaves like IsProviderAvailable for this one
// call, fail-open answer included.
func (r *Repo) ProviderAvailableForRequest(ctx context.Context, provider, model string) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	holder, ok := ctx.Value(requestConnectionsKey{}).(*requestConnectionsHolder)
	if !ok || holder == nil {
		return r.IsProviderAvailable(ctx, provider, model)
	}
	key := provider + "\x00" + model
	holder.mu.Lock()
	avail, hit := holder.avail[key]
	holder.mu.Unlock()
	if hit {
		return avail
	}
	avail = r.IsProviderAvailable(ctx, provider, model)
	holder.mu.Lock()
	holder.avail[key] = avail
	holder.mu.Unlock()
	return avail
}
