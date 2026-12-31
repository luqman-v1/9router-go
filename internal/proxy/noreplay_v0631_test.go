package proxy

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type stubTransport struct {
	calls int
	fn    func(req *http.Request) (*http.Response, error)
}

func (t *stubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.calls++
	return t.fn(req)
}

func okResp() *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: http.Header{}}
}

// Upstream decolua/9router 804f7fb2: a billable creation POST is sent once.
// An ambiguous proxy transport failure must NOT replay direct; a failure
// that proves the request never left (proxy CONNECT refusal) still may.
func TestFallbackNoReplayV0631(t *testing.T) {
	ambiguous := &stubTransport{fn: func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("Post \"https://example.invalid/v1/videos/generations\": EOF")
	}}
	direct := &stubTransport{fn: func(req *http.Request) (*http.Response, error) { return okResp(), nil }}
	ft := &FallbackTransport{Base: ambiguous, Direct: direct}
	req, _ := http.NewRequestWithContext(WithNoReplay(t.Context()), "POST", "https://example.invalid/v1/videos/generations", strings.NewReader("{}"))
	if _, err := ft.RoundTrip(req); err == nil {
		t.Fatal("ambiguous failure under noReplay must surface as error")
	}
	if direct.calls != 0 {
		t.Errorf("direct replayed %d times, want 0", direct.calls)
	}

	refused := &stubTransport{fn: func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("proxyconnect tcp: dial tcp 127.0.0.1:8080: connect: connection refused")
	}}
	direct2 := &stubTransport{fn: func(req *http.Request) (*http.Response, error) { return okResp(), nil }}
	ft2 := &FallbackTransport{Base: refused, Direct: direct2}
	req2, _ := http.NewRequestWithContext(WithNoReplay(t.Context()), "POST", "https://example.invalid/v1/videos/generations", strings.NewReader("{}"))
	resp, err := ft2.RoundTrip(req2)
	if err != nil {
		t.Fatalf("proven-unsent proxy failure should fall back direct, got %v", err)
	}
	if resp.StatusCode != 200 || direct2.calls != 1 {
		t.Errorf("direct calls = %d status = %d, want 1/200", direct2.calls, resp.StatusCode)
	}
}
