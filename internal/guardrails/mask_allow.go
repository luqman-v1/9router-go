package guardrails

import "context"

// maskAllowCtxKey carries the set of values the inbound tap masked for this
// request. The response tap reads it to leave those values unmasked: a reply
// that echoes one back is a restoration for the agent that sent it, not a
// leak (#2189). A value the provider produced on its own is not in the set
// and is masked as any other.
type maskAllowCtxKey struct{}

// WithMaskAllow records the restore set on the request context.
func WithMaskAllow(ctx context.Context, allow map[string]struct{}) context.Context {
	if ctx == nil || len(allow) == 0 {
		return ctx
	}
	return context.WithValue(ctx, maskAllowCtxKey{}, allow)
}

// MaskAllowFrom returns the recorded restore set, or nil.
func MaskAllowFrom(ctx context.Context) map[string]struct{} {
	if ctx == nil {
		return nil
	}
	m, _ := ctx.Value(maskAllowCtxKey{}).(map[string]struct{})
	return m
}
