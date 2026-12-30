package executor

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	tls "github.com/bogdanfinn/utls"
)

// The Claude Code wire: the outbound half of upstream decolua/9router@e7b88b3,
// which rides the Claude Code 2.1.337 TLS ClientHello and header order to
// first-party Anthropic instead of Go's.
//
// Two halves, and both are fingerprints rather than decoration:
//
//  1. The handshake. Go's crypto/tls sends its own ClientHello (its own cipher
//     order, no MLKEM hybrid in the order Claude Code uses, GREASE it does not
//     understand, an ALPN list that offers h2). Anthropic's edge reads a
//     ClientHello as a shape; this lane replays the captured one.
//  2. The header order. Go's net/http sorts request headers alphabetically
//     before writing them. Claude Code writes a fixed, non-alphabetical set in
//     its own casing. fhttp honours HeaderOrderKey, so the order is carried
//     explicitly rather than derived from a map.
//
// Why the opencode TLS stack and not a new one: internal/proxy/executor
// already runs a pure-Go uTLS transport for opencode.ai and the web lanes
// (AGENTS.md 4.F allows a pure-Go TLS library; a cgo one is still forbidden),
// and the captive ClientHello shares its structure — 17 ciphers in the same
// order, the same 11 signature algorithms, the same extension permutation.
//
// Lazy and fail-open, in that order: the client is built in the background on
// the first request that asks, the chat path never waits for it, and every
// failure mode (cannot build, certificate verification) disables the wire and
// hands the request to the shared transport, which is exactly what ran before
// this file existed.

var claudeCodeWireCiphers = []uint16{
	tls.TLS_AES_128_GCM_SHA256,
	tls.TLS_AES_256_GCM_SHA384,
	tls.TLS_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,
	tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,
	tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
	tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_RSA_WITH_AES_128_CBC_SHA,
	tls.TLS_RSA_WITH_AES_256_CBC_SHA,
}

var claudeCodeWireCurves = []tls.CurveID{
	tls.X25519MLKEM768,
	tls.X25519,
	tls.CurveP256,
	tls.CurveP384,
}

var claudeCodeWireSigAlgs = []tls.SignatureScheme{
	tls.ECDSAWithP256AndSHA256,
	tls.PSSWithSHA256,
	tls.PKCS1WithSHA256,
	tls.ECDSAWithP384AndSHA384,
	tls.PSSWithSHA384,
	tls.PKCS1WithSHA384,
	tls.PSSWithSHA512,
	tls.PKCS1WithSHA512,
	tls.Ed25519,
	tls.ECDSAWithP521AndSHA512,
	tls.PKCS1WithSHA1,
}

var claudeCodeWireHeaderOrder = []string{
	"Accept",
	"Authorization",
	"Content-Type",
	"User-Agent",
	"X-Claude-Code-Session-Id",
	"X-Stainless-Arch",
	"X-Stainless-Lang",
	"X-Stainless-OS",
	"X-Stainless-Package-Version",
	"X-Stainless-Retry-Count",
	"X-Stainless-Runtime",
	"X-Stainless-Runtime-Version",
	"X-Stainless-Timeout",
	"anthropic-beta",
	"anthropic-dangerous-direct-browser-access",
	"anthropic-dispatch-id",
	"anthropic-version",
	"x-app",
	"x-claude-1p-request-class",
	"x-claude-code-prompt-id",
	"x-claude-code-request-class",
	"x-claude-code-sandy-plover",
	"x-client-request-id",
	"Connection",
	"Host",
	"Accept-Encoding",
	"Content-Length",
}

var claudeCodeWireCasing = func() map[string]string {
	casing := make(map[string]string, len(claudeCodeWireHeaderOrder))
	for _, name := range claudeCodeWireHeaderOrder {
		casing[strings.ToLower(name)] = name
	}
	return casing
}()

const claudeCodeWireAcceptEncoding = "gzip, deflate, br, zstd"

func claudeCodeWireSpec() tls.ClientHelloSpec {
	extensions := []tls.TLSExtension{
		&tls.SNIExtension{},
		&tls.ExtendedMasterSecretExtension{},
		&tls.RenegotiationInfoExtension{Renegotiation: tls.RenegotiateOnceAsClient},
		&tls.SupportedCurvesExtension{Curves: claudeCodeWireCurves},
		&tls.SupportedPointsExtension{SupportedPoints: []byte{0}},
		&tls.SessionTicketExtension{},
		&tls.ALPNExtension{AlpnProtocols: []string{"http/1.1"}},
		&tls.StatusRequestExtension{},
		&tls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: claudeCodeWireSigAlgs},
		&tls.SCTExtension{},
		&tls.KeyShareExtension{KeyShares: []tls.KeyShare{
			{Group: tls.X25519MLKEM768},
			{Group: tls.X25519},
		}},
		&tls.PSKKeyExchangeModesExtension{Modes: []uint8{tls.PskModeDHE}},
		&tls.SupportedVersionsExtension{Versions: []uint16{
			tls.VersionTLS13,
			tls.VersionTLS12,
		}},
	}
	return tls.ClientHelloSpec{
		CipherSuites:       claudeCodeWireCiphers,
		CompressionMethods: []uint8{0},
		Extensions:         extensions,
	}
}

func claudeCodeWireProfile() profiles.ClientProfile {
	return profiles.NewClientProfile(
		tls.ClientHelloID{
			Client:  "claude-code",
			Version: "2.1.337",
			SpecFactory: func() (tls.ClientHelloSpec, error) {
				return claudeCodeWireSpec(), nil
			},
		},
		nil,
		nil,
		nil,
		0,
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

type claudeWireTransport struct {
	client tls_client.HttpClient
}

var claudeWireBuild = newClaudeWireTransport

func newClaudeWireTransport() (*claudeWireTransport, error) {
	idle := constants.ResolveClaudeTLSPoolIdleTimeout()
	options := []tls_client.HttpClientOption{
		tls_client.WithClientProfile(claudeCodeWireProfile()),
		// The captured ALPN is HTTP/1.1 only; this also stops the transport
		// from negotiating h2 with a server that ignored the offer.
		tls_client.WithForceHttp1(),
		tls_client.WithNotFollowRedirects(),
		// The executor owns the request lifetime through ctx.
		tls_client.WithTimeoutSeconds(0),
		tls_client.WithTransportOptions(&tls_client.TransportOptions{
			IdleConnTimeout: &idle,
		}),
	}
	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
	if err != nil {
		return nil, fmt.Errorf("claude wire: build client: %w", err)
	}
	return &claudeWireTransport{client: client}, nil
}

func (t *claudeWireTransport) close() {
	if t == nil || t.client == nil {
		return
	}
	t.client.CloseIdleConnections()
}

var (
	// claudeWireMu guards the load state below.
	claudeWireMu sync.Mutex
	// claudeWireLoading is true while the background build runs.
	claudeWireLoading bool
	// claudeWireDisabled is set once the wire has given up for this process.
	claudeWireDisabled atomic.Bool
	// claudeWireCurrent is the built client, nil until the build lands.
	claudeWireCurrent atomic.Pointer[claudeWireTransport]
)

func armClaudeWire() bool {
	claudeWireMu.Lock()
	if claudeWireDisabled.Load() {
		claudeWireMu.Unlock()
		return false
	}
	if claudeWireCurrent.Load() != nil {
		claudeWireMu.Unlock()
		return true
	}
	if claudeWireLoading {
		claudeWireMu.Unlock()
		return false
	}
	claudeWireLoading = true
	claudeWireMu.Unlock()

	go func() {
		transport, err := claudeWireBuild()
		claudeWireMu.Lock()
		claudeWireLoading = false
		claudeWireMu.Unlock()
		if err != nil {
			// Fail-open by staying unset: the lane keeps the shared transport.
			log.Warn("claude-wire", "wire client unavailable, keeping the shared transport", "error", err)
			return
		}
		if claudeWireDisabled.Load() {
			transport.close()
			return
		}
		claudeWireCurrent.Store(transport)
	}()
	return false
}

// ClaudeWireReady reports whether the Claude Code wire client is usable right
// now, arming the background build on the first call. It answers immediately in
// every state, so a chat request never waits on the build.
func ClaudeWireReady() bool {
	if claudeWireDisabled.Load() {
		return false
	}
	if claudeWireCurrent.Load() != nil {
		return true
	}
	return armClaudeWire()
}

func disableClaudeWire(reason string) {
	if claudeWireDisabled.Swap(true) {
		return
	}
	log.Warn("claude-wire", "wire disabled, falling back to the shared transport", "reason", reason)
	if transport := claudeWireCurrent.Swap(nil); transport != nil {
		transport.close()
	}
}

// ResetClaudeWireForTest forgets the lazy state. Production never calls it.
func ResetClaudeWireForTest() {
	claudeWireMu.Lock()
	claudeWireLoading = false
	claudeWireMu.Unlock()
	claudeWireDisabled.Store(false)
	if transport := claudeWireCurrent.Swap(nil); transport != nil {
		transport.close()
	}
}

// WireHeader is one request header line in the order the client writes it.
type WireHeader struct {
	Name  string
	Value string
}

func claudeCodeWireHeaders(headers map[string]string, targetURL string) []WireHeader {
	byName := make(map[string][2]string, len(headers)+3)
	for name, value := range headers {
		byName[strings.ToLower(name)] = [2]string{name, value}
	}
	if _, ok := byName["connection"]; !ok {
		byName["connection"] = [2]string{"Connection", "keep-alive"}
	}
	if host := wireHost(targetURL); host != "" {
		byName["host"] = [2]string{"Host", host}
	}
	if _, ok := byName["accept-encoding"]; !ok {
		byName["accept-encoding"] = [2]string{"Accept-Encoding", claudeCodeWireAcceptEncoding}
	}
	// The Messages body is JSON, and the shared path's newJSONRequest pins the
	// same default for every request it builds, so the lane cannot arrive
	// without one.
	if _, ok := byName["content-type"]; !ok {
		byName["content-type"] = [2]string{"Content-Type", "application/json"}
	}
	// Content-Length is deliberately not seeded: the transfer writer derives it
	// from the body and appends it to the header map, so the order list alone
	// decides where it lands.

	ordered := make([]WireHeader, 0, len(byName))
	for _, name := range claudeCodeWireHeaderOrder {
		entry, ok := byName[strings.ToLower(name)]
		if !ok {
			continue
		}
		delete(byName, strings.ToLower(name))
		ordered = append(ordered, WireHeader{Name: name, Value: entry[1]})
	}
	extra := make([]string, 0, len(byName))
	for lower := range byName {
		extra = append(extra, lower)
	}
	sort.Strings(extra)
	for _, lower := range extra {
		entry := byName[lower]
		name := entry[0]
		if casing, ok := claudeCodeWireCasing[lower]; ok {
			name = casing
		}
		ordered = append(ordered, WireHeader{Name: name, Value: entry[1]})
	}
	return ordered
}

func wireHost(targetURL string) string {
	parsed, err := url.Parse(targetURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

func claudeCodeWireOrder(headers []WireHeader) []string {
	order := make([]string, len(headers))
	for i, header := range headers {
		order[i] = strings.ToLower(header.Name)
	}
	return order
}

func claudeWireSend(ctx context.Context, targetURL string, headers map[string]string, body []byte, transport *claudeWireTransport) (*http.Response, error) {
	ordered := claudeCodeWireHeaders(headers, targetURL)
	request, err := fhttp.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("claude wire: build request: %w", err)
	}
	for _, header := range ordered {
		// Assigned directly rather than Set: Set canonicalizes the name, which
		// would put X-Claude-Code-Session-Id on the wire where the capture sends
		// x-claude-code-session-id.
		request.Header[header.Name] = []string{header.Value}
	}
	request.Header[fhttp.HeaderOrderKey] = claudeCodeWireOrder(ordered)

	response, err := transport.client.Do(request)
	if err != nil {
		return nil, err
	}
	resp := claudeWireResponse(response)
	proxy.UnwrapIdentityGzip(&http.Request{Header: http.Header(request.Header)}, resp)
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
	_ = resp.Body.Close()
	// Same shape doRequestOnce answers with, so the shared retry and failover
	// classification treats a wire refusal exactly like a shared-path one.
	return nil, &proxy.UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header, ReadErr: readErr}
}

func claudeWireResponse(response *fhttp.Response) *http.Response {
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

func claudeWireCertError(err error) bool {
	var verification *tls.CertificateVerificationError
	if errors.As(err, &verification) {
		return true
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return true
	}
	var invalid x509.CertificateInvalidError
	if errors.As(err, &invalid) {
		return true
	}
	var hostname x509.HostnameError
	return errors.As(err, &hostname)
}

// ClaudeCodeWireForward posts one request over the Claude Code wire.
//
// Fail-open in three places: an unbuilt client bypasses the wire for this
// request, a TLS chain verification failure retires it for the process, and a
// build error leaves it unbuilt — each handing the request to the shared
// transport, which owns the insecure-TLS replay this lane would otherwise have
// to reproduce. Nothing here waits on a client build.
func ClaudeCodeWireForward(ctx context.Context, reference *http.Client, cfg *providers.ProviderConfig, apiKey string, body []byte, isStream bool) (*http.Response, error) {
	if stealthProxyFrom(reference, cfg.BaseURL) != "" {
		// An operator-assigned proxy is the connection's egress, and a wire
		// client that dials direct would leave from the host IP while the
		// dashboard still showed the connection as proxied. Fail-open instead:
		// the request rides the shared transport, which carries the proxy.
		log.Debug("claude-wire", "connection is proxied, keeping the shared transport", "url", cfg.BaseURL)
		return proxy.ForwardOpenAI(ctx, reference, cfg, apiKey, body, isStream)
	}
	transport := claudeWireCurrent.Load()
	if transport == nil {
		// Arming has not landed yet: the request is served on the shared
		// transport rather than waiting for the build.
		ClaudeWireReady()
		return proxy.ForwardOpenAI(ctx, reference, cfg, apiKey, body, isStream)
	}
	headers := proxy.ForwardOpenAIHeaders(cfg, apiKey, isStream)

	resp, err := proxy.SendGzipAware(ctx, reference, cfg.BaseURL, headers, body, func(sendCtx context.Context, sendHeaders map[string]string, sendBody []byte) (*http.Response, error) {
		return proxy.SendWithRetry(sendCtx, func(attemptCtx context.Context) (*http.Response, error) {
			return claudeWireSend(attemptCtx, cfg.BaseURL, sendHeaders, sendBody, transport)
		})
	})
	if err == nil {
		return resp, nil
	}
	if claudeWireCertError(err) {
		disableClaudeWire(fmt.Sprintf("TLS verification failed (%v)", err))
		return proxy.ForwardOpenAI(ctx, reference, cfg, apiKey, body, isStream)
	}
	return nil, fmt.Errorf("forward to %s: %w", cfg.BaseURL, err)
}
