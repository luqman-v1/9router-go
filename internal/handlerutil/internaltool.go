package handlerutil

import "context"

type internalToolContextKey struct{}

var internalToolKeyVal = internalToolContextKey{}

// WithInternalTool marks ctx as an in-process tool execution.
func WithInternalTool(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, internalToolKeyVal, true)
}

// IsInternalTool reports whether ctx belongs to a gateway-executed tool call.
// The media lane uses it to skip the API-key access gate: the caller already
// passed that gate on the chat request, and the synthesized request carries no
// credential of its own.
func IsInternalTool(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(internalToolKeyVal).(bool)
	return v
}
