package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/log"
)

// Gzip request bodies for the official Anthropic API, ported from
// OmniRoute@v3.8.54 (open-sse/executors/base/gzipRequestBody.ts). Claude Code
// gzips large /v1/messages bodies; the API accepts Content-Encoding: gzip only
// (br, zstd and deflate answer 415), and a long coding session re-uploads
// hundreds of KB to several MB of JSON every turn.
const (
	// GzipRequestBodyMinBytes is the smallest body worth compressing.
	GzipRequestBodyMinBytes = 4096
	// gzipLevel is 3.7x at 27 ms for a 3 MB body; level 6 buys 12% for 2x the CPU.
	gzipLevel = 3
	// gzipMaxLengthPadding is the cap on the random trailing whitespace Claude
	// Code appends to an unsigned body.
	gzipMaxLengthPadding = 256
	// gzipLatchTTL forgets a refused origin after an hour: this process lives
	// for weeks.
	gzipLatchTTL = 1 * time.Hour
	// gzipRejectionBodyReadLimit caps how much of a 400 body is parsed.
	gzipRejectionBodyReadLimit = 8192
	// gzipLatchMaxOrigins bounds the latch map; it is keyed by an origin the
	// caller names, and nothing else evicts it.
	gzipLatchMaxOrigins = 64
)

// gzipTargetHost is the only host whose bodies are compressed. It is a var so
// a test can point the gate at an httptest server, the Go form of OmniRoute's
// ANTHROPIC_URL test seam.
var gzipTargetHost = "api.anthropic.com"

// signedBodyRe matches Claude Code's signed-body marker: the signature covers
// the bytes, so such a body is sent without padding.
var signedBodyRe = regexp.MustCompile(`\bcch=[0-9a-f]{5};`)

// gzipOriginState is one origin's latch: whether gzip is off, and until when.
type gzipOriginState struct {
	disabled bool
	until    time.Time
}

var (
	gzipLatchMu       sync.Mutex
	gzipLatchByOrigin = map[string]gzipOriginState{}
)

// originBase is the origin a URL belongs to, or "" when it cannot be parsed.
func originBase(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ResetGzipLatchForTest forgets which origins refused a gzip body.
func ResetGzipLatchForTest() {
	gzipLatchMu.Lock()
	gzipLatchByOrigin = map[string]gzipOriginState{}
	gzipLatchMu.Unlock()
}

// gzipLatched reports whether origin is currently refusing gzip bodies, and
// drops the entry once its hour is up.
func gzipLatched(origin string) bool {
	gzipLatchMu.Lock()
	defer gzipLatchMu.Unlock()
	state, ok := gzipLatchByOrigin[origin]
	if !ok {
		return false
	}
	if time.Now().Before(state.until) {
		return state.disabled
	}
	delete(gzipLatchByOrigin, origin)
	return false
}

// latchGzipRefusal turns gzip off for origin for gzipLatchTTL.
func latchGzipRefusal(origin string) {
	gzipLatchMu.Lock()
	defer gzipLatchMu.Unlock()
	if len(gzipLatchByOrigin) >= gzipLatchMaxOrigins {
		for key, state := range gzipLatchByOrigin {
			if time.Now().After(state.until) {
				delete(gzipLatchByOrigin, key)
			}
		}
	}
	gzipLatchByOrigin[origin] = gzipOriginState{disabled: true, until: time.Now().Add(gzipLatchTTL)}
}

// gzipDisabledByEnv reports the operator's off switch, read per request like
// upstream reads process.env on every call.
func gzipDisabledByEnv() bool {
	for _, key := range []string{"ROUTER_GZIP_REQUEST_BODIES", "OMNIROUTE_GZIP_REQUEST_BODIES"} {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
		case "0", "false", "off", "no":
			return true
		}
	}
	// A custom CA means a middlebox may re-sign TLS and cannot decode the body.
	return strings.TrimSpace(os.Getenv("NODE_EXTRA_CA_CERTS")) != ""
}

// gzipAllowLoopbackPort relaxes the port rule so a test server on loopback
// qualifies; production never sets it.
var gzipAllowLoopbackPort = false

// isGzipEligibleHost reports whether u is the one host whose bodies are
// compressed — exact host, default port stripped, never a subdomain.
func isGzipEligibleHost(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host != gzipTargetHost {
		return false
	}
	port := u.Port()
	if port == "" || port == "443" {
		return true
	}
	return gzipAllowLoopbackPort && (host == "127.0.0.1" || host == "localhost" || host == "::1")
}

// shouldGzipRequest reports whether body should be sent gzip-compressed to
// targetURL, and the origin any refusal must latch.
func shouldGzipRequest(client *http.Client, targetURL string, headers map[string]string, body []byte) (origin string, ok bool) {
	origin = originBase(targetURL)
	if origin == "" {
		return "", false
	}
	u, err := url.Parse(targetURL)
	if err != nil || !isGzipEligibleHost(u) {
		return "", false
	}
	if len(body) < GzipRequestBodyMinBytes {
		return "", false
	}
	if hasHeaderFold(headers, "Content-Encoding") {
		return "", false
	}
	if gzipDisabledByEnv() || gzipLatched(origin) {
		return "", false
	}
	// A proxy, a TLS-impersonating transport or a strict pool may not decode
	// the body, so those requests stay identity.
	if proxyURLFor(client) != "" || forbidsDirectReplay(client) {
		return "", false
	}
	return origin, true
}

// gzipLengthPadding is Claude Code's random trailing whitespace, "\n" plus up
// to gzipMaxLengthPadding spaces or tabs.
func gzipLengthPadding() []byte {
	padding := make([]byte, 1, gzipMaxLengthPadding+1)
	padding[0] = '\n'
	for range rand.IntN(gzipMaxLengthPadding + 1) {
		padding = append(padding, " \t"[rand.IntN(2)])
	}
	return padding
}

// gzipCompress returns body as a gzip stream, padded unless it is signed.
func gzipCompress(body []byte, signed bool) ([]byte, error) {
	payload := body
	if !signed {
		payload = append(append(make([]byte, 0, len(body)+gzipMaxLengthPadding+1), body...), gzipLengthPadding()...)
	}
	var buf bytes.Buffer
	buf.Grow(len(payload) / 2)
	zw, err := gzip.NewWriterLevel(&buf, gzipLevel)
	if err != nil {
		return nil, err
	}
	if _, err = zw.Write(payload); err != nil {
		return nil, err
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// gzipHeaders copies headers without any Content-Length casing and pins
// Content-Encoding: gzip.
func gzipHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		out[k] = v
	}
	out["Content-Encoding"] = "gzip"
	return out
}

// isFromAnthropic reports whether a response carries Anthropic's own markers.
func isFromAnthropic(resp *http.Response) bool {
	return strings.HasPrefix(resp.Header.Get("request-id"), "req_") || resp.Header.Get("cf-ray") != ""
}

// originSaysBodyIsNotJson reports whether an Anthropic 400 body names a JSON
// parse failure, the one 400 a gzip refusal can be told apart from.
func originSaysBodyIsNotJson(resp *http.Response) bool {
	if resp.Body == nil {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, gzipRejectionBodyReadLimit))
	if err != nil && len(raw) == 0 {
		return false
	}
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return false
	}
	for _, prefix := range []string{
		"The request body is not valid JSON",
		"Failed to parse request: could not parse request body as JSON",
	} {
		if strings.HasPrefix(parsed.Error.Message, prefix) {
			return true
		}
	}
	return false
}

// isGzipRejection reports whether the answer to a gzip request means the
// encoding itself was refused. Any other status — 200, 401, 429, 500, or an
// Anthropic 400 validation error — is not a refusal and is returned untouched.
func isGzipRejection(resp *http.Response) bool {
	if resp.StatusCode < 400 {
		return false
	}
	if resp.StatusCode == http.StatusUnsupportedMediaType {
		return true
	}
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusForbidden {
		return false
	}
	if !isFromAnthropic(resp) {
		return true
	}
	return resp.StatusCode == http.StatusBadRequest && originSaysBodyIsNotJson(resp)
}

// SendGzipAware sends body to targetURL through sender, gzip-compressed when
// the target is api.anthropic.com and the body is large enough. A refusal
// resends the original uncompressed body once and turns gzip off for that
// origin.
//
// reference is the connection's client: the proxy and direct-replay checks in
// shouldGzipRequest read the assigned egress off it, and a lane that owns its
// own transport passes it through unchanged so those checks still decide.
// sender carries the request on whatever transport the lane owns — the shared
// Go transport, or a TLS-fingerprinting one.
func SendGzipAware(ctx context.Context, reference *http.Client, targetURL string, headers map[string]string, body []byte, sender func(context.Context, map[string]string, []byte) (*http.Response, error)) (*http.Response, error) {
	origin, ok := shouldGzipRequest(reference, targetURL, headers, body)
	// Canonicalize before sending, as DoRequest does for identity bodies: the
	// cached prompt prefix must not depend on map iteration order. The handler
	// has already re-marshaled any client-signed body, so this preserves the
	// pre-gzip behavior for signed bodies too. The gzip branch below compresses
	// these same bytes.
	body = canonicalChatBody(body)
	if !ok {
		return sender(ctx, headers, body)
	}
	compressed, err := gzipCompress(body, signedBodyRe.Match(body))
	if err != nil {
		log.Warn("proxy", "gzip request body failed, sending identity", "url", targetURL, "error", err)
		return sender(ctx, headers, body)
	}
	resp, err := sender(ctx, gzipHeaders(headers), compressed)
	if !gzipRefused(err) {
		return resp, err
	}

	latchGzipRefusal(origin)
	log.Warn("proxy", "origin refused a gzip request body, resending uncompressed", "origin", origin, "status", gzipRefusalStatus(err), "bytes", len(body))
	return sender(ctx, headers, body)
}

// DoRequestWithGzip sends body to targetURL, gzip-compressed when the target is
// api.anthropic.com and the body is large enough. A refusal resends the
// original uncompressed body once and turns gzip off for that origin.
func DoRequestWithGzip(ctx context.Context, client *http.Client, method, targetURL string, headers map[string]string, body []byte) (*http.Response, error) {
	return SendGzipAware(ctx, client, targetURL, headers, body, func(c context.Context, sendHeaders map[string]string, sendBody []byte) (*http.Response, error) {
		return doPreparedRequest(c, client, method, targetURL, sendHeaders, sendBody)
	})
}

// gzipRefused reports whether err is the upstream refusing the gzip encoding.
// DoRequest turns every non-200 into *UpstreamError, so a refusal arrives as an
// error carrying the response rather than as a response.
func gzipRefused(err error) bool {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return false
	}
	return isGzipRejection(&http.Response{
		StatusCode: ue.StatusCode,
		Header:     ue.Header,
		Body:       io.NopCloser(bytes.NewReader(ue.Body)),
	})
}

// gzipRefusalStatus is the status of the refusal err carries, 0 when none.
func gzipRefusalStatus(err error) int {
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue.StatusCode
	}
	return 0
}
