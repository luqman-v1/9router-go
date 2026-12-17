package semanticcache

import (
	"context"
	"time"

	"9router/proxy/internal/translator"
)

type cachedReqKey struct{}

type steerKey struct{}

// WithSteer attaches the request-level provider-routing steer (the
// canonical provider-preferences bytes) to context. It rides the context
// rather than the OpenAIRequest because the steer is a 9router-go client
// hint, not a wire field: carrying it on the request struct would leak it
// into translation and accounting. Every cache key must include it — two
// requests that differ only in the steer can be served by different
// providers, so one key would answer a client from the provider it
// excluded.
func WithSteer(ctx context.Context, steer []byte) context.Context {
	if len(steer) == 0 {
		return ctx
	}
	return context.WithValue(ctx, steerKey{}, steer)
}

// steerFromContext returns the steer set by WithSteer, or nil.
func steerFromContext(ctx context.Context) []byte {
	if steer, ok := ctx.Value(steerKey{}).([]byte); ok {
		return steer
	}
	return nil
}

// WithCachedRequest attaches an OpenAIRequest to context for later cache storage.
func WithCachedRequest(ctx context.Context, req *translator.OpenAIRequest) context.Context {
	return context.WithValue(ctx, cachedReqKey{}, req)
}

// CachedRequestFromContext retrieves the cached OpenAIRequest from context.
func CachedRequestFromContext(ctx context.Context) *translator.OpenAIRequest {
	if req, ok := ctx.Value(cachedReqKey{}).(*translator.OpenAIRequest); ok {
		return req
	}
	return nil
}

// CacheControl carries the per-request cache controls (#2687) parsed from
// headers: bypass (LiteLLM no-cache) and force-refresh (Portkey) both force a
// lookup miss while the fresh answer still stores; NoStore (LiteLLM no-store)
// skips the store; TTL narrows the entry lifetime and the entry age a request
// accepts; Namespace segments the key per caller. Controls may only narrow
// what the operator's global config allows, never extend it.
type CacheControl struct {
	Bypass       bool
	ForceRefresh bool
	NoStore      bool
	TTL          time.Duration
	Namespace    string
}

type cacheControlKey struct{}

// WithCacheControl attaches the request's cache controls to context. A zero
// CacheControl adds nothing, so header-less requests keep their historical
// behaviour and keys.
func WithCacheControl(ctx context.Context, cc CacheControl) context.Context {
	if cc == (CacheControl{}) {
		return ctx
	}
	return context.WithValue(ctx, cacheControlKey{}, cc)
}

// CacheControlFromContext returns the request's cache controls, or the zero
// value when none were attached.
func CacheControlFromContext(ctx context.Context) CacheControl {
	if cc, ok := ctx.Value(cacheControlKey{}).(CacheControl); ok {
		return cc
	}
	return CacheControl{}
}
