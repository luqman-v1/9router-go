package executor

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"9router/proxy/internal/proxy"
	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

const geminiWebRotateTimeout = 20 * time.Second

type geminiWebStealthClient struct {
	client tls_client.HttpClient
	// origin is the site this session belongs to. The session's cookies are
	// copied from here when another host has to carry them.
	origin string
}

var geminiWebTLSProfile = profiles.Chrome_150_PSK

func newGeminiWebStealthClient(reference *http.Client, origin, credential string) (*geminiWebStealthClient, error) {
	options := []tls_client.HttpClientOption{
		// The client's own overall timeout stays disabled: this provider streams,
		// and the two clocks that matter — first byte and idle — are enforced by
		// geminiWebLineReader, which can tell a slow answer from a stalled one.
		// An overall deadline here would cut a legitimately long answer short.
		tls_client.WithTimeoutSeconds(0),
		tls_client.WithClientProfile(geminiWebTLSProfile),
		// Chrome shuffles its TLS extension order per connection; a fingerprint
		// with a fixed order is itself distinctive.
		tls_client.WithRandomTLSExtensionOrder(),
		tls_client.WithCookieJar(tls_client.NewCookieJar()),
		tls_client.WithDialer(net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}),
		// The site answers a magic-prefixed line stream, not a redirect chain;
		// following one would hide the real response behind a login page.
		tls_client.WithNotFollowRedirects(),
	}
	if proxyURL := geminiWebProxyFrom(reference); proxyURL != "" {
		options = append(options, tls_client.WithProxyUrl(proxyURL))
	}
	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
	if err != nil {
		return nil, fmt.Errorf("gemini-web: build TLS client: %w", err)
	}
	stack := &geminiWebStealthClient{client: client, origin: origin}
	// The credential is seeded once, here, and never again: the jar is the one
	// place a cookie's current value lives. Re-seeding on each call would put the
	// value the user pasted back over one the site has since rotated.
	stack.seedCredential(origin, credential)
	return stack, nil
}

func geminiWebProxyFrom(reference *http.Client) string {
	if reference == nil {
		return ""
	}
	// The proxy function is asked for a URL to a fixed placeholder target. It
	// resolves per scheme and host, and a pool's answer does not vary by the
	// upstream it is relaying to.
	target, err := url.Parse(geminiWebOrigin)
	if err != nil {
		return ""
	}
	return proxy.ProxyURLForTarget(reference, target)
}

func (s *geminiWebStealthClient) do(ctx *fhttp.Request) (*fhttp.Response, error) {
	// The Cookie header is left empty on purpose: the jar writes the cookie, and
	// it holds whatever the site last issued. A header written here would be
	// appended to rather than replaced, sending the name twice.
	ctx.Header.Del("cookie")
	return s.client.Do(ctx)
}

func (s *geminiWebStealthClient) seedCredential(origin, credential string) {
	if strings.TrimSpace(origin) == "" || strings.TrimSpace(credential) == "" {
		return
	}
	u, err := url.Parse(origin)
	if err != nil {
		return
	}
	cookies := make([]*fhttp.Cookie, 0, 8)
	for _, part := range strings.Split(credential, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found || strings.TrimSpace(name) == "" {
			continue
		}
		cookies = append(cookies, &fhttp.Cookie{
			Name:  strings.TrimSpace(name),
			Value: strings.TrimSpace(value),
			Path:  "/",
		})
	}
	if len(cookies) > 0 {
		s.client.SetCookies(u, cookies)
	}
}

var geminiWebSessionCookieNames = map[string]bool{
	"SID": true, "HSID": true, "SSID": true, "APISID": true, "SAPISID": true,
	"__Secure-1PSID": true, "__Secure-1PAPISID": true,
	"__Secure-3PSID": true, "__Secure-3PAPISID": true,
	"__Secure-1PSIDTS": true, "__Secure-3PSIDTS": true,
	"SIDCC": true, "__Secure-1PSIDCC": true, "__Secure-3PSIDCC": true,
	"NID": true, "AEC": true,
}

var geminiWebSessionCarryingCookies = map[string]bool{
	"__Secure-1PSID":   true,
	"__Secure-1PSIDTS": true,
	"__Secure-3PSID":   true,
	"__Secure-3PSIDTS": true,
}

func (s *geminiWebStealthClient) shareCredentialTo(target string) {
	if s.origin == "" || strings.TrimSpace(target) == "" {
		return
	}
	source, err := url.Parse(s.origin)
	if err != nil {
		return
	}
	destination, err := url.Parse(target)
	if err != nil {
		return
	}
	if source.Host == destination.Host {
		return
	}
	shared := make([]*fhttp.Cookie, 0, 8)
	for _, cookie := range s.client.GetCookies(source) {
		if geminiWebSessionCookieNames[cookie.Name] {
			shared = append(shared, cookie)
		}
	}
	if len(shared) == 0 {
		return
	}
	s.client.SetCookies(destination, shared)
}

func (s *geminiWebStealthClient) postRotate(ctx context.Context, target, body string) (int, []*fhttp.Cookie, error) {
	requestCtx, cancel := context.WithTimeout(ctx, geminiWebRotateTimeout)
	defer cancel()
	request, err := fhttp.NewRequestWithContext(requestCtx, http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("gemini-web: build rotation request: %w", err)
	}
	values := map[string]string{
		"content-type":   "application/json",
		"origin":         geminiWebRotateOrigin,
		"referer":        geminiWebRotateOrigin + "/",
		"sec-fetch-site": "same-origin",
		"user-agent":     geminiWebUserAgent,
	}
	geminiWebSetOrdered(request.Header, geminiWebCORSOrder, values)
	request.Header[fhttp.PHeaderOrderKey] = geminiWebPseudoHeaderOrder
	response, err := s.do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("gemini-web: rotation request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	return response.StatusCode, response.Cookies(), nil
}

func (s *geminiWebStealthClient) getRotatePage(ctx context.Context) (int, []*fhttp.Cookie, string, error) {
	requestCtx, cancel := context.WithTimeout(ctx, geminiWebRotateTimeout)
	defer cancel()
	request, err := fhttp.NewRequestWithContext(requestCtx, http.MethodGet, geminiWebRotatePageURL, nil)
	if err != nil {
		return 0, nil, "", fmt.Errorf("gemini-web: build rotation page request: %w", err)
	}
	values := map[string]string{
		"user-agent":     geminiWebUserAgent,
		"accept":         "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
		"sec-fetch-site": "same-site",
		"sec-fetch-mode": "navigate",
		"sec-fetch-dest": "iframe",
		"referer":        geminiWebOrigin + "/",
	}
	geminiWebSetOrdered(request.Header, geminiWebNavigationOrder, values)
	request.Header[fhttp.PHeaderOrderKey] = geminiWebPseudoHeaderOrder
	response, err := s.do(request)
	if err != nil {
		return 0, nil, "", fmt.Errorf("gemini-web: rotation page: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return response.StatusCode, nil, "", fmt.Errorf("gemini-web: read rotation page: %w", err)
	}
	return response.StatusCode, response.Cookies(), string(body), nil
}

// closeIdleConnections drops pooled connections whose TLS session may have been
// retired upstream.
func (s *geminiWebStealthClient) closeIdleConnections() {
	s.client.CloseIdleConnections()
}

func geminiWebHeadersDisabled() bool {
	return os.Getenv("GEMINI_WEB_PLAIN_HTTP") == "1"
}
