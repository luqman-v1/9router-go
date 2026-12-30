package semanticcache

import (
	"context"
	"testing"
	"time"

	"9router/proxy/internal/translator"
)

func cacheControlRequest(model, prompt string) *translator.OpenAIRequest {
	return &translator.OpenAIRequest{
		Model:    model,
		Messages: []translator.OpenAIMessage{{Role: "user", Content: prompt}},
	}
}

// bypass and force-refresh both force a lookup miss: the client wants a fresh
// answer, so a hot entry must never be served.
func TestCacheControl_BypassAndForceRefreshForceLookupMiss(t *testing.T) {
	cache := New(Config{Enabled: true, TTL: time.Hour, MaxEntries: 10}, nil)
	req := cacheControlRequest("m", "hello")
	ctx := context.Background()
	if err := cache.Store(ctx, req, []byte(`{"ok":1}`), "application/json"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	for _, cc := range []CacheControl{{Bypass: true}, {ForceRefresh: true}} {
		if _, _, hit := cache.Lookup(WithCacheControl(ctx, cc), req); hit {
			t.Fatalf("Lookup with %+v served a hot entry, want forced miss", cc)
		}
	}
}

// Portkey semantics: force-refresh skips the lookup, not the store. The chat
// handler re-stores the fresh answer through Store, so the entry must land
// even though the request skipped the read.
func TestCacheControl_ForceRefreshStillStores(t *testing.T) {
	cache := New(Config{Enabled: true, TTL: time.Hour, MaxEntries: 10}, nil)
	req := cacheControlRequest("m", "hello")
	ctx := WithCacheControl(context.Background(), CacheControl{ForceRefresh: true})
	if _, _, hit := cache.Lookup(ctx, req); hit {
		t.Fatal("unexpected hit before store")
	}
	if err := cache.Store(ctx, req, []byte(`{"ok":2}`), "application/json"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	entry, _, hit := cache.Lookup(context.Background(), req)
	if !hit || string(entry.ResponseBody) != `{"ok":2}` {
		t.Fatalf("fresh response not stored by the force-refresh request: hit=%v", hit)
	}
}

// no-store is store-side only: the response is not cached, but a lookup still
// runs (and an existing entry is still servable).
func TestCacheControl_NoStoreSkipsStore(t *testing.T) {
	cache := New(Config{Enabled: true, TTL: time.Hour, MaxEntries: 10}, nil)
	req := cacheControlRequest("m", "hello")
	ctx := WithCacheControl(context.Background(), CacheControl{NoStore: true})
	if err := cache.Store(ctx, req, []byte(`{"ok":1}`), "application/json"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	if _, _, hit := cache.Lookup(context.Background(), req); hit {
		t.Fatal("entry stored despite no-store")
	}
	if err := cache.Store(context.Background(), req, []byte(`{"ok":1}`), "application/json"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	if _, _, hit := cache.Lookup(WithCacheControl(context.Background(), CacheControl{NoStore: true}), req); !hit {
		t.Fatal("no-store must not block a lookup")
	}
}

// A per-request TTL narrows the entry's lifetime: a response cached for 50ms
// must go stale long before the operator's global hour.
func TestCacheControl_RequestTTLOverridesEntryLifetime(t *testing.T) {
	cache := New(Config{Enabled: true, TTL: time.Hour, MaxEntries: 10}, nil)
	req := cacheControlRequest("m", "hello")
	ctx := WithCacheControl(context.Background(), CacheControl{TTL: 50 * time.Millisecond})
	if err := cache.Store(ctx, req, []byte(`{"ok":1}`), "application/json"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if _, _, hit := cache.Lookup(context.Background(), req); hit {
		t.Fatal("entry served past its per-request TTL")
	}
}

// Read-side freshness (s-maxage): a request carrying a TTL accepts only
// entries younger than it, even one stored without an override.
func TestCacheControl_RequestTTLLimitsEntryAge(t *testing.T) {
	cache := New(Config{Enabled: true, TTL: time.Hour, MaxEntries: 10}, nil)
	req := cacheControlRequest("m", "hello")
	if err := cache.Store(context.Background(), req, []byte(`{"ok":1}`), "application/json"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	ctx := WithCacheControl(context.Background(), CacheControl{TTL: 30 * time.Millisecond})
	if _, _, hit := cache.Lookup(ctx, req); hit {
		t.Fatal("entry older than the request TTL was served")
	}
}
