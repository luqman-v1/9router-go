package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type trackingReadCloser struct {
	io.ReadCloser
	closes atomic.Int32
}

func (t *trackingReadCloser) Close() error {
	t.closes.Add(1)
	return t.ReadCloser.Close()
}

type trackingRoundTripper struct {
	base   http.RoundTripper
	mu     sync.Mutex
	bodies []*trackingReadCloser
}

func (rt *trackingRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := rt.base.RoundTrip(r)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	if strings.HasSuffix(r.URL.Path, "/v1/chat/completions") {
		tb := &trackingReadCloser{ReadCloser: resp.Body}
		resp.Body = tb
		rt.mu.Lock()
		rt.bodies = append(rt.bodies, tb)
		rt.mu.Unlock()
	}
	return resp, nil
}

func TestFreePiOwnershipRetryClosesBothBodiesOnce(t *testing.T) {
	var (
		mu    sync.Mutex
		calls int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/v1/chat/completions") {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			_, _ = io.WriteString(w, freePiOwnershipRefusalBody)
			return
		}
		_, _ = io.WriteString(w, freePiJSONCompletion)
	}))
	defer srv.Close()

	baseRT := srv.Client().Transport
	if baseRT == nil {
		baseRT = http.DefaultTransport
	}
	rt := &trackingRoundTripper{base: baseRT}

	req := freePiTestRequest(t, srv, freePiTestToken("user_body_close"), nil, false)
	req.Client = &http.Client{Transport: rt}
	rec := httptest.NewRecorder()

	if err := ForwardFreePi(rec, req); err != nil {
		t.Fatalf("ForwardFreePi: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	rt.mu.Lock()
	bodies := append([]*trackingReadCloser(nil), rt.bodies...)
	rt.mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("captured %d chat response bodies, want 2", len(bodies))
	}
	if got := bodies[0].closes.Load(); got != 1 {
		t.Errorf("first response body closed %d time(s), want 1", got)
	}
	if got := bodies[1].closes.Load(); got != 1 {
		t.Errorf("retry response body closed %d time(s), want 1", got)
	}
}
