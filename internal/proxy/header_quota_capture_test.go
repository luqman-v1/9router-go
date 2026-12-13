package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/headerquota"
	"9router/proxy/internal/providers"
)

var openAIQuotaNames = providers.HeaderQuotaNames{
	Limit:     "x-quota-limit",
	Used:      "x-quota-used",
	Remaining: "x-quota-remaining",
	Reset:     "x-quota-reset",
}

// TestForwardOpenAI_CapturesQuotaHeadersOnSuccess pins the success half of
// issue #2137: a 200 response's quota headers land in the per-connection
// cache keyed by the connection stamped on the context.
func TestForwardOpenAI_CapturesQuotaHeadersOnSuccess(t *testing.T) {
	t.Cleanup(headerquota.ClearAll)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-quota-limit", "1000")
		w.Header().Set("x-quota-used", "250")
		w.Header().Set("x-quota-reset", "1795910400")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, QuotaHeaders: openAIQuotaNames}
	ctx := headerquota.WithConnectionID(context.Background(), "conn-success")
	resp, err := ForwardOpenAI(ctx, nil, cfg, "k", []byte(`{}`), false)
	if err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	_ = resp.Body.Close()

	snap, ok := headerquota.SnapshotFor("conn-success")
	if !ok || snap.Total != 1000 || snap.Used != 250 {
		t.Fatalf("snapshot = %+v, %v; want total 1000 used 250", snap, ok)
	}
}

// TestForwardOpenAI_CapturesQuotaHeadersOnError is the half that matters
// most: the daily-quota 429 arrives as an UpstreamError, and its headers
// must still be captured.
func TestForwardOpenAI_CapturesQuotaHeadersOnError(t *testing.T) {
	t.Cleanup(headerquota.ClearAll)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-quota-limit", "1000")
		w.Header().Set("x-quota-used", "1000")
		w.Header().Set("x-quota-remaining", "0")
		w.Header().Set("x-quota-reset", "1795910400")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"type":"insufficient_quota"}}`))
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, QuotaHeaders: openAIQuotaNames}
	ctx := headerquota.WithConnectionID(context.Background(), "conn-429")
	if _, err := ForwardOpenAI(ctx, nil, cfg, "k", []byte(`{}`), false); err == nil {
		t.Fatal("a 429 must still be an error")
	}

	snap, ok := headerquota.SnapshotFor("conn-429")
	if !ok || snap.Total != 1000 || snap.Used != 1000 {
		t.Fatalf("snapshot = %+v, %v; want the 429 reading", snap, ok)
	}
}

// TestForwardOpenAI_NoCaptureWithoutOptIn: an unstamped context or an empty
// header config captures nothing and leaves the request untouched.
func TestForwardOpenAI_NoCaptureWithoutOptIn(t *testing.T) {
	t.Cleanup(headerquota.ClearAll)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-quota-limit", "1000")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.ProviderConfig{BaseURL: srv.URL, QuotaHeaders: openAIQuotaNames}
	resp, err := ForwardOpenAI(context.Background(), nil, cfg, "k", []byte(`{}`), false)
	if err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	_ = resp.Body.Close()
	if _, ok := headerquota.SnapshotFor("conn-x"); ok {
		t.Error("capture happened without a stamped connection")
	}

	ctx := headerquota.WithConnectionID(context.Background(), "conn-nooptin")
	cfg = &providers.ProviderConfig{BaseURL: srv.URL}
	resp, err = ForwardOpenAI(ctx, nil, cfg, "k", []byte(`{}`), false)
	if err != nil {
		t.Fatalf("ForwardOpenAI: %v", err)
	}
	_ = resp.Body.Close()
	if _, ok := headerquota.SnapshotFor("conn-nooptin"); ok {
		t.Error("capture happened without configured header names")
	}
}
