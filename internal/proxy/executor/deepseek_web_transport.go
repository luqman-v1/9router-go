package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

var deepSeekWebTLSProfile = profiles.Chrome_152_PSK

type deepSeekTransport struct {
	client tls_client.HttpClient
	origin string
}

func newDeepSeekTransport(reference *http.Client, origin, cookie string) (*deepSeekTransport, error) {
	options := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(0),
		tls_client.WithClientProfile(deepSeekWebTLSProfile),
		// Chrome shuffles its TLS extension order per connection; a
		// fingerprint with a fixed order is itself distinctive.
		tls_client.WithRandomTLSExtensionOrder(),
		tls_client.WithCookieJar(tls_client.NewCookieJar()),
		tls_client.WithDialer(net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}),
		// The API answers JSON, not a redirect chain; following one would
		// hide the real response behind a login page.
		tls_client.WithNotFollowRedirects(),
	}
	if proxyURL := stealthProxyFrom(reference, origin); proxyURL != "" {
		options = append(options, tls_client.WithProxyUrl(proxyURL))
	}
	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
	if err != nil {
		return nil, fmt.Errorf("deepseek-web: build TLS client: %w", err)
	}
	transport := &deepSeekTransport{client: client, origin: origin}
	transport.seedCookie(origin, cookie)
	return transport, nil
}

func (t *deepSeekTransport) seedCookie(origin, cookie string) {
	if strings.TrimSpace(origin) == "" || strings.TrimSpace(cookie) == "" {
		return
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return
	}
	cookies := make([]*fhttp.Cookie, 0, 8)
	for _, part := range strings.Split(cookie, ";") {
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
		t.client.SetCookies(parsed, cookies)
	}
}

func (t *deepSeekTransport) do(ctx context.Context, request *fhttp.Request) (*fhttp.Response, error) {
	request.Header.Del("cookie")
	return t.client.Do(request)
}

func (t *deepSeekTransport) send(ctx context.Context, method, target string, body []byte, values map[string]string) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := fhttp.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, fmt.Errorf("deepseek-web: build request: %w", err)
	}
	stealthSetOrdered(request.Header, deepSeekAPIHeaderOrder, values)
	request.Header[fhttp.PHeaderOrderKey] = stealthPseudoHeaderOrder

	response, err := t.do(ctx, request)
	if err != nil {
		return nil, err
	}
	return deepSeekHTTPResponse(response), nil
}

func deepSeekHTTPResponse(response *fhttp.Response) *http.Response {
	header := make(http.Header, len(response.Header))
	for name, values := range response.Header {
		header[name] = values
	}
	return &http.Response{
		StatusCode:    response.StatusCode,
		Status:        response.Status,
		Header:        header,
		Body:          response.Body,
		ContentLength: response.ContentLength,
	}
}

func deepSeekWebPlainHTTP() bool {
	return os.Getenv("DEEPSEEK_WEB_PLAIN_HTTP") == "1"
}
