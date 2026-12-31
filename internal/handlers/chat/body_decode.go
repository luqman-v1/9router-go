package chat

import (
	"bytes"
	"context"

	json "9router/proxy/internal/fastjson"
)

// chatBodyDecodeKey marks the per-request decoded-body holder on the context.
type chatBodyDecodeKey struct{}

// chatBodyDecode holds the one decoded form of a request body. The request
// path decodes the same body up to three times per attempt on origin/main
// (capability scan, single-model rewrite, outbound OpenAI filter); the holder
// lets those stages share one decode. Two rules keep it sound:
//
//   - The decode is handed out at most once, because every consumer mutates
//     the map (a rewrite, a filter). peek lends it read-only; take transfers
//     ownership and empties the holder.
//   - The holder is stale the moment a stage rewrites the bytes: the next
//     peek/take compares the bytes it is offered against the ones that were
//     decoded and falls back to a fresh decode on any difference.
type chatBodyDecode struct {
	bytes []byte
	m     map[string]any
}

// unmarshalChatBody is the decode seam for the holder. Tests swap it to count
// how many times the request path decodes one body.
var unmarshalChatBody = json.Unmarshal

// withChatBodyDecode decodes body once and puts the result on ctx. A body
// that does not decode installs no holder: the bytes stay authoritative and
// every stage reports its own error exactly as it did decoding alone (the
// handler's struct decode rejects a malformed body before this runs anyway).
func withChatBodyDecode(ctx context.Context, body []byte) context.Context {
	var m map[string]any
	if err := unmarshalChatBody(body, &m); err != nil {
		return ctx
	}
	return withChatBodyDecodeMap(ctx, body, m)
}

// withChatBodyDecodeMap installs an existing decode for body, replacing any
// earlier holder. The single-model rewrite uses it to re-stash the map it
// just mutated alongside the bytes it marshaled, so the outbound filter can
// still take that decode instead of paying its own. The caller must own m
// and must not touch it afterwards.
func withChatBodyDecodeMap(ctx context.Context, body []byte, m map[string]any) context.Context {
	if m == nil {
		return ctx
	}
	// Reuse any existing holder on ctx so a re-stash (e.g. after single-model
	// rewrite) overwrites the old map/bytes instead of pinning them in a parent
	// context.valueCtx for the entire streaming relay lifetime.
	if d, ok := ctx.Value(chatBodyDecodeKey{}).(*chatBodyDecode); ok && d != nil {
		d.bytes = body
		d.m = m
		return ctx
	}
	return context.WithValue(ctx, chatBodyDecodeKey{}, &chatBodyDecode{bytes: body, m: m})
}

// releaseChatBodyDecode drops the holder's references to the decoded map and
// raw body slice so GC can reclaim them before the long upstream relay phase.
func releaseChatBodyDecode(ctx context.Context) {
	if d, ok := ctx.Value(chatBodyDecodeKey{}).(*chatBodyDecode); ok && d != nil {
		d.bytes = nil
		d.m = nil
	}
}

// peekChatBodyDecode lends the decoded body for read-only use, or nil when
// there is no holder, its bytes no longer match body, or take already
// consumed it. The map stays in the holder: a later stage still owns it.
func peekChatBodyDecode(ctx context.Context, body []byte) map[string]any {
	d, ok := ctx.Value(chatBodyDecodeKey{}).(*chatBodyDecode)
	if !ok || d == nil || d.m == nil || !bytes.Equal(d.bytes, body) {
		return nil
	}
	return d.m
}

// takeChatBodyDecode transfers ownership of the decoded body to the caller,
// which may mutate it. The bool is false when there is nothing valid to
// hand out — no holder, bytes changed since the decode, or a previous take —
// and the caller must decode for itself.
func takeChatBodyDecode(ctx context.Context, body []byte) (map[string]any, bool) {
	m := peekChatBodyDecode(ctx, body)
	if m == nil {
		return nil, false
	}
	d, _ := ctx.Value(chatBodyDecodeKey{}).(*chatBodyDecode)
	d.bytes = nil
	d.m = nil
	return m, true
}
