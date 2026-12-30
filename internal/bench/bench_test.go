package bench

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunCountsRequestsAndPercentiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ~5ms of work so latency samples are non-zero.
		time.Sleep(5 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	res, err := Run(context.Background(), Config{
		URL:         srv.URL,
		Concurrency: 8,
		Requests:    40,
		Timeout:     2 * time.Second,
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Total != 40 || res.Success != 40 || res.Failed != 0 {
		t.Fatalf("counts: got %+v, want 40/40/0", res)
	}
	if res.Statuses[http.StatusOK] != 40 {
		t.Fatalf("statuses: got %v, want 200:40", res.Statuses)
	}
	if res.RPS <= 0 {
		t.Fatalf("rps: got %v, want > 0", res.RPS)
	}
	if res.Min <= 0 || res.P50 <= 0 || res.Max < res.P50 {
		t.Fatalf("latency: got min %v p50 %v max %v", res.Min, res.P50, res.Max)
	}
	if !strings.Contains(Report(res), "40 total, 40 ok") {
		t.Fatalf("report missing counts:\n%s", Report(res))
	}
}

func TestRunCountsFailuresByStatusAndTransport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	res, err := Run(context.Background(), Config{URL: srv.URL, Concurrency: 4, Requests: 12})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Total != 12 || res.Success != 0 || res.Failed != 12 {
		t.Fatalf("counts: got %+v, want 12/0/12", res)
	}
	if res.Statuses[http.StatusInternalServerError] != 12 {
		t.Fatalf("statuses: got %v, want 500:12", res.Statuses)
	}
	if res.P50 != 0 {
		t.Fatalf("failed responses must not enter percentiles: got p50 %v", res.P50)
	}

	// An unreachable target is a transport error, not a panic.
	res, err = Run(context.Background(), Config{URL: "http://127.0.0.1:1/unreachable", Requests: 3})
	if err != nil {
		t.Fatalf("unreachable run: %v", err)
	}
	if res.Failed != 3 || res.Statuses[0] != 3 {
		t.Fatalf("transport errors: got failed %d statuses %v", res.Failed, res.Statuses)
	}
}

func TestRunRejectsEmptyTarget(t *testing.T) {
	if _, err := Run(context.Background(), Config{Requests: 1}); err == nil {
		t.Fatal("empty URL must error")
	}
}

func TestOneSendsMethodBodyAndHeaders(t *testing.T) {
	var gotMethod, gotBody, gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotMethod, gotBody, gotHeader = r.Method, string(b), r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := Config{
		URL:      srv.URL,
		Method:   http.MethodPost,
		Body:     []byte(`{"ping":true}`),
		Headers:  map[string]string{"Authorization": "Bearer test"},
		Requests: 1,
	}
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	if gotMethod != http.MethodPost || gotBody != `{"ping":true}` || gotHeader != "Bearer test" {
		t.Fatalf("request: got %s %s %q", gotMethod, gotBody, gotHeader)
	}
}
