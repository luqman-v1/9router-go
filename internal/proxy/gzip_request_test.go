package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// withGzipTargetHost points the eligibility gate at an httptest server, the Go
// form of OmniRoute's ANTHROPIC_URL test seam.
func withGzipTargetHost(t *testing.T, rawURL string) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse test server URL: %v", err)
	}
	previousHost, previousPort := gzipTargetHost, gzipAllowLoopbackPort
	gzipTargetHost, gzipAllowLoopbackPort = u.Hostname(), true
	t.Cleanup(func() { gzipTargetHost, gzipAllowLoopbackPort = previousHost, previousPort })
}

// gzipTestServer records what it received and answers with status.
type gzipTestServer struct {
	*httptest.Server
	gotEncoding string
	gotBody     []byte
	gotHeaders  http.Header
	calls       int
}

func newGzipTestServer(t *testing.T, status int, headers map[string]string, body string) *gzipTestServer {
	t.Helper()
	rec := &gzipTestServer{}
	rec.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.calls++
		rec.gotEncoding = r.Header.Get("Content-Encoding")
		rec.gotHeaders = r.Header.Clone()
		rec.gotBody, _ = io.ReadAll(r.Body)
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(rec.Close)
	return rec
}

// bigBody is a JSON body comfortably over the 4096-byte threshold.
func bigBody(t *testing.T) []byte {
	t.Helper()
	pad := strings.Repeat("x", 8192)
	body, err := json.Marshal(map[string]any{"model": "claude-sonnet-4-5", "messages": []any{map[string]any{"role": "user", "content": pad}}})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return body
}

func TestDoRequestWithGzip_compressesLargeAnthropicBody(t *testing.T) {
	ResetGzipLatchForTest()
	srv := newGzipTestServer(t, http.StatusOK, nil, `{"ok":true}`)
	withGzipTargetHost(t, srv.URL)
	// The tool input arrives in a different key order from the identity wire format.
	body := []byte(`{"model":"test","messages":[{"content":[{"type":"tool_use","input":{"z":0,"a":1}}]}],"system":"` + strings.Repeat("x", 8192) + `"}`)

	resp, err := DoRequestWithGzip(context.Background(), nil, http.MethodPost, srv.URL, nil, body)
	if err != nil {
		t.Fatalf("DoRequestWithGzip: %v", err)
	}
	defer resp.Body.Close()

	if srv.gotEncoding != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", srv.gotEncoding)
	}
	zr, err := gzip.NewReader(bytes.NewReader(srv.gotBody))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	if !bytes.Equal(bytes.TrimRight(got, " \t\n"), canonicalChatBody(body)) {
		t.Fatal("gzip changed the canonical request bytes")
	}
	if !json.Valid(bytes.TrimRight(got, " \t\n")) {
		t.Fatalf("gunzipped body is not JSON after padding is trimmed")
	}
	// The compressed body is what the transport sized; the point is that no
	// stale identity Content-Length was forwarded alongside Content-Encoding.
	if srv.gotHeaders.Get("Content-Length") == "" {
		t.Fatal("Content-Length missing on the compressed request")
	}
	if gotLen, _ := strconv.Atoi(srv.gotHeaders.Get("Content-Length")); gotLen != len(srv.gotBody) {
		t.Fatalf("Content-Length %q does not match the %d compressed bytes", srv.gotHeaders.Get("Content-Length"), len(srv.gotBody))
	}
}

func TestDoRequestWithGzip_skipsSmallAndForeignHosts(t *testing.T) {
	ResetGzipLatchForTest()
	small := newGzipTestServer(t, http.StatusOK, nil, `{}`)
	withGzipTargetHost(t, small.URL)
	body := bigBody(t)

	if _, err := DoRequestWithGzip(context.Background(), nil, http.MethodPost, small.URL, nil, body[:1024]); err != nil {
		t.Fatalf("small body: %v", err)
	}
	if small.gotEncoding != "" {
		t.Fatalf("small body Content-Encoding = %q, want none", small.gotEncoding)
	}

	// A host the gate does not name stays identity even above the threshold.
	// The seam is restored first, so the gate is back on api.anthropic.com.
	previousHost, previousPort := gzipTargetHost, gzipAllowLoopbackPort
	gzipTargetHost, gzipAllowLoopbackPort = "api.anthropic.com", false
	t.Cleanup(func() { gzipTargetHost, gzipAllowLoopbackPort = previousHost, previousPort })

	other := newGzipTestServer(t, http.StatusOK, nil, `{}`)
	if _, err := DoRequestWithGzip(context.Background(), nil, http.MethodPost, other.URL, nil, body); err != nil {
		t.Fatalf("foreign host: %v", err)
	}
}

func TestDoRequestWithGzip_signedBodyHasNoPadding(t *testing.T) {
	ResetGzipLatchForTest()
	srv := newGzipTestServer(t, http.StatusOK, nil, `{}`)
	withGzipTargetHost(t, srv.URL)
	body := []byte(`{"model":"test","system":"cch=abcde;","messages":[{"role":"user","content":"` + strings.Repeat("x", 8192) + `"}]}`)
	if len(body) < GzipRequestBodyMinBytes {
		t.Fatalf("signed body is only %d bytes", len(body))
	}

	if _, err := DoRequestWithGzip(context.Background(), nil, http.MethodPost, srv.URL, nil, body); err != nil {
		t.Fatalf("DoRequestWithGzip: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(srv.gotBody))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	want := canonicalChatBody(body)
	if !bytes.Equal(got, want) {
		t.Fatalf("signed body changed: got %d bytes, want %d", len(got), len(want))
	}

	reject := newGzipTestServer(t, http.StatusUnsupportedMediaType, nil, `{}`)
	for _, wantCalls := range []int{2, 3} { // First rejection retries; the next call skips gzip.
		_, err := DoRequestWithGzip(t.Context(), nil, http.MethodPost, reject.URL, nil, body)
		if err == nil || reject.calls != wantCalls || reject.gotEncoding != "" || !bytes.Equal(reject.gotBody, want) {
			t.Fatalf("signed identity replay: calls=%d, encoding=%q, unchanged=%t, err=%v", reject.calls, reject.gotEncoding, bytes.Equal(reject.gotBody, want), err)
		}
	}
}

func TestDoRequestWithGzip_proxiedClientStaysIdentity(t *testing.T) {
	ResetGzipLatchForTest()
	srv := newGzipTestServer(t, http.StatusOK, nil, `{}`)
	withGzipTargetHost(t, srv.URL)
	proxyURL, _ := url.Parse("http://127.0.0.1:1")
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	if _, ok := shouldGzipRequest(client, srv.URL, nil, bigBody(t)); ok {
		t.Fatal("a proxied client must not gzip its request body")
	}
	if _, ok := shouldGzipRequest(ForbidDirectReplay(&http.Client{}), srv.URL, nil, bigBody(t)); ok {
		t.Fatal("a strict client must not gzip its request body")
	}
}

func TestDoRequestWithGzip_resendsUncompressedOnceAndLatches(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		headers map[string]string
		body    string
	}{
		{
			name:   "415 unsupported media type",
			status: http.StatusUnsupportedMediaType,
		},
		{
			name:    "403 from a non-Anthropic origin",
			status:  http.StatusForbidden,
			headers: map[string]string{"Content-Type": "application/json"},
			body:    `{"error":{"message":"blocked"}}`,
		},
		{
			name:    "400 from Anthropic naming a JSON parse failure",
			status:  http.StatusBadRequest,
			headers: map[string]string{"request-id": "req_123"},
			body:    `{"error":{"message":"The request body is not valid JSON"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ResetGzipLatchForTest()
			srv := newGzipTestServer(t, tt.status, tt.headers, tt.body)
			withGzipTargetHost(t, srv.URL)
			body := bigBody(t)

			_, err := DoRequestWithGzip(context.Background(), nil, http.MethodPost, srv.URL, nil, body)
			var ue *UpstreamError
			if !errors.As(err, &ue) || ue.StatusCode != tt.status {
				t.Fatalf("DoRequestWithGzip error = %v, want UpstreamError %d", err, tt.status)
			}
			if srv.calls != 2 {
				t.Fatalf("upstream calls = %d, want 2 (gzip then identity)", srv.calls)
			}
			if srv.gotEncoding != "" {
				t.Fatalf("resent Content-Encoding = %q, want none", srv.gotEncoding)
			}
			if !bytes.Equal(srv.gotBody, body) {
				t.Fatal("resent body is not the original uncompressed bytes")
			}

			// The origin is latched: a later large body goes out identity, so
			// only one more call happens and it fails with the same status.
			_, err = DoRequestWithGzip(context.Background(), nil, http.MethodPost, srv.URL, nil, body)
			if !errors.As(err, &ue) || ue.StatusCode != tt.status {
				t.Fatalf("second DoRequestWithGzip error = %v, want UpstreamError %d", err, tt.status)
			}
			if srv.calls != 3 {
				t.Fatalf("upstream calls after latch = %d, want 3", srv.calls)
			}
			if srv.gotEncoding != "" {
				t.Fatalf("latched Content-Encoding = %q, want none", srv.gotEncoding)
			}
			if !bytes.Equal(srv.gotBody, body) {
				t.Fatal("latched body is not the original uncompressed bytes")
			}
		})
	}
}

func TestDoRequestWithGzip_realAnthropicValidationErrorIsNotResent(t *testing.T) {
	ResetGzipLatchForTest()
	srv := newGzipTestServer(t, http.StatusBadRequest,
		map[string]string{"request-id": "req_456", "Content-Type": "application/json"},
		`{"error":{"message":"model: field required"}}`)
	withGzipTargetHost(t, srv.URL)

	_, err := DoRequestWithGzip(context.Background(), nil, http.MethodPost, srv.URL, nil, bigBody(t))
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadRequest {
		t.Fatalf("DoRequestWithGzip error = %v, want UpstreamError 400", err)
	}
	if srv.calls != 1 {
		t.Fatalf("upstream calls = %d, want 1 (no resend for a validation error)", srv.calls)
	}
}

func TestDoRequestWithGzip_envOptOutDisables(t *testing.T) {
	ResetGzipLatchForTest()
	t.Setenv("OMNIROUTE_GZIP_REQUEST_BODIES", "0")
	srv := newGzipTestServer(t, http.StatusOK, nil, `{}`)
	withGzipTargetHost(t, srv.URL)

	if _, err := DoRequestWithGzip(context.Background(), nil, http.MethodPost, srv.URL, nil, bigBody(t)); err != nil {
		t.Fatalf("DoRequestWithGzip: %v", err)
	}
	if srv.gotEncoding != "" {
		t.Fatalf("Content-Encoding = %q, want none with the env off switch", srv.gotEncoding)
	}
}

func TestIsGzipEligibleHost(t *testing.T) {
	previous := gzipTargetHost
	gzipTargetHost = "api.anthropic.com"
	t.Cleanup(func() { gzipTargetHost = previous })

	tests := []struct {
		raw  string
		want bool
	}{
		{"https://api.anthropic.com/v1/messages", true},
		{"https://API.ANTHROPIC.COM:443/v1/messages", true},
		{"https://api.anthropic.com:8443/v1/messages", false},
		{"https://evil.api.anthropic.com/v1/messages", false},
		{"https://api.anthropic.com.evil.test/v1/messages", false},
		{"https://example.com/v1/messages", false},
	}
	for _, tt := range tests {
		u, err := url.Parse(tt.raw)
		if err != nil {
			t.Fatalf("parse %q: %v", tt.raw, err)
		}
		if got := isGzipEligibleHost(u); got != tt.want {
			t.Errorf("isGzipEligibleHost(%q) = %v, want %v", tt.raw, got, tt.want)
		}
	}
	if isGzipEligibleHost(nil) {
		t.Error("isGzipEligibleHost(nil) = true, want false")
	}
}
