// Package cursorsession holds the Cursor IDE session primitives the chat
// lane and the OAuth refresher share: the safe-storage secret envelope,
// the session_rt_ refresh with a P-256 DPoP proof, and the Connect trailer
// error decode (port of open-sse/utils/cursorSession.js at upstream
// decolua/9router 0518d09cb91816afb82149ea0deecdc464f8203a).
//
// It lives below internal/proxy/executor and internal/proxy/oauth because
// both must call it: the executor refreshes on the request path and the
// oauth package drives the background ticker, and the executor cannot be
// imported from there.
package cursorsession

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/pbkdf2"
)

const (
	// SafeStoragePrefix marks a token still wrapped in Cursor's Electron
	// safeStorage envelope. Shipped as a bearer it can only 401, so the
	// lane refuses it instead.
	SafeStoragePrefix = "cursor-safe-storage:v1:"
	// SessionRefreshPrefix marks a refresh token redeemable at Cursor's
	// token endpoint.
	SessionRefreshPrefix = "session_rt_"
	// RefreshLead is how close to expiry a session counts as needing
	// refresh.
	RefreshLead = 60 * time.Second

	safeStorageSalt       = "saltysalt"
	safeStorageIterations = 1003
)

// TokenURL is Cursor's OAuth token endpoint (DPoP-bound). A var so tests
// can point at a fake upstream.
var TokenURL = "https://api2.cursor.sh/oauth/token"

// ErrEncryptedToken is the refusal for a safe-storage-wrapped token.
var ErrEncryptedToken = errors.New("cursor access token is still encrypted at rest (cursor-safe-storage); import the decrypted session")

// IsEncryptedSecret reports whether a stored secret is still wrapped in the
// safe-storage envelope.
func IsEncryptedSecret(value string) bool {
	return strings.HasPrefix(value, SafeStoragePrefix)
}

func safeStorageKey(password string) []byte {
	return pbkdf2.Key([]byte(password), []byte(safeStorageSalt), safeStorageIterations, 16, sha1.New)
}

// EncryptSafeStorage wraps a secret the way Cursor's IDE does, so an
// operator (or a test) can produce an encrypted-at-rest value without the
// Mac keychain.
func EncryptSafeStorage(plaintext, password string) string {
	block, err := aes.NewCipher(safeStorageKey(password))
	if err != nil {
		return ""
	}
	iv := bytes.Repeat([]byte{0x20}, 16)
	pad := aes.BlockSize - len(plaintext)%aes.BlockSize
	padded := make([]byte, len(plaintext)+pad)
	copy(padded, plaintext)
	for i := len(plaintext); i < len(padded); i++ {
		padded[i] = byte(pad)
	}
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	blob := append([]byte("v10"), out...)
	return SafeStoragePrefix + base64.StdEncoding.EncodeToString(blob)
}

// DecryptElectronSafeStorage decrypts a v10/v11 Electron secret blob.
func DecryptElectronSafeStorage(blob []byte, password string) (string, error) {
	if len(blob) < 16 || !bytes.HasPrefix(blob, []byte("v10")) && !bytes.HasPrefix(blob, []byte("v11")) {
		return "", errors.New("cursor safe-storage value is not an Electron secret")
	}
	body := blob[3:]
	if len(body)%aes.BlockSize != 0 {
		return "", errors.New("cursor safe-storage value is not a valid CBC payload")
	}
	block, err := aes.NewCipher(safeStorageKey(password))
	if err != nil {
		return "", err
	}
	iv := bytes.Repeat([]byte{0x20}, 16)
	out := make([]byte, len(body))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, body)
	pad := int(out[len(out)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(out) {
		return "", errors.New("cursor safe-storage padding is invalid")
	}
	return string(out[:len(out)-pad]), nil
}

// DecryptSafeStorage unwraps a cursor-safe-storage:v1: value.
func DecryptSafeStorage(wrapped, password string) (string, error) {
	if !IsEncryptedSecret(wrapped) {
		return "", errors.New("cursor secret is not a cursor-safe-storage value")
	}
	blob, err := base64.StdEncoding.DecodeString(wrapped[len(SafeStoragePrefix):])
	if err != nil {
		return "", err
	}
	return DecryptElectronSafeStorage(blob, password)
}

// DPoPJWK is a P-256 private JWK as JOSE spells it.
type DPoPJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d"`
}

// IsDPoPJWK validates the private-JWK shape (upstream isDpopPrivateJwk).
func IsDPoPJWK(jwk DPoPJWK) bool {
	return jwk.Kty == "EC" && jwk.Crv == "P-256" &&
		jwk.X != "" && jwk.Y != "" && jwk.D != ""
}

// DPoPJWKFromMaterial maps a stored DPoP key onto a private JWK. It accepts
// the JWK itself, the webcrypto-p256 wrapper the IDE writes (public
// members plus privateKeyD), and a JSON string of either (refreshers
// receive providerSpecificData flattened to strings).
func DPoPJWKFromMaterial(raw any) (DPoPJWK, bool) {
	switch m := raw.(type) {
	case map[string]any:
		jwk := DPoPJWK{
			Kty: asString(m["kty"]),
			Crv: asString(m["crv"]),
			X:   asString(m["x"]),
			Y:   asString(m["y"]),
			D:   asString(m["d"]),
		}
		if IsDPoPJWK(jwk) {
			return jwk, true
		}
		if asString(m["kind"]) == "webcrypto-p256" {
			pub, _ := m["publicJwk"].(map[string]any)
			wrapped := DPoPJWK{
				Kty: asString(pub["kty"]),
				Crv: asString(pub["crv"]),
				X:   asString(pub["x"]),
				Y:   asString(pub["y"]),
				D:   asString(m["privateKeyD"]),
			}
			if IsDPoPJWK(wrapped) {
				return wrapped, true
			}
		}
	case string:
		var decoded map[string]any
		if jsonv2.Unmarshal([]byte(m), &decoded) == nil {
			return DPoPJWKFromMaterial(decoded)
		}
	}
	return DPoPJWK{}, false
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func (j DPoPJWK) privateKey() (*ecdsa.PrivateKey, error) {
	d, err := base64.RawURLEncoding.DecodeString(j.D)
	if err != nil {
		return nil, fmt.Errorf("dpop jwk d: %w", err)
	}
	x, err := base64.RawURLEncoding.DecodeString(j.X)
	if err != nil {
		return nil, fmt.Errorf("dpop jwk x: %w", err)
	}
	y, err := base64.RawURLEncoding.DecodeString(j.Y)
	if err != nil {
		return nil, fmt.Errorf("dpop jwk y: %w", err)
	}
	if len(x) != 32 || len(y) != 32 || len(d) != 32 {
		return nil, errors.New("dpop jwk coordinates must be 32 bytes")
	}
	// ParseRawPrivateKey derives the public half from d and validates the
	// scalar, so the raw coordinates never touch key fields.
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
}

// SignDpopProof signs a DPoP proof JWT for a POST to targetURL (upstream
// signDpopProof). The signature is the raw R||S form JOSE requires, not
// the ASN.1 DER ecdsa.Sign returns.
func SignDpopProof(jwk DPoPJWK, targetURL string, now time.Time) (string, error) {
	key, err := jwk.privateKey()
	if err != nil {
		return "", err
	}
	target, err := url.Parse(targetURL)
	if err != nil {
		return "", fmt.Errorf("dpop target url: %w", err)
	}
	header := map[string]any{
		"typ": "dpop+jwt",
		"alg": "ES256",
		"jwk": map[string]any{"kty": jwk.Kty, "crv": jwk.Crv, "x": jwk.X, "y": jwk.Y},
	}
	claims := map[string]any{
		"jti": randToken(),
		"htm": http.MethodPost,
		"htu": target.Scheme + "://" + target.Host + target.Path,
		"iat": now.Unix(),
	}
	headerJSON, err := jsonv2.Marshal(header)
	if err != nil {
		return "", err
	}
	claimsJSON, err := jsonv2.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := b64URL(headerJSON) + "." + b64URL(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + b64URL(sig), nil
}

func b64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func randToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return b64URL(b[:])
}

// AccessTokenExpiresAt decodes a Cursor access token's exp claim, or
// returns the zero time when the token is not a JWT.
func AccessTokenExpiresAt(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload := parts[1]
	if l := len(payload) % 4; l > 0 {
		payload += strings.Repeat("=", 4-l)
	}
	data, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		data, err = base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			return time.Time{}, false
		}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := jsonv2.Unmarshal(data, &claims); err != nil || claims.Exp == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

// NeedsRefresh mirrors upstream cursorSessionNeedsRefresh: only a
// session_rt_ login bound to a DPoP key whose JWT is inside the lead
// window needs one; anything else serves as-is.
func NeedsRefresh(accessToken, refreshToken string, dpopJWK any, now time.Time) bool {
	if !strings.HasPrefix(refreshToken, SessionRefreshPrefix) {
		return false
	}
	if _, ok := DPoPJWKFromMaterial(dpopJWK); !ok {
		return false
	}
	exp, ok := AccessTokenExpiresAt(accessToken)
	if !ok {
		return false
	}
	return !exp.After(now.Add(RefreshLead))
}

// Result is a redeemed session.
type Result struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
	TokenType    string
}

// Refresh redeems a session_rt_ refresh token at Cursor's token endpoint
// with a DPoP proof (upstream refreshCursorSession).
func Refresh(ctx context.Context, client *http.Client, refreshToken string, dpopJWK any, now time.Time) (*Result, error) {
	if !strings.HasPrefix(refreshToken, SessionRefreshPrefix) {
		return nil, nil
	}
	jwk, ok := DPoPJWKFromMaterial(dpopJWK)
	if !ok {
		return nil, errors.New("cursor_dpop_key_missing")
	}
	proof, err := SignDpopProof(jwk, TokenURL, now)
	if err != nil {
		return nil, err
	}
	body, err := jsonv2.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("DPoP", proof)
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var wire struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		TokenType    string `json:"token_type"`
		Error        string `json:"error"`
	}
	_ = jsonv2.Unmarshal(raw, &wire)
	if resp.StatusCode != http.StatusOK || wire.AccessToken == "" {
		msg := wire.Error
		if msg == "" {
			msg = "cursor_refresh_failed"
		}
		return nil, fmt.Errorf("cursor session refresh failed: %s (status %d)", msg, resp.StatusCode)
	}
	out := &Result{
		AccessToken:  wire.AccessToken,
		RefreshToken: wire.RefreshToken,
		TokenType:    wire.TokenType,
	}
	if out.RefreshToken == "" {
		out.RefreshToken = refreshToken
	}
	if out.TokenType == "" {
		out.TokenType = "DPoP"
	}
	if wire.ExpiresIn > 0 {
		out.ExpiresIn = wire.ExpiresIn
	} else if exp, ok := AccessTokenExpiresAt(wire.AccessToken); ok {
		if secs := int(time.Until(exp).Seconds()); secs > 1 {
			out.ExpiresIn = secs
		} else {
			out.ExpiresIn = 1
		}
	} else {
		out.ExpiresIn = 3600
	}
	return out, nil
}

// TrailerError decodes a Connect trailer frame into an error (upstream
// cursorConnectTrailerError). ok=false means the frame was not an error
// document; auth marks the unauthenticated class the lane must surface as
// 401 rather than a generic failure.
func TrailerError(payload []byte) (message string, auth bool, ok bool) {
	if len(payload) == 0 {
		return "", false, false
	}
	buf := payload
	if len(buf) >= 2 && buf[0] == 0x1f && buf[1] == 0x8b {
		if dec, gerr := gunzip(buf); gerr {
			buf = dec
		} else {
			return "", false, false
		}
	}
	text := strings.TrimSpace(string(buf))
	if !strings.HasPrefix(text, "{") {
		return "", false, false
	}
	var doc struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Details []struct {
				Debug struct {
					Error   string `json:"error"`
					Details struct {
						Title  string `json:"title"`
						Detail string `json:"detail"`
					} `json:"details"`
				} `json:"debug"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := jsonv2.Unmarshal([]byte(text), &doc); err != nil || doc.Error.Message == "" && len(doc.Error.Details) == 0 {
		return "", false, false
	}
	code := doc.Error.Code
	var detail string
	if len(doc.Error.Details) > 0 {
		d := doc.Error.Details[0].Debug
		code = d.Error
		if code == "" {
			code = doc.Error.Code
		}
		detail = d.Details.Detail
		if detail == "" {
			detail = d.Details.Title
		}
	}
	var parts []string
	if code != "" && code != "Error" {
		parts = append(parts, code)
	}
	if detail != "" && detail != "Error" {
		parts = append(parts, detail)
	}
	message = strings.Join(parts, ": ")
	if message == "" {
		if doc.Error.Message != "" && doc.Error.Message != "Error" {
			message = doc.Error.Message
		} else {
			message = code
		}
	}
	if message == "" {
		return "", false, false
	}
	return message, code == "ERROR_NOT_LOGGED_IN" || doc.Error.Code == "unauthenticated", true
}

func gunzip(b []byte) ([]byte, bool) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, false
	}
	defer func() { _ = r.Close() }()
	out, err := io.ReadAll(r)
	if err != nil {
		return nil, false
	}
	return out, true
}

// TokenExpiresAtRFC3339 reads an access token's exp claim as the RFC3339
// string a connection row stores (the background ticker and the IsExpired
// lead window key off it). Empty when the token is not a JWT.
func TokenExpiresAtRFC3339(token string) string {
	exp, ok := AccessTokenExpiresAt(token)
	if !ok {
		return ""
	}
	return exp.UTC().Format(time.RFC3339)
}
