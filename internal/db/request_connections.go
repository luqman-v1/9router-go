package db

import (
	"context"
	"strconv"
	"sync"

	"9router/proxy/internal/models"
)

type requestConnectionsKey struct{}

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
