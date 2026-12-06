// Package auth implements the dashboard login session: an HS256 JWT stored in
// an httpOnly `auth_token` cookie. Mirrors upstream src/lib/auth/dashboardSession.js
// so the Go dashboard can enforce login the way the Next dashboard does.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/config"
	"9router/proxy/internal/db"
)

const (
	// CookieName is the dashboard session cookie name (upstream parity).
	CookieName = "auth_token"
	// TokenTTL is the default session lifetime, used when sessionTimeout is
	// unset or unrecognized (upstream SESSION_MAX_AGE_SEC = 24h).
	TokenTTL = 24 * time.Hour
	// NeverSessionMaxAge is the cookie lifetime for "never": a token without an
	// exp cannot be expressed to the browser, and browsers cap persisted cookies
	// at 400 days, so this is the longest stay-signed-in a cookie can deliver.
	// The token itself carries no expiry and stays valid until the secret,
	// password, or revocation epoch changes.
	NeverSessionMaxAge = 400 * 24 * time.Hour
	// CLITokenHeader lets local CLI clients bypass the login gate, mirroring
	// upstream's x-9r-cli-token bypass in dashboardGuard.
	CLITokenHeader = "x-9r-cli-token"
)

// Secret returns the HS256 signing secret: JWT_SECRET if set, otherwise the
// persisted DATA_DIR/jwt-secret generated at config load.
func Secret() string {
	return config.LoadConfig().JWTSecret
}

// RequireLogin mirrors upstream's `settings.requireLogin !== false`: login is
// required unless the operator explicitly disabled it, and an unset value (or
// an unreadable settings row) means login is on.
func RequireLogin(repo *db.Repo) bool {
	raw, err := repo.GetSettingsRaw()
	if err != nil || raw == nil {
		return true
	}
	v, ok := raw["requireLogin"]
	if !ok {
		return true
	}
	b, ok := v.(bool)
	if !ok {
		return true
	}
	return b
}

// SessionTTL maps the stored sessionTimeout setting to a token lifetime. A zero
// duration means "never": the token carries no exp claim. An unset, unreadable,
// or unrecognized value falls back to TokenTTL, matching the dropdown's 24h
// default.
func SessionTTL(repo *db.Repo) time.Duration {
	if repo == nil {
		return TokenTTL
	}
	raw, err := repo.GetSettingsRaw()
	if err != nil || raw == nil {
		return TokenTTL
	}
	return SessionTTLFromSettings(raw)
}

// SessionTTLFromSettings is SessionTTL for an already-loaded settings map.
func SessionTTLFromSettings(raw map[string]any) time.Duration {
	value, _ := raw["sessionTimeout"].(string)
	if ttl, ok := SessionTTLValue(value); ok {
		return ttl
	}
	return TokenTTL
}

// SessionTTLValue parses one stored sessionTimeout value. The second result is
// false when the value is not one the dashboard offers.
func SessionTTLValue(value string) (time.Duration, bool) {
	switch value {
	case "15m":
		return 15 * time.Minute, true
	case "1h":
		return time.Hour, true
	case "24h":
		return 24 * time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, true
	case "never":
		return 0, true
	default:
		return 0, false
	}
}

// SessionClaims is the JWT payload. Upstream issues {authenticated:true} with a
// 24h expiry by default (plus oidc/saml identity claims on SSO logins); the
// configured sessionTimeout may shorten it, and "never" leaves exp at zero.
// iat/exp are added here so a token can be validated statelessly.
type SessionClaims struct {
	Authenticated bool   `json:"authenticated"`
	Oidc          bool   `json:"oidc,omitempty"`
	OidcName      string `json:"oidcName,omitempty"`
	OidcEmail     string `json:"oidcEmail,omitempty"`
	Saml          bool   `json:"saml,omitempty"`
	SamlName      string `json:"samlName,omitempty"`
	SamlEmail     string `json:"samlEmail,omitempty"`
	Iat           int64  `json:"iat"`
	Exp           int64  `json:"exp"`
	// TV is the revocation epoch the token was issued at; PH is a fingerprint
	// of the stored password hash. A password change bumps the epoch and
	// changes the fingerprint, so every token issued before it stops verifying.
	// Tokens minted before this check carry neither and are read as epoch 0, so
	// deploying the check alone logs nobody out.
	TV int    `json:"tv,omitempty"`
	PH string `json:"ph,omitempty"`
}

// sessionEpoch is the revocation state a token is issued and checked against.
// It is installed once at boot from the stored settings and refreshed when the
// password changes, so verifying a token costs no database read.
type sessionEpoch struct {
	version     int
	fingerprint string
}

var currentSessionEpoch atomic.Pointer[sessionEpoch]

// SetSessionEpoch installs the revocation state the next token is stamped with
// and every later token is checked against.
func SetSessionEpoch(version int, fingerprint string) {
	currentSessionEpoch.Store(&sessionEpoch{version: version, fingerprint: fingerprint})
}

func sessionEpochNow() sessionEpoch {
	if e := currentSessionEpoch.Load(); e != nil {
		return *e
	}
	return sessionEpoch{}
}

// PasswordFingerprint is what a token carries so that ANY password change
// invalidates it — including a reset that writes a new hash without bumping
// the epoch. Hashed, never hashed-and-reversible: the token never reveals the
// stored hash.
func PasswordFingerprint(hash string) string {
	sum := sha256.Sum256([]byte(hash))
	return hex.EncodeToString(sum[:])
}

// SessionTokenVersion reads the stored revocation epoch from settings.
func SessionTokenVersion(raw map[string]any) int {
	if v, ok := raw["tokenVersion"].(float64); ok && v >= 0 {
		return int(v)
	}
	return 0
}

// LoadSessionEpoch installs the epoch from the stored settings. Called once at
// boot, before the router serves; a settings row it cannot read leaves the
// legacy epoch in place (0, ""), which is what every token minted before this
// check carries.
func LoadSessionEpoch(repo *db.Repo) {
	if repo == nil {
		return
	}
	raw, err := repo.GetSettingsRaw()
	if err != nil || raw == nil {
		return
	}
	hash, _ := raw["password"].(string)
	SetSessionEpoch(SessionTokenVersion(raw), PasswordFingerprint(hash))
}

// claimsCurrent reports whether a verified token is still inside the current
// revocation epoch. A token without PH (minted before the fingerprint existed)
// is judged by its epoch alone, exactly like upstream's legacy fallback.
func claimsCurrent(c *SessionClaims) bool {
	epoch := sessionEpochNow()
	if c.TV != epoch.version {
		return false
	}
	if c.PH != "" && c.PH != epoch.fingerprint {
		return false
	}
	return true
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// expiryUnix is 0 for a never-expiring token, which Verify reads as "no exp".
func expiryUnix(now time.Time, ttl time.Duration) int64 {
	if ttl <= 0 {
		return 0
	}
	return now.Add(ttl).Unix()
}

// Sign creates a signed HS256 JWT carrying the `authenticated` claim. A zero
// ttl means the token never expires.
func Sign(secret string, now time.Time, ttl time.Duration) (string, error) {
	return SignWith(secret, now, SessionClaims{Authenticated: true}, ttl)
}

// SignWith creates a signed HS256 JWT with extra claims (SSO login flows).
func SignWith(secret string, now time.Time, extra SessionClaims, ttl time.Duration) (string, error) {
	if secret == "" {
		return "", errors.New("no jwt secret available")
	}
	epoch := sessionEpochNow()
	payload, err := json.Marshal(SessionClaims{
		Authenticated: true,
		Oidc:          extra.Oidc,
		OidcName:      extra.OidcName,
		OidcEmail:     extra.OidcEmail,
		Saml:          extra.Saml,
		SamlName:      extra.SamlName,
		SamlEmail:     extra.SamlEmail,
		Iat:           now.Unix(),
		Exp:           expiryUnix(now, ttl),
		TV:            epoch.version,
		PH:            epoch.fingerprint,
	})
	if err != nil {
		return "", err
	}
	signingInput := b64([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + b64(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	return signingInput + "." + b64(mac.Sum(nil)), nil
}

// Verify checks a session token's signature, authenticated claim and expiry.
func Verify(token, secret string) bool {
	if token == "" || secret == "" {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	got, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || subtle.ConstantTimeCompare(mac.Sum(nil), got) != 1 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims SessionClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return false
	}
	if !claims.Authenticated {
		return false
	}
	if claims.Exp > 0 && time.Now().Unix() > claims.Exp {
		return false
	}
	return claimsCurrent(&claims)
}

// SessionValid reports whether the request carries a valid session cookie.
func SessionValid(r *http.Request) bool {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return false
	}
	return Verify(c.Value, Secret())
}

// SessionClaimSet decodes the verified session payload, or nil when the
// request carries no valid auth_token cookie. The fields are the upstream SSO
// session payload (oidc/saml identity on SSO logins).
func SessionClaimSet(r *http.Request) *SessionClaims {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	return decodeClaims(c.Value, Secret())
}

// decodeClaims verifies the signature/expiry and returns the payload.
func decodeClaims(token, secret string) *SessionClaims {
	if token == "" || secret == "" {
		return nil
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	got, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || subtle.ConstantTimeCompare(mac.Sum(nil), got) != 1 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims SessionClaims
	if err := json.Unmarshal(raw, &claims); err != nil || !claims.Authenticated {
		return nil
	}
	if claims.Exp > 0 && time.Now().Unix() > claims.Exp {
		return nil
	}
	if !claimsCurrent(&claims) {
		return nil
	}
	return &claims
}

// secureCookie mirrors upstream shouldUseSecureCookie: secure when forced by
// env, or when the request reached us over HTTPS via a reverse proxy.
func secureCookie(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("x-forwarded-proto"), "https") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("AUTH_COOKIE_SECURE")), "true")
}

// SetCookie writes the session cookie (httpOnly, SameSite=Lax). A zero or
// negative ttl is "never": the cookie persists for NeverSessionMaxAge, the
// longest lifetime browsers honor.
func SetCookie(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	maxAge := int(ttl.Seconds())
	if ttl <= 0 {
		maxAge = int(NeverSessionMaxAge.Seconds())
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secureCookie(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// ClearCookie expires the session cookie (logout).
func ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// Login lockout mirrors upstream src/lib/auth/loginLimiter.js: 5 failures
// inside a 1h window locks one client bucket for 30s, then 2m, 10m, 30m.
// Buckets reset on success (or process restart) and on 1h of silence.
const (
	maxLoginFailsBeforeLock = 5
	loginFailWindow         = time.Hour
)

var loginLockSteps = []time.Duration{
	30 * time.Second,
	2 * time.Minute,
	10 * time.Minute,
	30 * time.Minute,
}

type loginAttempt struct {
	fails     int
	lockUntil time.Time
	lockLevel int
	lastFail  time.Time
}

var (
	loginMu       sync.Mutex
	loginAttempts = map[string]*loginAttempt{}
)

// LoginLocked reports whether the client bucket is currently locked and how
// many whole seconds remain. Unknown state reads as unlocked.
func LoginLocked(ip string) (bool, int) {
	loginMu.Lock()
	defer loginMu.Unlock()
	e := loginEntryLocked(ip)
	if e == nil || e.lockUntil.IsZero() {
		return false, 0
	}
	remaining := time.Until(e.lockUntil)
	if remaining <= 0 {
		return false, 0
	}
	return true, int(math.Ceil(remaining.Seconds()))
}

// maxLoginBuckets caps scanner-driven growth: one-off probes from thousands
// of unique IPs must not grow the map forever (pruning is otherwise only
// opportunistic per-IP on repeat visits).
const maxLoginBuckets = 5000

// RecordLoginFail bumps the failure bucket, locking it once the threshold is
// hit, and returns attempts left before the next lockout.
func RecordLoginFail(ip string) int {
	loginMu.Lock()
	defer loginMu.Unlock()
	e := loginEntryLocked(ip)
	if e == nil {
		if len(loginAttempts) >= maxLoginBuckets {
			// Evict buckets silent for a full window; if still full (active
			// distributed scan), drop the oldest lastFail to stay bounded.
			sweepLoginBucketsLocked()
			if len(loginAttempts) >= maxLoginBuckets {
				evictOldestLoginBucketLocked()
			}
		}
		e = &loginAttempt{}
		loginAttempts[ip] = e
	}
	e.fails++
	e.lastFail = time.Now()
	if e.fails >= maxLoginFailsBeforeLock {
		step := loginLockSteps[min(e.lockLevel, len(loginLockSteps)-1)]
		e.lockUntil = time.Now().Add(step)
		e.lockLevel++
		e.fails = 0
	}
	return max(maxLoginFailsBeforeLock-e.fails, 0)
}

// RecordLoginSuccess clears the client bucket after a good login.
func RecordLoginSuccess(ip string) {
	loginMu.Lock()
	defer loginMu.Unlock()
	delete(loginAttempts, ip)
}

// ResetLoginLimiter drops every login bucket. Tests only.
func ResetLoginLimiter() {
	loginMu.Lock()
	defer loginMu.Unlock()
	loginAttempts = map[string]*loginAttempt{}
}

// sweepLoginBucketsLocked drops every bucket silent for a full window.
// Caller must hold loginMu.
func sweepLoginBucketsLocked() {
	now := time.Now()
	for ip, e := range loginAttempts {
		if !e.lastFail.IsZero() && now.Sub(e.lastFail) > loginFailWindow &&
			(now.After(e.lockUntil) || e.lockUntil.IsZero()) {
			delete(loginAttempts, ip)
		}
	}
}

// evictOldestLoginBucketLocked drops the stalest bucket to stay under cap.
// Caller must hold loginMu.
func evictOldestLoginBucketLocked() {
	var oldestIP string
	var oldest time.Time
	first := true
	for ip, e := range loginAttempts {
		if first || e.lastFail.Before(oldest) {
			oldestIP, oldest, first = ip, e.lastFail, false
		}
	}
	if !first {
		delete(loginAttempts, oldestIP)
	}
}

// loginEntryLocked returns the live bucket, pruning entries silent for a full
// window while unlocked (upstream FAIL_WINDOW_MS auto-reset).
func loginEntryLocked(ip string) *loginAttempt {
	e, ok := loginAttempts[ip]
	if !ok {
		return nil
	}
	if !e.lastFail.IsZero() &&
		time.Since(e.lastFail) > loginFailWindow &&
		(time.Now().After(e.lockUntil) || e.lockUntil.IsZero()) {
		delete(loginAttempts, ip)
		return nil
	}
	return e
}

// ParseCIDRList parses comma-separated CIDR strings or single IPs (/32 or /128).
func ParseCIDRList(raw string) []netip.Prefix {
	var list []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			list = append(list, p)
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			addr = addr.Unmap()
			bits := 32
			if addr.Is6() {
				bits = 128
			}
			list = append(list, netip.PrefixFrom(addr, bits))
		}
	}
	return list
}

// DefaultCloudflareCIDRs returns standard Cloudflare CIDRs (both IPv4 and IPv6).
func DefaultCloudflareCIDRs() []netip.Prefix {
	cidrs := []string{
		"173.245.48.0/20",
		"103.21.244.0/22",
		"103.22.200.0/22",
		"103.31.4.0/22",
		"141.101.64.0/18",
		"108.162.192.0/18",
		"190.93.240.0/20",
		"188.114.96.0/20",
		"197.234.240.0/22",
		"198.41.128.0/17",
		"162.158.0.0/15",
		"104.16.0.0/13",
		"104.24.0.0/14",
		"172.64.0.0/13",
		"131.0.72.0/22",
		"2400:cb00::/32",
		"2606:4700::/32",
		"2803:f800::/32",
		"2405:b500::/32",
		"2405:8100::/32",
		"2a06:98c0::/29",
		"2c0f:f248::/32",
	}
	res := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil {
			res = append(res, p)
		}
	}
	return res
}

// DefaultTrustedProxies returns default loopback and private CIDRs.
func DefaultTrustedProxies() []netip.Prefix {
	cidrs := []string{
		"127.0.0.0/8",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"169.254.0.0/16",
		"::1/128",
		"fc00::/7",
		"fe80::/10",
	}
	res := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil {
			res = append(res, p)
		}
	}
	return res
}

// IsIPInPrefixes checks if unmapped IP matches any prefix.
func IsIPInPrefixes(ip netip.Addr, prefixes []netip.Prefix) bool {
	ip = ip.Unmap()
	for _, p := range prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ResolveClientIP resolves client IP from direct socket address and forwarded headers.
func ResolveClientIP(r *http.Request, trustedCIDRs []netip.Prefix, trustCloudflare bool, cfCIDRs []netip.Prefix) string {
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	remoteIP, err := netip.ParseAddr(strings.TrimSpace(remoteHost))
	if err != nil {
		return remoteHost
	}
	remoteIP = remoteIP.Unmap()

	if trustCloudflare && IsIPInPrefixes(remoteIP, cfCIDRs) {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			if addr, err := netip.ParseAddr(cf); err == nil {
				return addr.Unmap().String()
			}
		}
	}

	if !IsIPInPrefixes(remoteIP, trustedCIDRs) {
		return remoteIP.String()
	}

	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		parts := strings.Split(strings.Join(xff, ","), ",")
		for i := len(parts) - 1; i >= 0; i-- {
			raw := strings.TrimSpace(parts[i])
			if raw == "" {
				continue
			}
			addr, err := netip.ParseAddr(raw)
			if err != nil {
				return remoteIP.String() // Fail closed on malformed hop
			}
			addr = addr.Unmap()
			if !IsIPInPrefixes(addr, trustedCIDRs) {
				return addr.String()
			}
		}
	}
	return remoteIP.String()
}

// LoginClientIP buckets login attempts. The stamped x-9r-real-ip is trusted
// only with the per-process peer proof (upstream trustedPeer); a TRUST_PROXY
// or TRUSTED_PROXIES is honored with right-to-left multi-hop CIDR validation.
func LoginClientIP(r *http.Request) string {
	if token := os.Getenv("NINEROUTER_PEER_TOKEN"); token != "" {
		if subtle.ConstantTimeCompare(
			[]byte(r.Header.Get("x-9r-peer-token")),
			[]byte(token),
		) == 1 {
			if ip := strings.TrimSpace(r.Header.Get("x-9r-real-ip")); ip != "" {
				return ip
			}
		}
	}

	var trusted []netip.Prefix
	if raw := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES")); raw != "" {
		trusted = ParseCIDRList(raw)
	} else if strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true") {
		trusted = DefaultTrustedProxies()
	}

	trustCF := strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_CLOUDFLARE")), "true") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true")
	cfCIDRs := DefaultCloudflareCIDRs()

	ip := ResolveClientIP(r, trusted, trustCF, cfCIDRs)
	if ip == "" {
		return "unknown"
	}
	return ip
}
