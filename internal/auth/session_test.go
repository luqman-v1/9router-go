package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	token, err := Sign("test-secret", time.Now(), TokenTTL)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	if !Verify(token, "test-secret") {
		t.Error("valid token should verify")
	}
	if Verify(token, "wrong-secret") {
		t.Error("token must not verify with a different secret")
	}
}

func TestVerifyRejectsBadInput(t *testing.T) {
	secret := "test-secret"
	token, _ := Sign(secret, time.Now(), TokenTTL)

	cases := map[string]struct {
		token  string
		secret string
	}{
		"empty token":     {"", secret},
		"empty secret":    {token, ""},
		"not a jwt":       {"not-a-jwt", secret},
		"tampered":        {token + "x", secret},
		"truncated":       {token[:len(token)-4], secret},
		"wrong signature": {"aaa.bbb.ccc", secret},
	}
	for name, c := range cases {
		if Verify(c.token, c.secret) {
			t.Errorf("%s: expected verification to fail", name)
		}
	}
}

func TestVerifyRejectsExpired(t *testing.T) {
	secret := "test-secret"
	expired, err := Sign(secret, time.Now().Add(-25*time.Hour), TokenTTL)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	if Verify(expired, secret) {
		t.Error("a token older than the 24h TTL must fail")
	}
}

func TestSessionValidReadsCookie(t *testing.T) {
	t.Setenv("JWT_SECRET", "session-test-secret")
	t.Setenv("DATA_DIR", t.TempDir())

	token, err := Sign(Secret(), time.Now(), TokenTTL)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	if SessionValid(req) {
		t.Error("request without a cookie must not be a valid session")
	}

	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	if !SessionValid(req) {
		t.Error("request with a fresh signed cookie should be a valid session")
	}

	bad := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
	bad.AddCookie(&http.Cookie{Name: CookieName, Value: token + "tamper"})
	if SessionValid(bad) {
		t.Error("tampered cookie must not validate")
	}
}

func TestLoginLimiterLocksAfterFiveFails(t *testing.T) {
	ResetLoginLimiter()
	const ip = "limiter-test"
	for range 4 {
		if remaining := RecordLoginFail(ip); remaining != 1 && remaining != 2 && remaining != 3 && remaining != 4 {
			t.Fatalf("unexpected remaining count %d", remaining)
		}
		if locked, _ := LoginLocked(ip); locked {
			t.Fatal("bucket must stay unlocked before the 5th failure")
		}
	}
	RecordLoginFail(ip)
	locked, retryAfter := LoginLocked(ip)
	if !locked {
		t.Fatal("bucket must lock on the 5th failure")
	}
	if retryAfter <= 0 {
		t.Error("lock must report a positive retryAfter")
	}
	RecordLoginSuccess(ip)
	if locked, _ := LoginLocked(ip); locked {
		t.Error("success must clear the bucket")
	}
}

func TestLoginClientIPIgnoresSpoofedHeaders(t *testing.T) {
	ResetLoginLimiter()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "203.0.113.50:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("x-9r-real-ip", "203.0.113.9")
	if got := LoginClientIP(req); got != "203.0.113.50" {
		t.Errorf("untrusted peer must use socket IP, got %q", got)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "10.0.0.1:45678"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	t.Setenv("TRUST_PROXY", "true")
	if got := LoginClientIP(req); got != "203.0.113.9" {
		t.Errorf("trusted proxy must read XFF, got %q", got)
	}

	// CF-Connecting-IP takes precedence when present from Cloudflare CIDR under TRUST_PROXY or TRUST_CLOUDFLARE
	req = httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "173.245.48.1:45678"
	req.Header.Set("CF-Connecting-IP", "198.51.100.42")
	if got := LoginClientIP(req); got != "198.51.100.42" {
		t.Errorf("expected CF-Connecting-IP 198.51.100.42, got %q", got)
	}

	t.Setenv("TRUST_PROXY", "")
	t.Setenv("TRUST_CLOUDFLARE", "true")
	if got := LoginClientIP(req); got != "198.51.100.42" {
		t.Errorf("expected CF-Connecting-IP under TRUST_CLOUDFLARE, got %q", got)
	}

	// Non-Cloudflare peer must not be trusted for CF-Connecting-IP
	req.RemoteAddr = "10.0.0.1:45678"
	if got := LoginClientIP(req); got != "10.0.0.1" {
		t.Errorf("expected non-CF peer to reject CF-Connecting-IP, got %q", got)
	}
}

func TestLoginClientIP_DirectRemoteAddr(t *testing.T) {
	ResetLoginLimiter()
	t.Setenv("TRUST_PROXY", "")
	t.Setenv("TRUST_CLOUDFLARE", "")
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "172.17.0.1:45678"
	if got := LoginClientIP(req); got != "172.17.0.1" {
		t.Errorf("clean direct request must use remote address host, got %q, want 172.17.0.1", got)
	}
}

func TestTunnelLoginBlocked(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.Host = "tunnel.example.com"
	raw := map[string]any{"tunnelUrl": "https://tunnel.example.com"}
	if !TunnelLoginBlocked(req, raw) {
		t.Error("tunnel host must be blocked without explicit access")
	}
	raw["tunnelDashboardAccess"] = true
	if TunnelLoginBlocked(req, raw) {
		t.Error("explicit tunnel access must allow login")
	}
	req.Host = "localhost:20130"
	if TunnelLoginBlocked(req, raw) {
		t.Error("local host must never be tunnel-blocked")
	}
}

func TestCLITokenRoundTrip(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	token := CLIToken()
	if token == "" {
		t.Fatal("CLI token must derive")
	}
	if !ValidCLIToken(token) {
		t.Error("derived CLI token must validate")
	}
	if ValidCLIToken("bogus-token-value!!") || ValidCLIToken("") {
		t.Error("arbitrary CLI tokens must not validate")
	}
	if again := CLIToken(); again != token {
		t.Error("CLI token must be stable across calls")
	}
}

func TestLoginLimiter_BoundedUnderScan(t *testing.T) {
	ResetLoginLimiter()
	// Simulate a distributed scan: 3x the cap in unique IPs, few fails each.
	for i := 0; i < 3*maxLoginBuckets; i++ {
		ip := "10.9.0." + string(rune('0'+i%10)) + "." + string(rune('0'+(i/10)%10)) + "." + string(rune('0'+(i/100)%10)) + "." + itoa(i)
		RecordLoginFail(ip)
	}
	loginMu.Lock()
	n := len(loginAttempts)
	loginMu.Unlock()
	if n > maxLoginBuckets {
		t.Fatalf("limiter map grew unbounded: %d > cap %d", n, maxLoginBuckets)
	}
	ResetLoginLimiter()
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	return string(b[p:])
}

func TestSessionTTLValue(t *testing.T) {
	cases := map[string]time.Duration{
		"15m":   15 * time.Minute,
		"1h":    time.Hour,
		"24h":   24 * time.Hour,
		"7d":    7 * 24 * time.Hour,
		"never": 0,
	}
	for value, want := range cases {
		got, ok := SessionTTLValue(value)
		if !ok || got != want {
			t.Errorf("SessionTTLValue(%q) = %v, %v; want %v, true", value, got, ok, want)
		}
	}
	if _, ok := SessionTTLValue("30m"); ok {
		t.Error("an unknown value must not be accepted")
	}
	if got := SessionTTLFromSettings(map[string]any{}); got != TokenTTL {
		t.Errorf("unset sessionTimeout = %v, want %v", got, TokenTTL)
	}
	if got := SessionTTLFromSettings(map[string]any{"sessionTimeout": "nonsense"}); got != TokenTTL {
		t.Errorf("unknown sessionTimeout = %v, want %v", got, TokenTTL)
	}
	if got := SessionTTLFromSettings(map[string]any{"sessionTimeout": "never"}); got != 0 {
		t.Errorf("never sessionTimeout = %v, want 0", got)
	}
}

func TestNeverTokenHasNoExpiry(t *testing.T) {
	epochReset(t)
	t.Setenv("JWT_SECRET", "test-secret")
	t.Setenv("DATA_DIR", t.TempDir())

	token, err := Sign(Secret(), time.Now().Add(-365*24*time.Hour), 0)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	if !Verify(token, Secret()) {
		t.Error("a token issued a year ago with a never lifetime must still verify")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	claims := SessionClaimSet(req)
	if claims == nil {
		t.Fatal("never token must decode")
	}
	if claims.Exp != 0 {
		t.Errorf("never token Exp = %d, want 0", claims.Exp)
	}
}

func TestSetCookieUsesConfiguredLifetime(t *testing.T) {
	cases := []struct {
		name string
		ttl  time.Duration
		want int
	}{
		{"15m", 15 * time.Minute, 900},
		{"never", 0, int(NeverSessionMaxAge.Seconds())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			SetCookie(rec, httptest.NewRequest(http.MethodGet, "/", nil), "token", tc.ttl)
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("SetCookie wrote %d cookies, want 1", len(cookies))
			}
			if cookies[0].MaxAge != tc.want {
				t.Errorf("cookie MaxAge = %d, want %d", cookies[0].MaxAge, tc.want)
			}
		})
	}
}

func TestClearCookieMatchesTheSecureFlagOfTheSession(t *testing.T) {
	t.Setenv("AUTH_COOKIE_SECURE", "true")
	rec := httptest.NewRecorder()
	ClearCookie(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("ClearCookie wrote %d cookies, want 1", len(cookies))
	}
	if !cookies[0].Secure {
		t.Error("ClearCookie over a forced-secure session left Secure unset")
	}
	t.Setenv("AUTH_COOKIE_SECURE", "false")
	plain := httptest.NewRecorder()
	ClearCookie(plain, httptest.NewRequest(http.MethodGet, "/", nil))
	if c := plain.Result().Cookies(); len(c) != 1 || c[0].Secure {
		t.Errorf("ClearCookie on a plain-http origin set Secure: %+v", c)
	}
}
