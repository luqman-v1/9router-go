package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestLoginClientIPTrustedProxyXFFHop pins the pre-existing semantics the
// caching must not change: TRUST_PROXY=true with a loopback peer still walks
// XFF right-to-left and returns the first untrusted hop (issue #2837).
func TestLoginClientIPTrustedProxyXFFHop(t *testing.T) {
	t.Setenv("TRUST_PROXY", "true")
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.2")
	if got := LoginClientIP(req); got != "203.0.113.9" {
		t.Errorf("TRUST_PROXY loopback peer + XFF hop must resolve to the client hop, got %q", got)
	}
}

// TestLoginClientIPCacheWarmAllocs asserts the per-call re-parsing is gone:
// after one warm-up call the default trusted/Cloudflare lists must be served
// from cache, so a warm LoginClientIP allocates at most the returned IP
// string. Pristine code allocates 3 times per call here.
func TestLoginClientIPCacheWarmAllocs(t *testing.T) {
	t.Setenv("TRUST_PROXY", "true")
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	LoginClientIP(req)
	if allocs := testing.AllocsPerRun(1000, func() { LoginClientIP(req) }); allocs >= 3 {
		t.Fatalf("warm LoginClientIP allocates %v times per call, want < 3 (cached CIDR lists)", allocs)
	}
}

func BenchmarkLoginClientIP(b *testing.B) {
	b.Setenv("TRUST_PROXY", "true")
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		LoginClientIP(req)
	}
}

func BenchmarkLoginClientIPTrustedProxies(b *testing.B) {
	b.Setenv("TRUSTED_PROXIES", "10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,127.0.0.0/8")
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		LoginClientIP(req)
	}
}
