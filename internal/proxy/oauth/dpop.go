package oauth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// DPoP (RFC 9449) proof helpers for token endpoints that bind a grant to a
// device key. Upstream decolua/9router a8dada61 (open-sse/utils/dpop.js):
// Google's per-user-quota token endpoint answers a refresh only when the
// request carries a proof signed by the P-256 key the grant is bound to.
//
// The key is stored in the connection's providerSpecificData under dpopJwk
// as the private JWK members a proof needs (kty, crv, x, y, d), so a refresh
// on another host or after a restart signs with the same key Google knows.

// dpopB64url is the unpadded base64url JOSE encoding.
var dpopB64url = base64.RawURLEncoding

// googleAiPlanDPoPKeyField is the providerSpecificData member holding the
// bound private JWK, as one JSON string.
const googleAiPlanDPoPKeyField = "dpopJwk"

// dpopClockOffsetS is the offset (seconds) from the token endpoint's clock,
// learned from a proof it refused for skew. A refused proof carries Google's
// own Date header, so the next attempt stamps iat with the corrected clock.
var dpopClockOffsetS atomic.Int64

// dpopNowS returns the current unix seconds, corrected by the learned offset.
func dpopNowS() int64 { return time.Now().Unix() + dpopClockOffsetS.Load() }

// learnClockOffset records the offset a refused proof's Date header reported.
func learnClockOffset(serverTimeS int64) {
	dpopClockOffsetS.Store(serverTimeS - time.Now().Unix())
}

// DPoPKey is one P-256 device key a grant is bound to.
type DPoPKey struct {
	private *ecdsa.PrivateKey
}

// GenerateDPoPKey mints a new P-256 key (upstream generateDpopKey).
func GenerateDPoPKey() (*DPoPKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate dpop key: %w", err)
	}
	return &DPoPKey{private: key}, nil
}

// DPoPKeyFromPSD reads the bound key out of a connection providerSpecificData
// blob. The JWK rides as a JSON string: the connection blob is flattened to
// string fields on its way into a refresh (oauth.StringMap), so a nested map
// would be dropped. The second result is false when the blob carries no
// usable key, which is how a connection created before DPoP existed reports
// itself.
// DPoPKeyFromPSD reads the bound key out of a connection providerSpecificData
// blob. The JWK rides as a JSON string: the connection blob is flattened to
// string fields on its way into a refresh (oauth.StringMap), so a nested map
// would be dropped. The second result is false when the blob carries no
// usable key, which is how a connection created before DPoP existed reports
// itself.
func DPoPKeyFromPSD(psd map[string]string) (*DPoPKey, bool) {
	raw, ok := psd[googleAiPlanDPoPKeyField]
	if !ok || strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var jwk struct {
		Kty string `json:"kty"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Y   string `json:"y"`
		D   string `json:"d"`
	}
	if err := json.Unmarshal([]byte(raw), &jwk); err != nil {
		return nil, false
	}
	if jwk.Kty != "EC" || jwk.Crv != "P-256" {
		return nil, false
	}
	x, ok := dpopCoord(jwk.X)
	if !ok {
		return nil, false
	}
	y, ok := dpopCoord(jwk.Y)
	if !ok {
		return nil, false
	}
	d, ok := dpopCoord(jwk.D)
	if !ok {
		return nil, false
	}
	// The private scalar derives the key's own public point; a JWK whose x/y
	// disagree with it would sign proofs the endpoint cannot verify, so the
	// stored public half is checked rather than trusted.
	parsed, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	if err != nil {
		return nil, false
	}
	point, err := parsed.PublicKey.Bytes()
	if err != nil || len(point) != lenUncompressedPoint || point[0] != uncompressedPrefix {
		return nil, false
	}
	if !bytes.Equal(point[1:1+dpopCoordBytes], x) || !bytes.Equal(point[1+dpopCoordBytes:], y) {
		return nil, false
	}
	return &DPoPKey{private: parsed}, true
}

// dpopCoordBytes is the fixed width of a P-256 coordinate.
const dpopCoordBytes = 32

// lenUncompressedPoint is the length of an uncompressed P-256 point.
const lenUncompressedPoint = 1 + 2*dpopCoordBytes

// uncompressedPrefix marks the point encoding JOSE uses.
const uncompressedPrefix = 0x04

// dpopCoord decodes one JWK coordinate. A coordinate of the wrong length is
// not a P-256 key: it would produce proofs the endpoint cannot verify.
func dpopCoord(encoded string) ([]byte, bool) {
	raw, err := dpopB64url.DecodeString(encoded)
	if err != nil || len(raw) != dpopCoordBytes {
		return nil, false
	}
	return raw, true
}

// PSDFields returns the providerSpecificData members that persist this key:
// the private JWK as one JSON string, since the connection blob flattens to
// string fields on its way into a refresh.
func (k *DPoPKey) PSDFields() map[string]string {
	jwk := map[string]string{
		"kty": "EC",
		"crv": "P-256",
		"x":   dpopB64url.EncodeToString(k.x()),
		"y":   dpopB64url.EncodeToString(k.y()),
		// A private JWK member: never leave this package. It is sealed with
		// the rest of the connection payload by the vault.
		"d": dpopB64url.EncodeToString(k.d()),
	}
	raw, err := json.Marshal(jwk)
	if err != nil {
		return map[string]string{googleAiPlanDPoPKeyField: ""}
	}
	return map[string]string{googleAiPlanDPoPKeyField: string(raw)}
}

// point returns the uncompressed public point (0x04 || X || Y), or zeros when
// the key cannot be encoded.
func (k *DPoPKey) point() []byte {
	raw, err := k.private.PublicKey.Bytes()
	if err != nil || len(raw) != lenUncompressedPoint || raw[0] != uncompressedPrefix {
		return make([]byte, lenUncompressedPoint)
	}
	return raw
}

// x returns the public point's X coordinate in its 32-byte form.
func (k *DPoPKey) x() []byte { return k.point()[1 : 1+dpopCoordBytes] }

// y returns the public point's Y coordinate in its 32-byte form.
func (k *DPoPKey) y() []byte { return k.point()[1+dpopCoordBytes:] }

// d returns the private scalar in its 32-byte form, or zeros when the key
// cannot be encoded.
func (k *DPoPKey) d() []byte {
	raw, err := k.private.Bytes()
	if err != nil || len(raw) != dpopCoordBytes {
		return make([]byte, dpopCoordBytes)
	}
	return raw
}

// publicJWK is the jwk header member of a proof: public coordinates only.
func (k *DPoPKey) publicJWK() map[string]any {
	return map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   dpopB64url.EncodeToString(k.x()),
		"y":   dpopB64url.EncodeToString(k.y()),
	}
}

type dpopProofClaims struct {
	JTI   string `json:"jti"`
	HTM   string `json:"htm"`
	HTU   string `json:"htu"`
	IAT   int64  `json:"iat"`
	Nonce string `json:"nonce,omitempty"`
}

// dpopProofHeader is the JOSE header of one proof. Only the public members
// ride along: a server rejects a header carrying d, ext or key_ops.
type dpopProofHeader struct {
	Typ string         `json:"typ"`
	Alg string         `json:"alg"`
	JWK map[string]any `json:"jwk"`
}

// Proof signs a DPoP proof for a POST to url. jti is the caller's: the code
// exchange derives it from the authorization code (a random one burns the
// single-use code), the refresh path mints a random one.
func (k *DPoPKey) Proof(url, jti string, iat int64, nonce string) (string, error) {
	// htu is the origin plus path, never the query: a proof is bound to the
	// endpoint, and Google re-checks it on every request to that endpoint.
	htu := url
	if i := strings.IndexByte(htu, '?'); i >= 0 {
		htu = htu[:i]
	}
	header, err := json.Marshal(dpopProofHeader{
		Typ: "dpop+jwt",
		Alg: "ES256",
		JWK: k.publicJWK(),
	})
	if err != nil {
		return "", fmt.Errorf("marshal dpop header: %w", err)
	}
	claims, err := json.Marshal(dpopProofClaims{
		JTI: jti, HTM: http.MethodPost, HTU: htu, IAT: iat, Nonce: nonce,
	})
	if err != nil {
		return "", fmt.Errorf("marshal dpop claims: %w", err)
	}
	signingInput := dpopB64url.EncodeToString(header) + "." + dpopB64url.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	// JOSE wants the fixed R||S form, not ASN.1 DER.
	r, s, err := ecdsa.Sign(rand.Reader, k.private, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign dpop proof: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + dpopB64url.EncodeToString(sig), nil
}

// VerifyProof checks a proof's signature against the key's public part. Only
// tests and an operator diagnosing a hand-rolled proof need it: Google is the
// verifier on the wire.
func (k *DPoPKey) VerifyProof(proof string) error {
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		return fmt.Errorf("dpop proof has %d segments, want 3", len(parts))
	}
	sig, err := dpopB64url.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return fmt.Errorf("dpop proof signature is not a 64-byte R||S value")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(&k.private.PublicKey, digest[:], r, s) {
		return fmt.Errorf("dpop proof signature does not verify")
	}
	return nil
}

// sha256Base64Url is the digest helper the exchange jti and the OIDC nonce
// both need (upstream sha256Base64Url).
func sha256Base64Url(text string) string {
	sum := sha256.Sum256([]byte(text))
	return dpopB64url.EncodeToString(sum[:])
}

// randomDPoPJTI mints the refresh path's jti (upstream randomJti).
func randomDPoPJTI() string {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return sha256Base64Url(fmt.Sprintf("%d", time.Now().UnixNano()))
	}
	return dpopB64url.EncodeToString(buf)
}
