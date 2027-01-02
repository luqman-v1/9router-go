package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestRefreshAntigravityQuota_ReturnsIsolatedClone(t *testing.T) {
	connID := "ag-clone-test-conn"
	now := time.Now().UTC()

	agQuotaMu.Lock()
	agQuotaCache[connID] = map[string]AntigravityModelQuota{
		"gemini-3-flash": {RemainingPercentage: 80, ResetAt: now.Add(time.Hour)},
	}
	agLastRefreshAt[connID] = now
	agQuotaMu.Unlock()
	t.Cleanup(func() {
		agQuotaMu.Lock()
		delete(agQuotaCache, connID)
		delete(agLastRefreshAt, connID)
		agQuotaMu.Unlock()
	})

	// Throttle hit path must return a clone so caller mutations do not affect cache.
	got, err := RefreshAntigravityQuota(context.Background(), nil, connID, "tok", "proj")
	if err != nil {
		t.Fatalf("RefreshAntigravityQuota throttle hit: %v", err)
	}
	got["gemini-3-flash"] = AntigravityModelQuota{RemainingPercentage: 0}
	got["caller-only"] = AntigravityModelQuota{RemainingPercentage: 1}

	agQuotaMu.RLock()
	cached := agQuotaCache[connID]["gemini-3-flash"].RemainingPercentage
	_, leaked := agQuotaCache[connID]["caller-only"]
	agQuotaMu.RUnlock()
	if cached != 80 || leaked {
		t.Fatalf("throttle-hit return aliased cache: cached=%v leaked=%v", cached, leaked)
	}

	// Fresh-write path must also return a clone isolated from concurrent BlockAntigravityModelUntil.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.75,"resetTime":"2099-01-01T00:00:00Z"}}}}`))
	}))
	defer srv.Close()
	origBase := antigravityQuotaBaseURL
	antigravityQuotaBaseURL = srv.URL
	t.Cleanup(func() { antigravityQuotaBaseURL = origBase })

	agQuotaMu.Lock()
	delete(agLastRefreshAt, connID)
	agQuotaMu.Unlock()

	fresh, err := RefreshAntigravityQuota(context.Background(), srv.Client(), connID, "tok", "proj")
	if err != nil {
		t.Fatalf("RefreshAntigravityQuota fresh fetch: %v", err)
	}
	fresh["gemini-3-flash"] = AntigravityModelQuota{RemainingPercentage: 12}

	agQuotaMu.RLock()
	cachedFresh := agQuotaCache[connID]["gemini-3-flash"].RemainingPercentage
	agQuotaMu.RUnlock()
	if cachedFresh != 75 {
		t.Fatalf("fresh return aliased cache: cached=%v, want 75", cachedFresh)
	}

	// Concurrent reads of returned clone alongside BlockAntigravityModelUntil must stay race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			m, err := RefreshAntigravityQuota(context.Background(), srv.Client(), connID, "tok", "proj")
			if err != nil {
				t.Errorf("concurrent RefreshAntigravityQuota: %v", err)
				return
			}
			for k, v := range m {
				_ = k
				_ = v.RemainingPercentage
			}
		}()
		go func() {
			defer wg.Done()
			BlockAntigravityModelUntil(connID, "gemini-3-flash", now.Add(time.Minute))
		}()
	}
	wg.Wait()
}
