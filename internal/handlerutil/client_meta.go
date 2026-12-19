package handlerutil

import "context"

// ClientMeta is the per-request caller attribution the capture middleware
// stamps once and the usage recorders read at log time (issue #2661): the
// real client IP under the same trust rules the blocklist enforces with, and
// the display-only country. IP "unknown" is the capture's own bucket for a
// request whose address could not be resolved; an empty IP means the request
// never passed the capture middleware (internal callers, fixtures) and the
// recorder writes no row rather than guessing.
type ClientMeta struct {
	IP      string
	Country string
}

type clientMetaKey struct{}

// WithClientMeta returns a context carrying the request's client attribution.
func WithClientMeta(ctx context.Context, meta ClientMeta) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, clientMetaKey{}, meta)
}

// ClientMetaFromContext reads the attribution the capture middleware stamped.
// Zero value when absent.
func ClientMetaFromContext(ctx context.Context) ClientMeta {
	if ctx == nil {
		return ClientMeta{}
	}
	if m, ok := ctx.Value(clientMetaKey{}).(ClientMeta); ok {
		return m
	}
	return ClientMeta{}
}
