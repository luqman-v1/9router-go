package semanticcache

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/translator"
)

func TestSemanticCache_ExactMatch(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 10,
	}, nil)

	ctx := context.Background()
	req := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: "Hello world"},
		},
	}

	// 1. Initial lookup should miss
	if _, _, hit := cache.Lookup(ctx, req); hit {
		t.Fatal("expected cache miss on empty cache")
	}

	// 2. Store response
	respBody := []byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"Hi there"}}]}`)
	if err := cache.Store(ctx, req, respBody, "application/json"); err != nil {
		t.Fatalf("Store failed: %v", err)
	}

	// 3. Lookup should hit
	entry, score, hit := cache.Lookup(ctx, req)
	if !hit {
		t.Fatal("expected cache hit after Store")
	}
	if score != 1.0 {
		t.Errorf("expected score 1.0, got %f", score)
	}
	if string(entry.ResponseBody) != string(respBody) {
		t.Errorf("expected %s, got %s", respBody, entry.ResponseBody)
	}

	// 4. Modifying returned ResponseBody should not mutate stored cache (bytes.Clone check)
	entry.ResponseBody[0] = 'X'
	entry2, _, _ := cache.Lookup(ctx, req)
	if entry2.ResponseBody[0] == 'X' {
		t.Fatal("cache returned mutable reference instead of cloned bytes")
	}
}

func TestSemanticCache_TenantIsolation(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 10,
	}, nil)

	req := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: "Private data query"},
		},
	}

	ctxUserA := handlerutil.WithSessionID(context.Background(), "user-a")
	ctxUserB := handlerutil.WithSessionID(context.Background(), "user-b")

	respA := []byte(`{"id":"chatcmpl-a","content":"User A secret"}`)
	_ = cache.Store(ctxUserA, req, respA, "application/json")

	// User A should hit
	if _, _, hit := cache.Lookup(ctxUserA, req); !hit {
		t.Fatal("User A should hit own cache")
	}

	// User B should miss (strict tenant isolation)
	if _, _, hit := cache.Lookup(ctxUserB, req); hit {
		t.Fatal("User B must NOT see User A's cached response")
	}
}

func TestSemanticCache_StreamBypass(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 10,
	}, nil)

	ctx := context.Background()
	req := &translator.OpenAIRequest{
		Model:  "gpt-4o",
		Stream: true,
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: "Stream query"},
		},
	}

	// Store should be ignored
	_ = cache.Store(ctx, req, []byte("stream response"), "application/json")
	if cache.Len() != 0 {
		t.Fatalf("expected stream request not to be stored, len=%d", cache.Len())
	}

	// Lookup should be ignored
	if _, _, hit := cache.Lookup(ctx, req); hit {
		t.Fatal("expected stream lookup to be bypassed")
	}
}

func TestSemanticCache_TTLExpiration(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        30 * time.Millisecond,
		MaxEntries: 10,
	}, nil)

	ctx := context.Background()
	req := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: "Expiring query"},
		},
	}

	_ = cache.Store(ctx, req, []byte("data"), "application/json")
	if _, _, hit := cache.Lookup(ctx, req); !hit {
		t.Fatal("expected immediate hit")
	}

	time.Sleep(50 * time.Millisecond)
	if _, _, hit := cache.Lookup(ctx, req); hit {
		t.Fatal("expected cache miss after TTL expiry")
	}
}

func TestSemanticCache_LRUEviction(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 2,
	}, nil)

	ctx := context.Background()
	req1 := &translator.OpenAIRequest{Model: "gpt-4o", Messages: []translator.OpenAIMessage{{Role: "user", Content: "q1"}}}
	req2 := &translator.OpenAIRequest{Model: "gpt-4o", Messages: []translator.OpenAIMessage{{Role: "user", Content: "q2"}}}
	req3 := &translator.OpenAIRequest{Model: "gpt-4o", Messages: []translator.OpenAIMessage{{Role: "user", Content: "q3"}}}

	_ = cache.Store(ctx, req1, []byte("r1"), "application/json")
	_ = cache.Store(ctx, req2, []byte("r2"), "application/json")

	// Access req1 to make req2 the oldest
	_, _, _ = cache.Lookup(ctx, req1)

	// Add req3, should evict req2
	_ = cache.Store(ctx, req3, []byte("r3"), "application/json")

	if _, _, hit := cache.Lookup(ctx, req1); !hit {
		t.Fatal("req1 should still be present")
	}
	if _, _, hit := cache.Lookup(ctx, req2); hit {
		t.Fatal("req2 should have been evicted by LRU")
	}
	if _, _, hit := cache.Lookup(ctx, req3); !hit {
		t.Fatal("req3 should be present")
	}
}

func TestSemanticCache_ConcurrentParallelAccess(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 100,
	}, nil)

	const goroutines = 50
	const iterations = 50
	var wg sync.WaitGroup
	wg.Add(goroutines * 2)

	// Concurrent writers
	for i := range goroutines {
		go func(id int) {
			defer wg.Done()
			for j := range iterations {
				req := &translator.OpenAIRequest{
					Model: "gpt-4o",
					Messages: []translator.OpenAIMessage{
						{Role: "user", Content: fmt.Sprintf("concurrent query %d", j%10)},
					},
				}
				_ = cache.Store(context.Background(), req, []byte(fmt.Sprintf("resp %d-%d", id, j)), "application/json")
			}
		}(i)
	}

	// Concurrent readers
	for range goroutines {
		go func() {
			defer wg.Done()
			for j := range iterations {
				req := &translator.OpenAIRequest{
					Model: "gpt-4o",
					Messages: []translator.OpenAIMessage{
						{Role: "user", Content: fmt.Sprintf("concurrent query %d", j%10)},
					},
				}
				_, _, _ = cache.Lookup(context.Background(), req)
			}
		}()
	}

	wg.Wait()
	if cache.Len() > 100 {
		t.Fatalf("cache size %d exceeded maxEntries 100", cache.Len())
	}
}

func TestSemanticCache_StatsAndListing(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        1 * time.Hour,
		MaxEntries: 10,
	}, nil)

	ctx := context.Background()
	req1 := &translator.OpenAIRequest{
		Model: "gpt-4o",
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: "hello"},
		},
	}
	req2 := &translator.OpenAIRequest{
		Model: "claude-3-5",
		Messages: []translator.OpenAIMessage{
			{Role: "user", Content: "world"},
		},
	}

	// Initial lookup -> miss
	_, _, found := cache.Lookup(ctx, req1)
	if found {
		t.Fatal("expected miss")
	}
	stats := cache.Stats()
	if stats.Misses != 1 || stats.Hits != 0 {
		t.Fatalf("stats = %+v, want 1 miss, 0 hits", stats)
	}

	// Store response with usage tokens
	respBody := []byte(`{"id":"chatcmpl-1","usage":{"completion_tokens":20,"total_tokens":50}}`)
	if err := cache.Store(ctx, req1, respBody, "application/json"); err != nil {
		t.Fatalf("store err = %v", err)
	}
	if err := cache.Store(ctx, req2, respBody, "application/json"); err != nil {
		t.Fatalf("store req2 err = %v", err)
	}

	// Lookup req1 -> hit
	entry, _, found := cache.Lookup(ctx, req1)
	if !found || entry == nil {
		t.Fatal("expected hit")
	}
	stats = cache.Stats()
	if stats.Hits != 1 || stats.TokensSaved != 50 {
		t.Fatalf("stats = %+v, want 1 hit, 50 tokensSaved", stats)
	}
	if stats.HitRate != "50.0" {
		t.Errorf("hitRate = %s, want 50.0", stats.HitRate)
	}

	// List entries
	entries, total := cache.ListEntries(1, 10, "", "", "created_at", "desc")
	if total != 2 || len(entries) != 2 {
		t.Fatalf("ListEntries total = %d, len = %d, want 2", total, len(entries))
	}

	// Filter by model
	entriesModel, totalModel := cache.ListEntries(1, 10, "", "gpt-4o", "created_at", "desc")
	if totalModel != 1 || len(entriesModel) != 1 || entriesModel[0].Model != "gpt-4o" {
		t.Fatalf("Filter by model failed: %+v", entriesModel)
	}

	// Invalidate by model
	invCount := cache.InvalidateByModel(ctx, "claude-3-5")
	if invCount != 1 {
		t.Fatalf("InvalidateByModel count = %d, want 1", invCount)
	}
	if cache.Len() != 1 {
		t.Fatalf("cache.Len = %d, want 1", cache.Len())
	}

	// Delete single entry
	delOk := cache.DeleteEntry(ctx, entriesModel[0].ID)
	if !delOk {
		t.Fatal("expected DeleteEntry to succeed")
	}
	if cache.Len() != 0 {
		t.Fatalf("cache.Len = %d, want 0", cache.Len())
	}
}

// InvalidateByModelAndPrefix removes only entries matching both filters:
// model is case-insensitive, key prefix is case-sensitive. Passing an empty
// filter leaves that axis unconstrained; passing neither matches everything.
func TestSemanticCache_InvalidateByModelAndPrefix(t *testing.T) {
	ctx := context.Background()
	cache := New(Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 100,
	}, nil)

	put := func(key, model string) {
		if err := cache.store.Put(ctx, key, Entry{
			Key:          key,
			Model:        model,
			ResponseBody: []byte(`{"ok":true}`),
			StoredAt:     time.Now(),
		}); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	put("abcdef", "gpt-4o")
	put("abcghi", "GPT-4o")
	put("defabc", "claude-3-5")

	// Prefix only: matches the two gpt-4o keys sharing "abc" prefix.
	if got := cache.InvalidateByModelAndPrefix(ctx, "", "abc"); got != 2 {
		t.Fatalf("prefix-only invalidate = %d, want 2", got)
	}
	if cache.Len() != 1 {
		t.Fatalf("cache.Len = %d, want 1", cache.Len())
	}

	// Model only (case-insensitive): matches claude-3-5.
	if got := cache.InvalidateByModelAndPrefix(ctx, "CLAUDE-3-5", ""); got != 1 {
		t.Fatalf("model-only invalidate = %d, want 1", got)
	}
	if cache.Len() != 0 {
		t.Fatalf("cache.Len = %d, want 0", cache.Len())
	}

	// Both filters with nothing left to match.
	if got := cache.InvalidateByModelAndPrefix(ctx, "gpt-4o", "abc"); got != 0 {
		t.Fatalf("both-filters invalidate = %d, want 0", got)
	}
}

// entriesSpyStore counts Entries() calls; the body-cloning path a dashboard
// listing must not take.
type entriesSpyStore struct {
	*LRUStore
	entriesCalls int
}

func (s *entriesSpyStore) Entries() []Entry {
	s.entriesCalls++
	return s.LRUStore.Entries()
}

// ListEntries reads only entry metadata, so it must use the store's
// metadata-only path: Entries() clones every ResponseBody under the store
// lock — up to ~512 MB transient at the 1000×512 KiB limits — for a listing
// that never reads a body.
func TestListEntriesUsesMetadataPathWithoutBodyClones(t *testing.T) {
	store := &entriesSpyStore{LRUStore: NewLRUStore(100, time.Hour)}
	cache := New(Config{MaxEntries: 100, TTL: time.Hour}, store)
	body := bytes.Repeat([]byte("x"), 1<<20) // 1 MiB: the clone the old path took
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		key := fmt.Sprintf("key-%d", i)
		err := store.Put(ctx, key, Entry{Key: key, Model: "gpt-4o", ResponseBody: body, StoredAt: time.Now()})
		if err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	entries, total := cache.ListEntries(1, 10, "", "", "created_at", "desc")
	if total != 3 || len(entries) != 3 {
		t.Fatalf("ListEntries total = %d, len = %d, want 3", total, len(entries))
	}
	if store.entriesCalls != 0 {
		t.Errorf("Entries() called %d times during ListEntries; the listing cloned every 1 MiB body", store.entriesCalls)
	}
}

// response_format shapes the completion without touching the prompt, so a
// cached plain-text body must never be served to a json_object request. The
// request is decoded from a real body because the field rides the wire JSON.
func TestSemanticCache_ResponseFormatMustMiss(t *testing.T) {
	cache := New(Config{
		Enabled:    true,
		TTL:        time.Hour,
		MaxEntries: 10,
	}, nil)
	ctx := context.Background()

	plain := &translator.OpenAIRequest{
		Model:    "gpt-4o",
		Messages: []translator.OpenAIMessage{{Role: "user", Content: "hello"}},
	}
	if err := cache.Store(ctx, plain, []byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"Hi"}}]}`), "application/json"); err != nil {
		t.Fatalf("Store: %v", err)
	}

	var withFormat translator.OpenAIRequest
	if err := json.Unmarshal([]byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}],"response_format":{"type":"json_object"}}`), &withFormat); err != nil {
		t.Fatalf("decode response_format request: %v", err)
	}
	if _, _, hit := cache.Lookup(ctx, &withFormat); hit {
		t.Fatal("a response_format request was served the plain request's cached body")
	}
}
