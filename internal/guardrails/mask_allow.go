package guardrails

import "context"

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
