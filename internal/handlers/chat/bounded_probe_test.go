package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The live-catalog lane reads the upstream body through qoderLiveDoer with a
// 4MB cap: an oversized or hostile catalog must come back as a typed error,
// not as a whole-body allocation. Drives the real production doer.
func TestQoderLiveDoerRejectsOversizedCatalogBody(t *testing.T) {
	big := strings.Repeat("x", 5<<20) // 5MB > the 4MB cap
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":["` + big + `"]}`))
	}))
	defer srv.Close()

	status, data, err := qoderLiveDoer()(context.Background(), http.MethodGet, srv.URL, nil, nil)
	if err == nil {
		t.Fatalf("oversized catalog body accepted (%d bytes), want the size-cap error", len(data))
	}
	if !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("error = %v, want the size-cap error", err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want the upstream 200 (the cap, not the status, is what refused)", status)
	}
}

// A normal catalog still passes through with its status and body.
func TestQoderLiveDoerServesNormalCatalogBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":["m1","m2"]}`))
	}))
	defer srv.Close()

	status, data, err := qoderLiveDoer()(context.Background(), http.MethodGet, srv.URL, nil, nil)
	if err != nil {
		t.Fatalf("normal catalog rejected: %v", err)
	}
	if status != http.StatusOK || len(data) == 0 {
		t.Fatalf("status=%d len=%d, want 200 and the body", status, len(data))
	}
}
