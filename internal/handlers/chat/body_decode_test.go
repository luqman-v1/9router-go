package chat

import (
	"bytes"
	"context"
	jsonv2 "encoding/json/v2"
	"testing"

	"9router/proxy/internal/translator"
)

func countDecodedBodies(t *testing.T) *int {
	t.Helper()
	orig := unmarshalChatBody
	n := 0
	unmarshalChatBody = func(data []byte, v any) error {
		n++
		return orig(data, v)
	}
	t.Cleanup(func() { unmarshalChatBody = orig })
	return &n
}

// The request path decodes the body once: the capability scan borrows that
// decode read-only, the single-model rewrite takes it, and the outbound
// filter takes the re-stashed rewrite map. This is the duplicate decode
// removed — origin/main decoded the same MB-class body three times here.
func TestChatBodyDecodedOnceForScanRewriteAndFilter(t *testing.T) {
	decodes := countDecodedBodies(t)

	body := mbClassChatBody()
	ctx := withChatBodyDecode(context.Background(), body)

	caps := DetectRequiredCapabilitiesMap(peekChatBodyDecode(ctx, body))
	if !caps["tools"] {
		t.Fatal("tools capability not detected on the borrowed decode")
	}

	// The rewrite takes the very map the scan read: pointer identity is the
	// proof there was exactly one decode.
	m, ok := takeChatBodyDecode(ctx, body)
	if !ok || m == nil {
		t.Fatal("single-model rewrite did not take the shared decode")
	}
	m["model"] = "openai/gpt-4o"
	out, err := jsonv2.Marshal(m, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	ctx = withChatBodyDecodeMap(ctx, out, m)

	fm, ok := takeChatBodyDecode(ctx, out)
	if !ok || fm == nil {
		t.Fatal("outbound filter did not take the re-stashed rewrite map")
	}
	filtered, filterErr := translator.FilterToOpenAIFormatJSONMap(fm, translator.FilterOptions{})
	if filterErr != nil {
		t.Fatalf("filter over shared decode: %v", filterErr)
	}
	filtered = takeOrKeep(filtered, fm, out)

	// A second filter take must fail: the map was handed out once.
	if _, ok := takeChatBodyDecode(ctx, out); ok {
		t.Fatal("the shared decode was handed out twice")
	}
	_ = filtered

	if *decodes != 1 {
		t.Fatalf("request body decoded %d times, want 1", *decodes)
	}
}

func takeOrKeep(filtered []byte, m map[string]any, body []byte) []byte {
	if filtered != nil {
		return filtered
	}
	return body
}

// The filter over the request path's map must produce exactly the bytes the
// plain decode path produces — same wire, one less decode.
func TestFilterOverSharedDecodeMatchesPlainDecode(t *testing.T) {
	bodies := map[string]string{
		"unchanged": `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		"changed":   `{"model":"m","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"secret"},{"type":"text","text":"answer"}]},{"role":"user","content":"hi"}]}`,
	}
	opts := translator.FilterOptions{StrictReasoningRemoving: true}
	for name, raw := range bodies {
		t.Run(name, func(t *testing.T) {
			body := []byte(raw)
			want, err := translator.FilterToOpenAIFormatJSON(body, opts)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := jsonv2.Unmarshal(body, &m); err != nil {
				t.Fatal(err)
			}
			got, err := translator.FilterToOpenAIFormatJSONMap(m, opts)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil {
				got = body // unchanged: the caller keeps the bytes it offered
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("wire mismatch:\n got %s\nwant %s", got, want)
			}
		})
	}
}

// A stage that rewrites the bytes must invalidate the holder, and the decode
// must be handed out at most once.
func TestChatBodyDecodeInvalidation(t *testing.T) {
	body := mbClassChatBody()
	ctx := withChatBodyDecode(context.Background(), body)
	if peekChatBodyDecode(ctx, body) == nil {
		t.Fatal("holder missing on install")
	}
	rewritten := append(append([]byte{}, body...), ' ')
	if m := peekChatBodyDecode(ctx, rewritten); m != nil {
		t.Fatal("stale holder survived a byte rewrite")
	}
	if _, ok := takeChatBodyDecode(ctx, body); !ok {
		t.Fatal("take failed on matching bytes")
	}
	if _, ok := takeChatBodyDecode(ctx, body); ok {
		t.Fatal("the decode was handed out twice")
	}
	// A body that does not decode installs no holder: the bytes stay
	// authoritative and each stage reports its own error as before.
	bad := withChatBodyDecode(context.Background(), []byte("{"))
	if _, ok := ctx.Value(chatBodyDecodeKey{}).(*chatBodyDecode); !ok {
		t.Fatal("holder type sanity")
	}
	if peekChatBodyDecode(bad, []byte("{")) != nil {
		t.Fatal("undecodable body installed a holder")
	}
	// A null body decodes to a nil map with no error: no holder, and the
	// per-stage decodes behave exactly as they did alone.
	nullCtx := withChatBodyDecode(context.Background(), []byte("null"))
	if peekChatBodyDecode(nullCtx, []byte("null")) != nil {
		t.Fatal("null body installed a usable holder")
	}
}

// #3177: re-stashing reuses the existing holder slot instead of pinning the
// old map in a parent context.valueCtx, and releaseChatBodyDecode drops both
// map and byte-slice references before the long upstream relay phase.
func TestChatBodyDecodeReleaseClearsHolderAndReusesSlot(t *testing.T) {
	body1 := []byte(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`)
	body2 := []byte(`{"model":"m2","messages":[{"role":"user","content":"hi"}]}`)

	ctx := withChatBodyDecode(context.Background(), body1)
	holder1, ok := ctx.Value(chatBodyDecodeKey{}).(*chatBodyDecode)
	if !ok || holder1 == nil || holder1.m == nil || holder1.bytes == nil {
		t.Fatal("initial holder missing map or bytes")
	}

	m2 := map[string]any{"model": "m2"}
	ctx2 := withChatBodyDecodeMap(ctx, body2, m2)
	holder2, ok := ctx2.Value(chatBodyDecodeKey{}).(*chatBodyDecode)
	if !ok || holder2 != holder1 {
		t.Fatal("withChatBodyDecodeMap should reuse the existing holder slot instead of wrapping a new one")
	}
	if !bytes.Equal(holder2.bytes, body2) || holder2.m["model"] != "m2" {
		t.Fatal("reused holder was not updated with the new body/map")
	}

	releaseChatBodyDecode(ctx2)
	if holder1.m != nil || holder1.bytes != nil {
		t.Fatalf("releaseChatBodyDecode left references pinned: m=%v bytes=%v", holder1.m != nil, holder1.bytes != nil)
	}
	if peekChatBodyDecode(ctx2, body2) != nil {
		t.Fatal("peek succeeded after releaseChatBodyDecode")
	}
	// Release on a context without a holder must be a safe no-op.
	releaseChatBodyDecode(context.Background())
}

// The capability scan over the borrowed decode must match the standalone
// byte-level scan on every shape it understands.
func TestDetectRequiredCapabilitiesMapMatchesBytesScan(t *testing.T) {
	bodies := [][]byte{
		mbClassChatBody(),
		[]byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]}]}`),
		[]byte(`{"model":"m","tools":[{"name":"t","input_schema":{}}],"messages":[{"role":"user","content":"hi"}]}`),
		[]byte(`{"model":"m","input":[{"role":"user","content":[{"type":"input_file","file_url":"https://x/y.pdf"}]}]}`),
		[]byte(`{"model":"m","messages":[{"role":"user","content":"data:audio/wav;base64,AAA"}]}`),
		[]byte(`{"model":"m"}`),
		[]byte(`not json`),
	}
	for i, body := range bodies {
		want := DetectRequiredCapabilities(body)
		var m map[string]any
		_ = jsonv2.Unmarshal(body, &m)
		got := DetectRequiredCapabilitiesMap(m)
		if len(want) != len(got) {
			t.Fatalf("body %d: caps mismatch: got %v want %v", i, got, want)
		}
		for k := range want {
			if !got[k] {
				t.Fatalf("body %d: missing capability %q", i, k)
			}
		}
	}
}
