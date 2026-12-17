package executor

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/proxy/cursorsession"
)

// cursorTestDpopJWK builds a fresh P-256 private JWK and its signer.
func cursorTestDpopJWK(t *testing.T) (cursorsession.DPoPJWK, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	pub, pubErr := key.PublicKey.Bytes() // 0x04 || X || Y
	d, dErr := key.Bytes()
	if pubErr != nil || dErr != nil {
		t.Fatalf("encode key: %v %v", pubErr, dErr)
	}
	jwk := cursorsession.DPoPJWK{
		Kty: "EC",
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(pub[1:33]),
		Y:   base64.RawURLEncoding.EncodeToString(pub[33:65]),
		D:   base64.RawURLEncoding.EncodeToString(d),
	}
	// Pad to the fixed 32-byte width JOSE uses.
	pad := func(s string) string {
		b, _ := base64.RawURLEncoding.DecodeString(s)
		return base64.RawURLEncoding.EncodeToString(append(make([]byte, 32-len(b)), b...))
	}
	jwk.X, jwk.Y, jwk.D = pad(jwk.X), pad(jwk.Y), pad(jwk.D)
	return jwk, key
}

func TestCursorDpopJWKFromMaterial(t *testing.T) {
	jwk, _ := cursorTestDpopJWK(t)
	got, ok := cursorsession.DPoPJWKFromMaterial(map[string]any{
		"kty": jwk.Kty, "crv": jwk.Crv, "x": jwk.X, "y": jwk.Y, "d": jwk.D,
	})
	if !ok || got != jwk {
		t.Errorf("direct jwk parse: %+v ok=%v", got, ok)
	}
	wrapped, ok := cursorsession.DPoPJWKFromMaterial(map[string]any{
		"kind":        "webcrypto-p256",
		"publicJwk":   map[string]any{"kty": "EC", "crv": "P-256", "x": jwk.X, "y": jwk.Y},
		"privateKeyD": jwk.D,
	})
	if !ok || wrapped != jwk {
		t.Errorf("webcrypto material parse: %+v ok=%v", wrapped, ok)
	}
	raw, err := jsonv2.Marshal(jwk)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	fromString, ok := cursorsession.DPoPJWKFromMaterial(string(raw))
	if !ok || fromString != jwk {
		t.Errorf("json string parse: %+v ok=%v", fromString, ok)
	}
	if _, ok := cursorsession.DPoPJWKFromMaterial(map[string]any{"kty": "EC", "crv": "P-256", "x": "a"}); ok {
		t.Error("an incomplete jwk must not parse")
	}
	if _, ok := cursorsession.DPoPJWKFromMaterial(nil); ok {
		t.Error("nil must not parse")
	}
}

// TestCursorSignDpopProof pins the proof JWT: header with the public JWK,
// claims bound to the POST target, and a verifiable ES256 signature.
func TestCursorSignDpopProof(t *testing.T) {
	jwk, key := cursorTestDpopJWK(t)
	now := time.Unix(1_700_000_000, 0)
	proof, err := cursorsession.SignDpopProof(jwk, cursorsession.TokenURL, now)
	if err != nil {
		t.Fatalf("signDpopProof: %v", err)
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d parts, want 3", len(parts))
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("header decode: %v", err)
	}
	var header struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
		Jwk struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"jwk"`
	}
	if err := jsonv2.Unmarshal(headerRaw, &header); err != nil {
		t.Fatalf("header unmarshal: %v", err)
	}
	if header.Typ != "dpop+jwt" || header.Alg != "ES256" {
		t.Errorf("header = %+v", header)
	}
	if header.Jwk.X != jwk.X || header.Jwk.Y != jwk.Y || header.Jwk.Kty != "EC" {
		t.Errorf("header jwk = %+v, want the public members only", header.Jwk)
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("claims decode: %v", err)
	}
	var claims struct {
		Jti string `json:"jti"`
		Htm string `json:"htm"`
		Htu string `json:"htu"`
		Iat int64  `json:"iat"`
	}
	if err := jsonv2.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatalf("claims unmarshal: %v", err)
	}
	if claims.Htm != "POST" || claims.Htu != cursorsession.TokenURL || claims.Iat != now.Unix() || claims.Jti == "" {
		t.Errorf("claims = %+v", claims)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("signature decode: %v", err)
	}
	if len(sig) != 64 {
		t.Fatalf("signature length = %d, want the raw R||S form", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !cursorVerifyRawSig(t, &key.PublicKey, digest[:], sig) {
		t.Error("signature does not verify against the proof's public key")
	}
}

// TestCursorSafeStorageRoundTrip: the Go decryptor reads what upstream's
// own encryptCursorSafeStorage wrote, and the Go encryptor round-trips.
func TestCursorSafeStorageRoundTrip(t *testing.T) {
	fx := loadCursorFixtures(t)
	got, err := cursorsession.DecryptSafeStorage(fx.SafeStorage.Wrapped, fx.SafeStorage.Password)
	if err != nil {
		t.Fatalf("decrypt fixture: %v", err)
	}
	if got != fx.SafeStorage.Plaintext {
		t.Errorf("decrypted = %q, want %q", got, fx.SafeStorage.Plaintext)
	}
	wrapped := cursorsession.EncryptSafeStorage("cursor-jwt-token", "keychain-secret")
	back, err := cursorsession.DecryptSafeStorage(wrapped, "keychain-secret")
	if err != nil {
		t.Fatalf("go round trip: %v", err)
	}
	if back != "cursor-jwt-token" {
		t.Errorf("round trip = %q", back)
	}
	if !cursorsession.IsEncryptedSecret(wrapped) {
		t.Error("wrapped value lost its prefix")
	}
	if _, err := cursorsession.DecryptSafeStorage(wrapped, "wrong-password"); err == nil {
		t.Error("a wrong keychain password must fail")
	}
	if _, err := cursorsession.DecryptSafeStorage("not-a-secret", "pw"); err == nil {
		t.Error("a non-safe-storage value must fail")
	}
}

func TestCursorSessionNeedsRefresh(t *testing.T) {
	jwk, _ := cursorTestDpopJWK(t)
	jwkAny := cursorJWKAsAny(jwk)
	now := time.Unix(1_700_000_000, 0)
	jwt := func(exp int64) string {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
		payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":` + itoa64(exp) + `}`))
		return header + "." + payload + ".sig"
	}
	// Inside the 60s lead window.
	if !cursorsession.NeedsRefresh(jwt(now.Unix()+30), "session_rt_x", jwkAny, now) {
		t.Error("a session 30s from expiry must need a refresh")
	}
	// Well outside it.
	if cursorsession.NeedsRefresh(jwt(now.Unix()+3600), "session_rt_x", jwkAny, now) {
		t.Error("a session an hour out must not need a refresh")
	}
	// No session_rt_ refresh token.
	if cursorsession.NeedsRefresh(jwt(now.Unix()+30), "plain_refresh", jwkAny, now) {
		t.Error("a non-session_rt_ refresh token must not trigger the cursor refresh")
	}
	// No DPoP key.
	if cursorsession.NeedsRefresh(jwt(now.Unix()+30), "session_rt_x", nil, now) {
		t.Error("a session without a DPoP key must not trigger the cursor refresh")
	}
	// Not a JWT: no expiry to read.
	if cursorsession.NeedsRefresh("opaque-token", "session_rt_x", jwkAny, now) {
		t.Error("an opaque token must not trigger the cursor refresh")
	}
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// TestCursorRefreshSession drives the session_rt_ redemption against a fake
// token endpoint and verifies the DPoP proof on the wire.
func TestCursorRefreshSession(t *testing.T) {
	jwk, key := cursorTestDpopJWK(t)
	jwkAny := cursorJWKAsAny(jwk)
	now := time.Unix(1_700_000_000, 0)
	var seenMethod, seenAuth, seenBody string
	var proofParts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenAuth = r.Header.Get("Authorization")
		seenBody = func() string { b, _ := io.ReadAll(r.Body); return string(b) }()
		proofParts = strings.Split(r.Header.Get("DPoP"), ".")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"a.b.c","refresh_token":"session_rt_next","expires_in":120,"token_type":"DPoP"}`)
	}))
	defer srv.Close()
	origTokenURL := cursorsession.TokenURL
	cursorsession.TokenURL = srv.URL
	t.Cleanup(func() { cursorsession.TokenURL = origTokenURL })

	got, err := cursorsession.Refresh(context.Background(), srv.Client(), "session_rt_refresh", jwkAny, now)
	if err != nil {
		t.Fatalf("refreshCursorSession: %v", err)
	}
	if got.AccessToken != "a.b.c" || got.RefreshToken != "session_rt_next" || got.ExpiresIn != 120 || got.TokenType != "DPoP" {
		t.Errorf("result = %+v", got)
	}
	if seenMethod != "POST" {
		t.Errorf("method = %s, want POST", seenMethod)
	}
	if seenAuth != "" {
		t.Errorf("authorization = %q, want the DPoP proof only", seenAuth)
	}
	if !strings.Contains(seenBody, `"grant_type":"refresh_token"`) || !strings.Contains(seenBody, `"refresh_token":"session_rt_refresh"`) {
		t.Errorf("body = %s", seenBody)
	}
	if len(proofParts) != 3 {
		t.Fatalf("DPoP proof = %q", strings.Join(proofParts, "."))
	}
	headerRaw, _ := base64.RawURLEncoding.DecodeString(proofParts[0])
	claimsRaw, _ := base64.RawURLEncoding.DecodeString(proofParts[1])
	if !strings.Contains(string(headerRaw), "dpop+jwt") {
		t.Errorf("proof header = %s", headerRaw)
	}
	if !strings.Contains(string(claimsRaw), `"htu":"`+srv.URL+`"`) {
		t.Errorf("proof claims = %s, want htu bound to the token endpoint", claimsRaw)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(proofParts[2])
	digest := sha256.Sum256([]byte(proofParts[0] + "." + proofParts[1]))
	if !cursorVerifyRawSig(t, &key.PublicKey, digest[:], sig) {
		t.Error("the refresh request's DPoP signature does not verify")
	}
}

func TestCursorRefreshSessionFailures(t *testing.T) {
	jwk, _ := cursorTestDpopJWK(t)
	jwkAny := cursorJWKAsAny(jwk)
	now := time.Unix(1_700_000_000, 0)
	// A non-session_rt_ token is not refreshable here.
	got, err := cursorsession.Refresh(context.Background(), nil, "plain_refresh", jwk, now)
	if err != nil || got != nil {
		t.Errorf("plain refresh token: got=%+v err=%v, want nil/nil", got, err)
	}
	// Missing DPoP key.
	if _, err := cursorsession.Refresh(context.Background(), nil, "session_rt_x", nil, now); err == nil {
		t.Error("a missing DPoP key must fail")
	}
	// Upstream error body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()
	origTokenURL := cursorsession.TokenURL
	cursorsession.TokenURL = srv.URL
	t.Cleanup(func() { cursorsession.TokenURL = origTokenURL })
	if _, err := cursorsession.Refresh(context.Background(), srv.Client(), "session_rt_x", jwkAny, now); err == nil {
		t.Error("a 400 from the token endpoint must fail")
	}
}

// TestCursorConnectTrailerError decodes the auth trailer upstream generates.
func TestCursorConnectTrailerError(t *testing.T) {
	fx := loadCursorFixtures(t)
	raw := cursorFixtureB64(t, fx.TrailerAuth)
	// Upstream writes the error document with the trailer flag set.
	trailerFrame := append([]byte{cursorFlagTrailer}, raw[1:]...)
	frames, _ := cursorDecodeFrames(trailerFrame)
	if len(frames) != 1 || frames[0].Flags&cursorFlagTrailer == 0 {
		t.Fatalf("trailer fixture did not decode to a trailer frame: %+v", frames)
	}
	msg, auth, ok := cursorsession.TrailerError(frames[0].Payload)
	if !ok || !auth {
		t.Fatalf("trailer = %q auth=%v ok=%v, want an auth trailer", msg, auth, ok)
	}
	if !strings.Contains(msg, "ERROR_NOT_LOGGED_IN") || !strings.Contains(msg, "try logging out and back in") {
		t.Errorf("message = %q", msg)
	}
	// A gzip-wrapped trailer still decodes.
	_ = cursorGzipBytes(t, frames[0].Payload)
	gzFrames, _ := cursorDecodeFrames(append([]byte{cursorFlagTrailer | cursorFlagGZIP}, cursorWrapFrame(frames[0].Payload)[1:]...))
	if len(gzFrames) != 1 {
		t.Fatalf("gzip trailer frames = %d", len(gzFrames))
	}
	if m, a, ok := cursorsession.TrailerError(gzFrames[0].Payload); !ok || !a || m != msg {
		t.Errorf("gzip trailer = %q auth=%v ok=%v", m, a, ok)
	}

	// A non-error payload is not a trailer error.
	if _, _, ok := cursorsession.TrailerError([]byte("plain protobuf bytes")); ok {
		t.Error("a non-JSON payload must not read as a trailer error")
	}
	if _, _, ok := cursorsession.TrailerError([]byte(`{"not":"an error"}`)); ok {
		t.Error("a JSON payload without an error object must not read as a trailer error")
	}
}

func cursorGzipBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// cursorJWKAsAny presents a JWK the way a connection row stores it.
func cursorJWKAsAny(jwk cursorsession.DPoPJWK) map[string]any {
	return map[string]any{
		"kty": jwk.Kty, "crv": jwk.Crv, "x": jwk.X, "y": jwk.Y, "d": jwk.D,
	}
}

// cursorVerifyRawSig checks a JOSE raw R||S ES256 signature.
func cursorVerifyRawSig(t *testing.T, pub *ecdsa.PublicKey, digest, sig []byte) bool {
	t.Helper()
	if len(sig) != 64 {
		t.Fatalf("raw signature length = %d, want 64", len(sig))
	}
	return ecdsa.Verify(pub, digest, new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}
