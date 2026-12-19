package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/handlerutil"
)

// The capture middleware must stamp the same derivation the blocklist
// enforces: a client-supplied X-Forwarded-For never mints a bucket without a
// trusted hop, and a trusted hop's forwarded address resolves to the real
// client instead of collapsing everyone into the proxy's socket address
// (issue #2661, Pro's "Spam IP capture fix" behaviour).
func TestCaptureClientIPTrustRules(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta := handlerutil.ClientMetaFromContext(r.Context())
		w.Header().Set("X-Test-Meta", meta.IP+"|"+meta.Country)
	})

	t.Run("direct client keeps its socket address and ignores forged headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.RemoteAddr = "203.0.113.50:41000"
		req.Header.Set("X-Forwarded-For", "198.51.100.1")
		req.Header.Set("CF-Connecting-IP", "198.51.100.2")
		req.Header.Set("CF-IPCountry", "DE")
		rec := httptest.NewRecorder()
		CaptureClientIP(next).ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Test-Meta"); got != "203.0.113.50|" {
			t.Errorf("direct client stamped %q, want the socket IP and no country", got)
		}
	})

	t.Run("trusted proxy hop resolves the real client", func(t *testing.T) {
		t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8")
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.RemoteAddr = "10.0.0.9:41000"
		req.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.9")
		rec := httptest.NewRecorder()
		CaptureClientIP(next).ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Test-Meta"); got != "203.0.113.9|" {
			t.Errorf("tunnel path stamped %q, want the forwarded client IP", got)
		}
	})

	t.Run("cf-ipcountry only through a trusted cloudflare hop", func(t *testing.T) {
		t.Setenv("TRUST_CLOUDFLARE", "true")
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.RemoteAddr = "104.16.0.5:41000" // inside the Cloudflare ranges
		req.Header.Set("CF-IPCountry", "de")
		rec := httptest.NewRecorder()
		CaptureClientIP(next).ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Test-Meta"); got != "104.16.0.5|DE" {
			t.Errorf("cloudflare hop stamped %q, want the IP and the normalized country", got)
		}
	})

	t.Run("untrusted cloudflare claim yields no country", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.RemoteAddr = "203.0.113.77:41000"
		req.Header.Set("CF-IPCountry", "DE")
		rec := httptest.NewRecorder()
		CaptureClientIP(next).ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Test-Meta"); got != "203.0.113.77|" {
			t.Errorf("untrusted country claim stamped %q, want an empty country", got)
		}
	})
}
