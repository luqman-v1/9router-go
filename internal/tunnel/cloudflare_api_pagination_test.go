package tunnel

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestListAllPages_StopsOnEmptyResultAndMissingResultInfo(t *testing.T) {
	t.Run("empty result with total_count zero stops after first page", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			fmt.Fprint(w, `{"success":true,"errors":[],"result":[],"result_info":{"page":1,"per_page":100,"total_count":0}}`)
		}))
		defer srv.Close()

		orig := cloudflareAPIBase
		cloudflareAPIBase = srv.URL
		t.Cleanup(func() { cloudflareAPIBase = orig })

		var tunnels []struct {
			ID string `json:"id"`
		}
		if err := listAllPages(context.Background(), "tok", "/accounts/a1/cfd_tunnel?is_deleted=false", &tunnels); err != nil {
			t.Fatalf("listAllPages: %v", err)
		}
		if got := requests.Load(); got != 1 {
			t.Fatalf("made %d requests for an empty list, want 1", got)
		}
	})

	t.Run("response without result_info stops after first page without duplicating items", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			fmt.Fprint(w, `{"success":true,"errors":[],"result":[{"id":"z1"}]}`)
		}))
		defer srv.Close()

		orig := cloudflareAPIBase
		cloudflareAPIBase = srv.URL
		t.Cleanup(func() { cloudflareAPIBase = orig })

		var zones []struct {
			ID string `json:"id"`
		}
		if err := listAllPages(context.Background(), "tok", "/zones", &zones); err != nil {
			t.Fatalf("listAllPages: %v", err)
		}
		if got := requests.Load(); got != 1 {
			t.Fatalf("made %d requests without result_info, want 1", got)
		}
		if len(zones) != 1 {
			t.Fatalf("len(zones) = %d, want 1 (must not duplicate page across 100 iterations)", len(zones))
		}
	})
}
