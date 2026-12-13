package media

import (
	"bytes"
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/log"
)

// ucMintSession mints the 60s Clerk __session JWT from the durable __client
// cookie. Newer Clerk clients ship a __client JWT without a sid claim, so the
// session id falls back to GET /v1/client's session list; Clerk rotates
// __client on every call, and the rotated value is returned so the caller can
// persist it back onto the connection.
func ucMintSession(ctx context.Context, cookieHeader string) (*ucSession, error) {
	jar := parseUcCookieJar(cookieHeader)
	client, hasClient := jar["__client"]
	if !hasClient || client == "" {
		return nil, ucFail(401, "UC credential missing the __client cookie — paste the full uncensored.com Cookie header from a logged-in session")
	}
	clerkHeaders := func() map[string]string {
		return map[string]string{
			"Cookie":  jar.header(),
			"Origin":  ucOrigin,
			"Referer": ucOrigin + "/",
			"Accept":  "application/json",
		}
	}

	sid := ""
	rotated := ""
	if claims := ucDecodeJWT(client); claims != nil {
		if s, _ := claims["sid"].(string); s != "" {
			sid = s
		}
	}
	if sid == "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			ucClerkFAPI+"/v1/client?_clerk_js_version="+ucClerkJSVer, nil)
		if err == nil {
			for k, v := range clerkHeaders() {
				req.Header.Set(k, v)
			}
			if resp, err := ucHTTPClient.Do(req); err == nil {
				rotated = ucReadSetCookie(resp, "__client")
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				var payload struct {
					Response struct {
						Sessions []struct {
							ID     string `json:"id"`
							Status string `json:"status"`
						} `json:"sessions"`
					} `json:"response"`
					Client struct {
						Sessions []struct {
							ID     string `json:"id"`
							Status string `json:"status"`
						} `json:"sessions"`
					} `json:"client"`
					Sessions []struct {
						ID     string `json:"id"`
						Status string `json:"status"`
					} `json:"sessions"`
				}
				if json.Unmarshal(body, &payload) == nil {
					sessions := payload.Response.Sessions
					if len(sessions) == 0 {
						sessions = payload.Client.Sessions
					}
					if len(sessions) == 0 {
						sessions = payload.Sessions
					}
					for _, s := range sessions {
						if s.Status == "active" || sid == "" {
							if s.Status == "active" {
								sid = s.ID
							} else if sid == "" {
								sid = s.ID
							}
						}
					}
				}
			}
		}
	}
	if sid == "" {
		return nil, ucFail(401, "UC Clerk session not found — the __client cookie has no active session. Log in again and re-paste the Cookie header")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		ucClerkFAPI+"/v1/client/sessions/"+sid+"/tokens?_clerk_js_version="+ucClerkJSVer,
		strings.NewReader(""))
	if err != nil {
		return nil, ucFail(502, "UC Clerk token mint failed")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ucOrigin)
	req.Header.Set("Referer", ucOrigin+"/")
	req.Header.Set("Cookie", jar.header())
	resp, err := ucHTTPClient.Do(req)
	if err != nil {
		return nil, ucFail(502, "UC Clerk token mint failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, ucFail(resp.StatusCode, "UC Clerk token mint failed (HTTP %d) %s", resp.StatusCode, detail)
	}
	if rotatedNow := ucReadSetCookie(resp, "__client"); rotatedNow != "" {
		rotated = rotatedNow
	}
	var body struct {
		JWT string `json:"jwt"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if json.Unmarshal(raw, &body) != nil || body.JWT == "" {
		return nil, ucFail(502, "UC Clerk token mint returned no jwt")
	}
	uid := ""
	if claims := ucDecodeJWT(body.JWT); claims != nil {
		uid, _ = claims["uid"].(string)
	}
	return &ucSession{jwt: body.JWT, uid: uid, rotatedClient: rotated}, nil
}

// ucReadSetCookie reads one Set-Cookie value off a response.
func ucReadSetCookie(resp *http.Response, name string) string {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == name {
			return cookie.Value
		}
	}
	return ""
}

// ucWithRotatedClient swaps the __client value inside a stored Cookie header;
// "" means no rotation happened.
func ucWithRotatedClient(cookieHeader, rotated string) string {
	if rotated == "" {
		return ""
	}
	jar := parseUcCookieJar(cookieHeader)
	if jar["__client"] == rotated {
		return ""
	}
	jar["__client"] = rotated
	return jar.header()
}

// ucPollResult HEAD-polls the pre-determined result URL until it serves 200.
// A 4xx other than 429 is logged and polling continues — the artifact can
// appear after a transient probe failure.
func ucPollResult(ctx context.Context, url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(ucPollInterval):
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Referer", ucOrigin+"/")
		resp, err := ucHTTPClient.Do(req)
		if err != nil {
			continue // transient network — keep polling
		}
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status == http.StatusOK {
			return nil
		}
		if status >= 400 && status < 500 && status != http.StatusTooManyRequests {
			log.Warn("media", "uc-web result poll got HTTP status", "status", status)
		}
	}
	return errors.New("UC result did not become available in time")
}

// ucDownload fetches the finished artifact as base64.
func ucDownload(ctx context.Context, url string) (b64, mime string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Referer", ucOrigin+"/")
	resp, err := ucHTTPClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", ucFail(502, "UC result download failed (HTTP %d)", resp.StatusCode)
	}
	buf, err := io.ReadAll(io.LimitReader(resp.Body, 100<<20))
	if err != nil {
		return "", "", err
	}
	mime = strings.Split(resp.Header.Get("Content-Type"), ";")[0]
	if mime == "" || mime == "application/octet-stream" {
		mime = http.DetectContentType(buf)
	}
	return base64.StdEncoding.EncodeToString(buf), mime, nil
}

var ucDataURLRE = regexp.MustCompile(`^data:[^;]*;base64,(.*)$`)

// ucResolveImageBytes decodes an input image reference (data URL, http(s) URL,
// or bare base64).
func ucResolveImageBytes(ctx context.Context, ref string) ([]byte, error) {
	if m := ucDataURLRE.FindStringSubmatch(ref); m != nil {
		return base64.StdEncoding.DecodeString(m[1])
	}
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "image/*")
		req.Header.Set("User-Agent", ucBrowserUA)
		resp, err := visionImageDownloadClient().Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, ucFail(502, "input image download failed (HTTP %d)", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	}
	return base64.StdEncoding.DecodeString(ref)
}

// withUcSession mints the Clerk session over a uc-web connection, persists a
// rotated __client cookie, and runs fn with the minted JWT.
func (h *MediaHandler) withUcSession(ctx context.Context, fn func(*ucSession) (string, string, error)) (string, string, error) {
	conn, connData, err := h.ChatH.GetBestConnectionWithContext(ctx, "uc-web", "", nil, "")
	if err != nil || connData == nil {
		return "", "", fmt.Errorf("no active connection for uc-web: %w", err)
	}
	cookieHeader := chat.ExtractAPIKey(connData)
	session, err := ucMintSession(ctx, cookieHeader)
	if err != nil {
		return "", "", err
	}
	if next := ucWithRotatedClient(cookieHeader, session.rotatedClient); next != "" && conn != nil && h.Repo != nil {
		if data := updateUcCookieHeader(conn.Data, next); data != "" {
			_ = h.Repo.UpdateConnectionData(ctx, conn.ID, data)
		}
	}
	if h.Repo != nil && conn != nil {
		_ = h.Repo.UpdateConnectionLastUsed(conn.ID)
	}
	return fn(session)
}

// updateUcCookieHeader swaps the apiKey inside a connection's stored data
// JSON; "" means nothing changed or the row could not be rewritten.
func updateUcCookieHeader(connData, nextCookie string) string {
	if connData == "" {
		return ""
	}
	var m map[string]any
	if json.Unmarshal([]byte(connData), &m) != nil || m == nil {
		return ""
	}
	m["apiKey"] = nextCookie
	out, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(out)
}

// ucPostJSON posts a JSON body and reads the response's result URL plus its
// optional timeout_seconds.
func ucPostJSON(ctx context.Context, url string, headers map[string]string, payload map[string]any) (string, time.Duration, error) {
	var out struct {
		URL            string  `json:"url"`
		TimeoutSeconds float64 `json:"timeout_seconds"`
	}
	if err := ucPostJSONInto(ctx, url, headers, payload, &out); err != nil {
		return "", 0, err
	}
	if out.URL == "" {
		return "", 0, ucFail(502, "UC response carried no result url")
	}
	timeout := ucPollTimeout
	if out.TimeoutSeconds > 0 {
		timeout = time.Duration(out.TimeoutSeconds * float64(time.Second))
	}
	return out.URL, timeout, nil
}

func ucPostJSONInto(ctx context.Context, url string, headers map[string]string, payload map[string]any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, fmt.Sprint(v))
	}
	resp, err := ucHTTPClient.Do(req)
	if err != nil {
		return ucFail(502, "UC request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return ucFail(resp.StatusCode, "UC request failed (HTTP %d) %s", resp.StatusCode, detail)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return ucFail(502, "UC response was not valid JSON")
	}
	return nil
}
