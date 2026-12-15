package providers

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestSyncModelCatalog_PricingWithoutLimit(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"priced": map[string]any{"models": map[string]any{
				"priced-model": map[string]any{"cost": map[string]any{"input": 1.25, "output": 2.5, "cache_read": 0.1}},
				"zero-model":   map[string]any{"cost": map[string]any{"input": 0, "output": 0}},
				"no-cost":      map[string]any{},
			}},
		})
	}))
	defer mock.Close()
	base, _ := url.Parse(mock.URL)
	client := &http.Client{Transport: rewriteTransport{base: base}}
	if err := SyncModelCatalog(context.Background(), client, ""); err != nil {
		t.Fatalf("sync: %v", err)
	}
	p, ok := GetCatalogPricing("priced", "priced-model")
	if !ok || p.InputPer1M != 1.25 || p.OutputPer1M != 2.5 || p.CachedPer1M != 0.1 {
		t.Fatalf("priced: %+v ok=%v", p, ok)
	}
	zp, ok := GetCatalogPricing("priced", "zero-model")
	if !ok || zp.InputPer1M != 0 || zp.OutputPer1M != 0 {
		t.Fatalf("zero: %+v ok=%v", zp, ok)
	}
	if _, ok := GetCatalogPricing("priced", "no-cost"); ok {
		t.Fatal("expected absent price for no-cost model")
	}
	// priced model had no limit block; limits stay zero.
	if cw, out := GetCatalogLimits("priced", "priced-model"); cw != 0 || out != 0 {
		t.Fatalf("limits = (%d,%d), want 0,0", cw, out)
	}
}

func TestSyncModelCatalog_FailedRefreshRetainsPrice(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"priced": map[string]any{"models": map[string]any{
				"m": map[string]any{"cost": map[string]any{"input": 3, "output": 4}},
			}},
		})
	}))
	defer mock.Close()
	base, _ := url.Parse(mock.URL)
	client := &http.Client{Transport: rewriteTransport{base: base}}
	if err := SyncModelCatalog(context.Background(), client, ""); err != nil {
		t.Fatal(err)
	}
	// second sync fails (network)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()
	badBase, _ := url.Parse(bad.URL)
	badClient := &http.Client{Transport: rewriteTransport{base: badBase}}
	if err := SyncModelCatalog(context.Background(), badClient, ""); err == nil {
		t.Fatal("expected sync failure")
	}
	p, ok := GetCatalogPricing("priced", "m")
	if !ok || p.InputPer1M != 3 || p.OutputPer1M != 4 {
		t.Fatalf("retained price lost: %+v ok=%v", p, ok)
	}
}

// TestSyncModelCatalog_ExtractsLongContextTier pins the cost.tiers extraction:
// a model with a "context" tier prices its base and exposes the tier, while
// [1m] and the base keep distinct catalog limits (the catalog never strips
// "[1m]").
func TestSyncModelCatalog_ExtractsLongContextTier(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"tier": map[string]any{"models": map[string]any{
				"long-model": map[string]any{
					"cost": map[string]any{
						"input": 2, "output": 10,
						"cache_read": 0.1, "reasoning": 10, "cache_write": 2.5,
						"tiers": []any{
							map[string]any{
								"tier":  map[string]any{"type": "context", "size": 272000},
								"input": 4, "output": 15,
								"cache_read": 0.2, "reasoning": 15, "cache_write": 5,
							},
							// a non-context tier must be skipped
							map[string]any{
								"tier":  map[string]any{"type": "standard", "size": 0},
								"input": 99, "output": 99,
							},
						},
					},
					"limit": map[string]any{"context": 272000, "output": 128},
				},
				"long-model[1m]": map[string]any{
					"cost":  map[string]any{"input": 4, "output": 15},
					"limit": map[string]any{"context": 872000, "output": 128},
				},
			}},
		})
	}))
	defer mock.Close()
	base, _ := url.Parse(mock.URL)
	client := &http.Client{Transport: rewriteTransport{base: base}}
	if err := SyncModelCatalog(context.Background(), client, ""); err != nil {
		t.Fatalf("sync: %v", err)
	}

	p, ok := GetCatalogPricing("tier", "long-model")
	if !ok {
		t.Fatal("long-model not priced")
	}
	if p.InputPer1M != 2 || p.OutputPer1M != 10 {
		t.Errorf("base rates = %+v, want 2/10", p)
	}
	if p.LongContext == nil {
		t.Fatal("long-context tier missing")
	}
	if p.LongContext.Threshold != 272_000 {
		t.Errorf("threshold = %d, want 272000", p.LongContext.Threshold)
	}
	if p.LongContext.InputPer1M != 4 || p.LongContext.OutputPer1M != 15 {
		t.Errorf("tier rates = %+v, want 4/15", p.LongContext)
	}
	if p.LongContext.CachedPer1M != 0.2 || p.LongContext.ReasoningPer1M != 15 || p.LongContext.CacheCreationPer1M != 5 {
		t.Errorf("tier cache rates = %+v, want 0.2/15/5", p.LongContext)
	}

	// The [1m] entry keeps its own, larger context window; limits never drop
	// the "[1m]" suffix.
	cw, out := GetCatalogLimits("tier", "long-model[1m]")
	if cw != 872_000 || out != 128 {
		t.Errorf("[1m] limits = (%d,%d), want (872000,128)", cw, out)
	}
	cw, out = GetCatalogLimits("tier", "long-model")
	if cw != 272_000 || out != 128 {
		t.Errorf("base limits = (%d,%d), want (272000,128)", cw, out)
	}
}
