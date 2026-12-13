package executor

// Zed's auth is a two-stage exchange: a long-lived credential is traded for a
// short-lived LLM token, the token is trusted until it expires, and a new one is
// minted when it does not.
//
// None of that depends on how a request is shaped or how a reply is translated, so
// it sits beside the forwarder rather than inside it — and the file that serves a
// Zed completion stays a file about serving completions.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// zedTokenCacheEntry is one minted LLM token and the moment it stops being
// trusted.
type zedTokenCacheEntry struct {
	token     string
	expiresAt time.Time
}

var (
	zedTokenMu    sync.Mutex
	zedTokenCache = map[string]zedTokenCacheEntry{}
)

// zedTokenCacheKey identifies one credential. The access token is hashed so
// the raw credential never becomes a map key.
func zedTokenCacheKey(origin string, creds providers.ZedCredentials) string {
	sum := sha256.Sum256([]byte(creds.AccessToken))
	return origin + "|" + creds.UserID + "|" + creds.OrganizationID + "|" + hex.EncodeToString(sum[:])
}

// zedCatalogCacheKey hashes the credential so a raw access token never becomes
// a map key. Mirrors the token cache key's isolation across accounts/origins.
func zedCatalogCacheKey(origin string, creds providers.ZedCredentials) string {
	sum := sha256.Sum256([]byte(creds.AccessToken))
	return origin + "|" + creds.UserID + "|" + creds.OrganizationID + "|" + hex.EncodeToString(sum[:])
}

// zedLLMToken returns a valid layer-2 token, minting one when the cache is
// cold, the cached one expired, or force is set (a 401 says the token we sent
// is not trusted even if its exp claim says otherwise).
func zedLLMToken(ctx context.Context, client *http.Client, origin string, creds providers.ZedCredentials, force bool) (string, error) {
	key := zedTokenCacheKey(origin, creds)
	if !force {
		zedTokenMu.Lock()
		cached, ok := zedTokenCache[key]
		zedTokenMu.Unlock()
		if ok && time.Now().Before(cached.expiresAt) {
			return cached.token, nil
		}
	}

	token, expiresAt, err := zedMintLLMToken(ctx, client, origin, creds)
	if err != nil {
		return "", err
	}
	zedTokenMu.Lock()
	zedTokenCache[key] = zedTokenCacheEntry{token: token, expiresAt: expiresAt}
	zedTokenMu.Unlock()
	return token, nil
}

// zedMintLLMToken exchanges the account token for an LLM token. The exchange
// goes through proxy.DoRequest so it inherits the connection's egress rules,
// the TLS fallback and the transient-retry policy like every other call.
func zedMintLLMToken(ctx context.Context, client *http.Client, origin string, creds providers.ZedCredentials) (string, time.Time, error) {
	payload, err := json.Marshal(map[string]any{"organization_id": creds.OrganizationID})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("zed: marshal llm token request: %w", err)
	}
	headers := map[string]string{
		"Content-Type":  "application/json",
		"Authorization": providers.ZedAuthHeader(creds),
	}
	if creds.SystemID != "" {
		headers[providers.ZedSystemIDHeader] = creds.SystemID
	}
	resp, err := proxy.DoRequest(ctx, client, http.MethodPost, origin+providers.ZedLLMTokensPath, headers, payload)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("zed: llm token request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("zed: read llm token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: raw, Header: resp.Header}
	}
	var parsed struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", time.Time{}, fmt.Errorf("zed: parse llm token response: %w", err)
	}
	if parsed.Token == "" {
		return "", time.Time{}, &proxy.UpstreamError{
			StatusCode: http.StatusBadGateway,
			Body:       []byte(`{"error":{"message":"zed: llm token response carried no token","type":"upstream_error","code":502}}`),
			Header:     resp.Header,
		}
	}
	return parsed.Token, zedTokenExpiry(parsed.Token, time.Now()), nil
}

// zedTokenExpiry reads the JWT's exp claim. A token whose payload cannot be
// read is still cached, but only for the conservative default window.
func zedTokenExpiry(token string, now time.Time) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return now.Add(zedLLMTokenTTL)
	}
	payload, err := zedDecodeTokenSegment(parts[1])
	if err != nil {
		return now.Add(zedLLMTokenTTL)
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp == 0 {
		return now.Add(zedLLMTokenTTL)
	}
	expiry := time.Unix(claims.Exp, 0)
	if !expiry.After(now.Add(zedLLMTokenSkew)) {
		return now.Add(zedLLMTokenSkew)
	}
	return expiry
}

// zedDecodeTokenSegment decodes a JWT segment, accepting both the unpadded
// base64url Zed issues and a padded variant (the token is echoed back from the
// desktop client, which has shipped both).
func zedDecodeTokenSegment(seg string) ([]byte, error) {
	if decoded, err := base64.RawURLEncoding.DecodeString(seg); err == nil {
		return decoded, nil
	}
	return base64.URLEncoding.DecodeString(seg)
}
