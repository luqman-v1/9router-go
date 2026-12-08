package handlerutil

import "context"

// internalToolContextKey marks a request the gateway made for itself: a
// tool call executed on behalf of a model (the hosted-web loop), not a client
// request. Only in-process code can set it; no inbound header is ever read
// into this value, so a client cannot claim it.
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
