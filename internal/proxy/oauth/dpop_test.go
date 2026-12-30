package oauth

import (
	"encoding/base64"
	json "encoding/json/v2"
	"strings"
	"testing"
)

// TestGoogleAiPlanDPoPProofShape pins the proof's contract (RFC 9449 §4.2,
// upstream signDpopProof): header, claims and signature each carry exactly
// what a token endpoint checks.
func TestGoogleAiPlanDPoPProofShape(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	const tokenURL = "https://oauth2.googleapis.com/token"
	proof, err := key.Proof(tokenURL, "jti-123", 1700000000, "server-nonce")
	if err != nil {
		t.Fatalf("sign proof: %v", err)
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d segments, want 3: %q", len(parts), proof)
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	var header struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
		JWK struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
			D   string `json:"d"`
		} `json:"jwk"`
	}
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		t.Fatalf("parse header: %v", err)
	}
	if header.Typ != "dpop+jwt" || header.Alg != "ES256" {
		t.Errorf("header typ/alg = %q/%q, want dpop+jwt/ES256", header.Typ, header.Alg)
	}
	if header.JWK.Kty != "EC" || header.JWK.Crv != "P-256" || header.JWK.X == "" || header.JWK.Y == "" {
		t.Errorf("header jwk = %+v, want a P-256 public key", header.JWK)
	}
	// The private member must never ride the wire: servers reject it.
	if header.JWK.D != "" {
		t.Errorf("header jwk carries the private d member: %q", header.JWK.D)
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var claims struct {
		JTI   string `json:"jti"`
		HTM   string `json:"htm"`
		HTU   string `json:"htu"`
		IAT   int64  `json:"iat"`
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatalf("parse claims: %v", err)
	}
	if claims.JTI != "jti-123" || claims.HTM != "POST" || claims.HTU != tokenURL ||
		claims.IAT != 1700000000 || claims.Nonce != "server-nonce" {
		t.Errorf("claims = %+v, want jti-123/POST/%s/1700000000/server-nonce", claims, tokenURL)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("signature is %d bytes (not the 64-byte R||S JOSE form): %v", len(sig), err)
	}
	if err := key.VerifyProof(proof); err != nil {
		t.Errorf("proof does not verify against its own key: %v", err)
	}
	// htu keeps the origin and path only: a proof is bound to the endpoint.
	queryProof, err := key.Proof(tokenURL+"?alt=json", "jti", 1, "")
	if err != nil {
		t.Fatalf("sign proof with query: %v", err)
	}
	segments := strings.Split(queryProof, ".")
	queryClaims, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		t.Fatalf("decode query-proof claims: %v", err)
	}
	if !strings.Contains(string(queryClaims), `"htu":"`+tokenURL+`"`) {
		t.Errorf("htu must drop the query string: %s", queryClaims)
	}
	if strings.Contains(string(queryClaims), "alt=json") {
		t.Errorf("htu must drop the query string: %s", queryClaims)
	}
	// A nonce-less proof omits the member rather than sending an empty one.
	if strings.Contains(string(queryClaims), "nonce") {
		t.Errorf("a proof without a nonce must omit the member: %s", queryClaims)
	}
}

// TestGoogleAiPlanDPoPKeySurvivesTheConnectionBlob proves the stored key is
// the key that signs the next redeem: the JWK round-trips through
// providerSpecificData unchanged.
func TestGoogleAiPlanDPoPKeySurvivesTheConnectionBlob(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	jwk := key.PSDFields()["dpopJwk"]
	if jwk == "" {
		t.Fatal("PSDFields returned no dpopJwk")
	}
	reloaded, ok := DPoPKeyFromPSD(map[string]string{"dpopJwk": jwk})
	if !ok {
		t.Fatalf("stored JWK did not reload: %q", jwk)
	}
	proof, err := reloaded.Proof("https://oauth2.googleapis.com/token", "jti-rt", 1, "nonce-rt")
	if err != nil {
		t.Fatalf("sign with the reloaded key: %v", err)
	}
	// The original key's public half verifies the reloaded key's proof.
	if err := key.VerifyProof(proof); err != nil {
		t.Errorf("reloaded key signed a proof the original key rejects: %v", err)
	}
}

// TestGoogleAiPlanDPoPKeyRejectsUnusableBlobs covers the blobs a connection
// can actually carry: absent, hand-edited or from a build that never minted
// one. Each must report "no key" instead of signing an unusable proof.
func TestGoogleAiPlanDPoPKeyRejectsUnusableBlobs(t *testing.T) {
	key, err := GenerateDPoPKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	good := key.PSDFields()["dpopJwk"]
	blobs := map[string]map[string]string{
		"absent":      nil,
		"empty":       {"dpopJwk": ""},
		"not json":    {"dpopJwk": "not-a-jwk"},
		"wrong kty":   {"dpopJwk": strings.Replace(good, `"kty":"EC"`, `"kty":"RSA"`, 1)},
		"wrong crv":   {"dpopJwk": strings.Replace(good, `"crv":"P-256"`, `"crv":"P-384"`, 1)},
		"no private":  {"dpopJwk": strings.Replace(good, `"d":"`, `"D":"`, 1)},
		"short coord": {"dpopJwk": strings.Replace(good, `"x":"`, `"x":"AAAA`, 1)},
	}
	for name, psd := range blobs {
		if _, ok := DPoPKeyFromPSD(psd); ok {
			t.Errorf("%s: DPoPKeyFromPSD accepted an unusable key", name)
		}
	}
}

// TestGoogleAiPlanSha256Base64Url pins the two digests the flow derives: the
// exchange jti and the OIDC nonce.
func TestGoogleAiPlanSha256Base64Url(t *testing.T) {
	// sha256("") in unpadded base64url.
	if got := sha256Base64Url(""); got != "47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU" {
		t.Errorf("sha256Base64Url(\"\") = %q", got)
	}
	if got := sha256Base64Url("abc"); len(got) != 43 || strings.ContainsAny(got, "+/=") {
		t.Errorf("sha256Base64Url(\"abc\") = %q, want 43 unpadded base64url chars", got)
	}
}
