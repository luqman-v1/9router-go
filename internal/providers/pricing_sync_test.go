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
