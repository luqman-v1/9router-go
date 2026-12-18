package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/bogdanfinn/fhttp/http2"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	tls "github.com/bogdanfinn/utls"
)

// The ZCode start-plan lane dials with the shipped client's wire shape
// instead of Go's standard transport: a BoringSSL ClientHello (the measured
// reference spec bunBoringSSLSpecFor(true) — the closest measured fingerprint
// this repo holds; tls-client ships no Node preset), HTTP/1.1 only (the
// client's Node/undici fetch never negotiates h2), and lower-case header
// names in fetch-sorted order. Go's stdlib stack differs on all three
// (Go ClientHello, canonical MIME casing, alphabetical key order from its
// header writer). Measured live 2026-12-19, identity acceptance itself does
// not discriminate on transport — Schannel and Go both passed — so this
// lane is defence against the server's cumulative client scoring, not a
// gate requirement; see the PR description for the residual gaps (tools
// declarations and meta-user attachments are not synthesized).
type zcodeStealthClient struct {
	client tls_client.HttpClient
}

const maxZcodeStealthClients = 128

var (
	zcodeStealthMu      sync.Mutex
	zcodeStealthClients = make(map[string]*zcodeStealthClient, maxZcodeStealthClients)
)

// zcodeUsesStealth reports whether this lane talks to the plan gateway over
// https directly (mirrors opencodeUsesStealth): local mocks and edge relays
// keep the plain path, because the relay owns its connection to upstream.
func zcodeUsesStealth(cfg *providers.ProviderConfig) bool {
	return cfg != nil && strings.HasPrefix(cfg.BaseURL, "https://") && !isRelayConfig(cfg)
}

func newZcodeClientProfile() profiles.ClientProfile {
	return profiles.NewClientProfile(
		tls.ClientHelloID{
			Client:  "bun",
			Version: "1.4.2",
			SpecFactory: func() (tls.ClientHelloSpec, error) {
				return bunBoringSSLSpecFor(true), nil
			},
		},
		map[http2.SettingID]uint32{
			http2.SettingHeaderTableSize:      65536,
			http2.SettingEnablePush:           0,
			http2.SettingMaxConcurrentStreams: 1000,
			http2.SettingInitialWindowSize:    6291456,
			http2.SettingMaxFrameSize:         16384,
			http2.SettingMaxHeaderListSize:    262144,
		},
		[]http2.SettingID{
			http2.SettingHeaderTableSize,
			http2.SettingEnablePush,
			http2.SettingMaxConcurrentStreams,
			http2.SettingInitialWindowSize,
			http2.SettingMaxFrameSize,
			http2.SettingMaxHeaderListSize,
		},
		opencodePseudoHeaderOrder,
		15663105,
		nil,
		nil,
		0,
		false,
		nil,
		nil,
		0,
		nil,
		false,
	)
}

func newZcodeStealthClient(reference *http.Client) (*zcodeStealthClient, error) {
	options := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(120),
		tls_client.WithDialer(opencodeStealthDialer()),
		tls_client.WithClientProfile(newZcodeClientProfile()),
		tls_client.WithNotFollowRedirects(),
		tls_client.WithForceHttp1(),
	}
	if proxyURL := opencodeProxyFrom(reference); proxyURL != "" {
		options = append(options, tls_client.WithProxyUrl(strings.TrimRight(proxyURL, "/")))
	}
	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
	if err != nil {
		return nil, fmt.Errorf("zcode: build stealth TLS client: %w", err)
	}
	return &zcodeStealthClient{client: client}, nil
}

func getZcodeStealthClient(reference *http.Client) (*zcodeStealthClient, error) {
	cacheKey := opencodeProxyFrom(reference)
	zcodeStealthMu.Lock()
	defer zcodeStealthMu.Unlock()
	if client, ok := zcodeStealthClients[cacheKey]; ok {
		return client, nil
	}
	client, err := newZcodeStealthClient(reference)
	if err != nil {
		return nil, err
	}
	if len(zcodeStealthClients) >= maxZcodeStealthClients {
		for victimKey, victim := range zcodeStealthClients {
			victim.client.CloseIdleConnections()
			delete(zcodeStealthClients, victimKey)
			break
		}
	}
	zcodeStealthClients[cacheKey] = client
	return client, nil
}

// zcodeWireHeaderOrder lists the header names in the order the client's
// fetch layer serializes them: user headers sorted by lower-cased name (the
// fetch Headers iteration order), then the runtime headers the transport
// appends itself. Content-Length is written by the transfer writer into the
// same map at send time, so the tail position here is what places it last.
func zcodeWireHeaderOrder(headers map[string]string) []string {
	runtime := map[string]bool{
		"host": true, "connection": true, "accept-encoding": true, "content-length": true,
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		lk := strings.ToLower(k)
		if !runtime[lk] {
			names = append(names, lk)
		}
	}
	sort.Strings(names)
	return append(names, "host", "connection", "accept-encoding", "content-length")
}

// forwardStealthZcode issues one POST through the stealth client and
// converts the response to *http.Response for the standard consumers.
func forwardStealthZcode(ctx context.Context, client *http.Client, headers map[string]string, body []byte, targetURL string) (*http.Response, error) {
	stealth, err := getZcodeStealthClient(client)
	if err != nil {
		log.Warn("zcode", "stealth client error, falling back to plain HTTP", "error", err)
		return proxy.DoRequest(ctx, client, "POST", targetURL, headers, body)
	}
	fReq, err := fhttp.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("zcode: build request: %w", err)
	}
	// Direct map assignment keeps the lower-case wire names the fetch layer
	// emits; Header.Set would canonicalize them to Go's MIME form.
	for k, v := range headers {
		fReq.Header[strings.ToLower(k)] = []string{v}
	}
	// Runtime headers the client's transport appends itself, seeded so
	// fhttp writes them from the map in the order list's tail positions
	// instead of its own defaults (see pinBunRuntimeHeaders).
	if _, ok := fReq.Header["connection"]; !ok {
		fReq.Header["connection"] = []string{"keep-alive"}
	}
	if _, ok := fReq.Header["accept-encoding"]; !ok {
		fReq.Header["accept-encoding"] = []string{"gzip, deflate, br"}
	}
	if fReq.URL != nil && fReq.URL.Host != "" {
		if _, ok := fReq.Header["host"]; !ok {
			fReq.Header["host"] = []string{fReq.URL.Host}
		}
		fReq.Host = fReq.URL.Host
	}
	fReq.Header[fhttp.HeaderOrderKey] = zcodeWireHeaderOrder(headers)

	resp, err := stealth.client.Do(fReq)
	if err != nil {
		return nil, err
	}
	httpResp := &http.Response{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Header:     make(http.Header, len(resp.Header)),
		Body:       resp.Body,
	}
	for k, v := range resp.Header {
		httpResp.Header[http.CanonicalHeaderKey(k)] = append(httpResp.Header[http.CanonicalHeaderKey(k)], v...)
	}
	return httpResp, nil
}
