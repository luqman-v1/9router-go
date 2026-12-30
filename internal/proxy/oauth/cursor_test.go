package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/proxy/cursorsession"
)

func cursorTestJWKString(t *testing.T) (string, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	pad := func(b []byte) string {
		return base64RawURL(append(make([]byte, 32-len(b)), b...))
	}
	pub, pubErr := key.PublicKey.Bytes() // 0x04 || X || Y
	d, dErr := key.Bytes()
	if pubErr != nil || dErr != nil {
		t.Fatalf("encode key: %v %v", pubErr, dErr)
	}
	jwk := map[string]string{
		"kty": "EC", "crv": "P-256",
		"x": pad(pub[1:33]), "y": pad(pub[33:65]), "d": pad(d),
	}
	encoded, err := jsonv2.Marshal(jwk)
	if err != nil {
		t.Fatalf("marshal jwk: %v", err)
	}
	return string(encoded), key
}

// TestRefreshCursor redeems a session_rt_ token through the registered
// refresher with a DPoP proof, against a fake token endpoint.
func TestRefreshCursor(t *testing.T) {
	jwkJSON, key := cursorTestJWKString(t)
	var seenBody, seenProof string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seenBody = string(body)
		seenProof = r.Header.Get("DPoP")
		_, _ = io.WriteString(w, `{"access_token":"a.b.c","refresh_token":"session_rt_next","expires_in":120,"token_type":"DPoP"}`)
	}))
	defer srv.Close()
	orig := cursorsession.TokenURL
	cursorsession.TokenURL = srv.URL
	defer func() { cursorsession.TokenURL = orig }()

	refresh := Get("cursor")
	if refresh == nil {
		t.Fatal("no cursor refresher registered")
	}
	got, err := refresh(context.Background(), &Params{
		Client:               srv.Client(),
		Provider:             "cursor",
		RefreshToken:         "session_rt_refresh",
		ProviderSpecificData: map[string]string{"dpopJwk": jwkJSON},
	})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got.AccessToken != "a.b.c" || got.RefreshToken != "session_rt_next" || got.ExpiresIn != 120 {
		t.Errorf("result = %+v", got)
	}
	if !strings.Contains(seenBody, "session_rt_refresh") {
		t.Errorf("body = %s, want the refresh token", seenBody)
	}
	parts := strings.Split(seenProof, ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP proof = %q, want a JWT", seenProof)
	}
	header, _ := base64URLDecode(parts[0])
	if !strings.Contains(string(header), "dpop+jwt") {
		t.Errorf("proof header = %s", header)
	}
	sig, _ := base64URLDecode(parts[2])
	if !verifyRawSig(t, &key.PublicKey, parts[0]+"."+parts[1], sig) {
		t.Error("the refresher's DPoP signature does not verify")
	}
}

func TestRefreshCursorGuards(t *testing.T) {
	jwkJSON, _ := cursorTestJWKString(t)
	refresh := Get("cursor")
	if refresh == nil {
		t.Fatal("no cursor refresher registered")
	}
	// No DPoP key stored.
	if _, err := refresh(context.Background(), &Params{
		Client:               http.DefaultClient,
		Provider:             "cursor",
		RefreshToken:         "session_rt_x",
		ProviderSpecificData: map[string]string{},
	}); err == nil {
		t.Error("a connection without a dpopJwk must fail the refresh")
	}
	// A non-session_rt_ token.
	if _, err := refresh(context.Background(), &Params{
		Client:               http.DefaultClient,
		Provider:             "cursor",
		RefreshToken:         "plain_refresh",
		ProviderSpecificData: map[string]string{"dpopJwk": jwkJSON},
	}); err == nil {
		t.Error("a non-session_rt_ refresh token must fail")
	}
}

func base64RawURL(b []byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var out []byte
	for i := 0; i < len(b); i += 3 {
		var c, d byte
		if i+1 < len(b) {
			c = b[i+1]
		}
		if i+2 < len(b) {
			d = b[i+2]
		}
		out = append(out, alphabet[b[i]>>2], alphabet[(b[i]&3)<<4|c>>4])
		if i+1 < len(b) {
			out = append(out, alphabet[(c&15)<<2|d>>6])
		}
		if i+2 < len(b) {
			out = append(out, alphabet[d&63])
		}
	}
	return string(out)
}

func base64URLDecode(s string) ([]byte, error) {
	var out []byte
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	for i := 0; i+1 < len(s); i += 4 {
		var vals [4]int
		for j := 0; j < 4 && i+j < len(s); j++ {
			vals[j] = strings.IndexByte(alphabet, s[i+j])
		}
		out = append(out, byte(vals[0]<<2|vals[1]>>4))
		if i+2 < len(s) {
			out = append(out, byte(vals[1]<<4|vals[2]>>2))
		}
		if i+3 < len(s) {
			out = append(out, byte(vals[2]<<6|vals[3]))
		}
	}
	return out, nil
}

func verifyRawSig(t *testing.T, pub *ecdsa.PublicKey, signingInput string, sig []byte) bool {
	t.Helper()
	if len(sig) != 64 {
		t.Fatalf("raw signature length = %d, want 64", len(sig))
	}
	sum := sha256.Sum256([]byte(signingInput))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	return ecdsa.Verify(pub, sum[:], r, s)
}
