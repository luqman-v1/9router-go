package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// stallRT blocks until the request context ends, the way a dial to a
// black-holed upstream does: nothing inside the transport can end it early.
type stallRT struct{}

func (stallRT) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

// TestWithConnectBudget_BoundsTheStack proves the total connect phase is
// bounded. The phases each carry their own bound (dial 30s, proxy CONNECT the
// stdlib's 60s, TLS handshake 10s) and they stack: a request to a dead
// upstream burned the sum before failing.
func TestWithConnectBudget_BoundsTheStack(t *testing.T) {
	budget := 60 * time.Millisecond
	client := &http.Client{Transport: WithConnectBudget(stallRT{}, budget), Timeout: 0}
	req, err := http.NewRequest(http.MethodPost, "https://blackhole.invalid/v1/models", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	start := time.Now()
	_, err = client.Do(req)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context deadline exceeded", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a timeout, not a client-cancel shape", err)
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("err = %v, want a net.Error with Timeout() true", err)
	}
	if elapsed > budget+2*time.Second {
		t.Fatalf("request hung for %v, want the %v connect budget", elapsed, budget)
	}
}

// TestWithConnectBudget_LiftsAfterHeaders pins the bound to the connect phase
// only: RoundTrip returns once response headers arrive, so the deadline is
// cancelled then and a slow body still streams in full.
func TestWithConnectBudget_LiftsAfterHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("data: late\n\n"))
	}))
	defer srv.Close()
	client := &http.Client{Transport: WithConnectBudget(http.DefaultTransport, 150*time.Millisecond), Timeout: 0}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("healthy request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("body read after headers was cut by the connect budget: %v", err)
	}
	if !strings.Contains(string(body), "late") {
		t.Fatalf("body = %q, want the late frame", body)
	}
}

// TestWithConnectBudget_HealthyPathUnchanged is the control: an upstream that
// answers at once is served exactly as an un-wrapped one would serve it.
func TestWithConnectBudget_HealthyPathUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	client := &http.Client{Transport: WithConnectBudget(http.DefaultTransport, time.Minute), Timeout: 0}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("healthy request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "ok" {
		t.Fatalf("body = %q (err %v), want \"ok\"", body, err)
	}
}

// TestWithConnectBudget_SlowHeadersNotCutByConnectBudget pins the boundary
// between connect budget and ResponseHeaderTimeout: once the TCP/TLS connection
// is in hand (GotConn), waiting longer than the connect budget for slow
// non-stream or prefill headers must succeed as long as ResponseHeaderTimeout
// allows it.
func TestWithConnectBudget_SlowHeadersNotCutByConnectBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	base := http.DefaultTransport.(*http.Transport).Clone()
	base.ResponseHeaderTimeout = time.Second
	client := &http.Client{Transport: WithConnectBudget(base, 80*time.Millisecond), Timeout: 0}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("slow response headers cut by connect budget: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "ok" {
		t.Fatalf("body = %q (err %v), want \"ok\"", body, err)
	}
}

// TestWithConnectBudget_KeepsChainWiring guards the registries: the chat
// transport chain is walked by name in unwrapHTTPTransport (proxy discovery)
// and transportWithResponseHeaderTimeout (per-region lanes), and a wrapper
// neither switch knows silently rewires the chain.
func TestWithConnectBudget_KeepsChainWiring(t *testing.T) {
	client := &http.Client{Transport: WithConnectBudget(NewFallbackTransport(NewSafeTransport()), 45*time.Second), Timeout: 0}
	if tr := unwrapHTTPTransport(client.Transport); tr == nil {
		t.Fatal("unwrapHTTPTransport lost the transport under the connect budget wrapper")
	}
	derived := WithResponseHeaderTimeout(client, 30*time.Minute)
	budgeted, ok := derived.Transport.(connectBudgetTransport)
	if !ok {
		t.Fatal("WithResponseHeaderTimeout dropped the connect budget wrapper from a derived lane client")
	}
	if got := budgeted.ConnectBudget(); got != 45*time.Second {
		t.Fatalf("derived lane budget = %v, want 45s", got)
	}
}
