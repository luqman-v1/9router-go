package chat

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpstreamBodyBounds_QoderLiveCatalogRejectsOversizedResponse(t *testing.T) {
	const testCap int64 = 128
	oversized := bytes.Repeat([]byte("X"), int(testCap+32))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(oversized)
	}))
	defer ts.Close()

	origCap := liveCatalogMaxResponse
	liveCatalogMaxResponse = testCap
	t.Cleanup(func() { liveCatalogMaxResponse = origCap })

	doer := qoderLiveDoer()
	status, data, err := doer(context.Background(), http.MethodGet, ts.URL, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "exceeded size limit") {
		t.Fatalf("qoderLiveDoer() = (%d, len=%d, err=%v), want size limit error", status, len(data), err)
	}
	if data != nil {
		t.Fatalf("expected nil body on over-cap rejection, got %d bytes", len(data))
	}
}

func TestUpstreamBodyBounds_AntigravityProjectDefaultsPositive(t *testing.T) {
	if antigravityProjectMaxResponse <= 0 || changelogMaxResponse <= 0 || liveCatalogMaxResponse <= 0 {
		t.Fatalf("caps must be positive: project=%d changelog=%d catalog=%d",
			antigravityProjectMaxResponse, changelogMaxResponse, liveCatalogMaxResponse)
	}
}
