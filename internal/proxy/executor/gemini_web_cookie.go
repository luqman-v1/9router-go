package executor

import (
	"crypto/sha1"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"
)

// GeminiWebCookieHeader renders a pasted Gemini Web credential as a Cookie
// header. Exported so the dashboard probe reads the credential exactly the way
// the executor does — a probe that accepted a spelling the executor rejected
// would pass while every chat request failed.
func GeminiWebCookieHeader(apiKey string) string {
	return geminiWebCookieHeader(&Request{APIKey: apiKey})
}

// GeminiWebUserAgent is the client string the executor sends. Exported so the
// probe does not carry a second copy that drifts.
func GeminiWebUserAgent() string { return geminiWebUserAgent }

// GeminiWebAuthorization renders the `authorization` header the site's
// batchexecute endpoint expects from a signed-in caller, or an empty string
// when the credential carries nothing to sign with.
//
// It is exported so the dashboard probe signs its registry call the same way
// the executor does. A signed call is the request a signed-in page makes, so
// it is the one sent — but it is not what decides the served set: measured
// live on 2026-10-21, the site answered the unsigned registry call with the
// same model list.
func GeminiWebAuthorization(cookie string) string {
	return geminiWebSAPISIDHash(cookie, geminiWebOrigin)
}

// GeminiWebHasSAPISID reports whether a credential carries the cookie the
// signed-in calls are signed with.
//
// The signature is what a signed-in page sends, so a credential without it
// is asked as a visitor would be. It is not, on its own, what decides which
// models the session may be served — see GeminiWebHasSessionTimestamp.
func GeminiWebHasSAPISID(cookie string) bool {
	return geminiWebCookieValue(cookie, "SAPISID") != ""
}

// GeminiWebHasSessionTimestamp reports whether a credential carries the
// session timestamp cookie.
//
// `__Secure-1PSIDTS` is the cookie that decides what a session may be
// served, and it is the one the site rotates every few minutes. A header
// without it is answered as an anonymous visitor's, however fresh the rest
// of it is: measured live against gemini.google.com on 2026-10-21, a header
// of `__Secure-1PSID` alone was served Flash-Lite only, and the same header
// with `__Secure-1PSIDTS` added was served the account's four models.
func GeminiWebHasSessionTimestamp(cookie string) bool {
	return geminiWebCookieValue(cookie, "__Secure-1PSIDTS") != ""
}

var geminiWebPlaceholderKeys = map[string]bool{
	"anonymous": true,
	"public":    true,
}

func geminiWebCookieHeader(req *Request) string {
	raw := strings.TrimSpace(req.APIKey)
	if raw == "" || geminiWebPlaceholderKeys[raw] {
		return ""
	}
	if strings.HasPrefix(raw, "[") || strings.HasPrefix(raw, "{") {
		if expanded, ok := geminiWebExpandCookieJSON(raw); ok {
			return expanded
		}
	}
	if strings.Contains(raw, "=") {
		return raw
	}
	return "__Secure-1PSID=" + raw
}

func geminiWebExpandCookieJSON(raw string) (string, bool) {
	var entries []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(raw), &entries); err != nil || len(entries) == 0 {
		return "", false
	}
	parts := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Name == "" {
			continue
		}
		parts = append(parts, entry.Name+"="+entry.Value)
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "; "), true
}

func geminiWebSAPISIDHash(cookie, origin string) string {
	sapisid := geminiWebCookieValue(cookie, "SAPISID")
	if sapisid == "" {
		return ""
	}
	if origin == "" {
		origin = geminiWebOrigin
	}
	seconds := time.Now().Unix()
	sum := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", seconds, sapisid, origin)))
	return fmt.Sprintf("SAPISIDHASH %d_%s", seconds, hex.EncodeToString(sum[:]))
}

func geminiWebCookieValue(header, name string) string {
	for _, part := range strings.Split(header, ";") {
		key, value, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
