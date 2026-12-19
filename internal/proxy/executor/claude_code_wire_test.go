package executor

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
	tls "github.com/bogdanfinn/utls"
)

// --- the captured ClientHello ---

// TestClaudeCodeWireSpec_Fingerprint pins the whole captured handshake, because
// every element is what the edge reads a Claude Code request by: the cipher
// order, the supported-groups order, the signature algorithms, the ALPN list and
// the extension permutation. A change that reorders any of them is a change to a
// different fingerprint.
func TestClaudeCodeWireSpec_Fingerprint(t *testing.T) {
	spec := claudeCodeWireSpec()

	// The capture names the suites the OpenSSL way; the wire carries the IANA
	// ids, so the expectation is written in those ids rather than in the
	// constants the spec would itself be built from.
	wantCiphers := []struct {
		name string
		id   uint16
	}{
		{"TLS_AES_128_GCM_SHA256", 0x1301},
		{"TLS_AES_256_GCM_SHA384", 0x1302},
		{"TLS_CHACHA20_POLY1305_SHA256", 0x1303},
		{"ECDHE-ECDSA-AES128-GCM-SHA256", 0xc02b},
		{"ECDHE-RSA-AES128-GCM-SHA256", 0xc02f},
		{"ECDHE-ECDSA-AES256-GCM-SHA384", 0xc02c},
		{"ECDHE-RSA-AES256-GCM-SHA384", 0xc030},
		{"ECDHE-ECDSA-CHACHA20-POLY1305", 0xcca9},
		{"ECDHE-RSA-CHACHA20-POLY1305", 0xcca8},
		{"ECDHE-ECDSA-AES128-SHA", 0xc009},
		{"ECDHE-RSA-AES128-SHA", 0xc013},
		{"ECDHE-ECDSA-AES256-SHA", 0xc00a},
		{"ECDHE-RSA-AES256-SHA", 0xc014},
		{"AES128-GCM-SHA256", 0x009c},
		{"AES256-GCM-SHA384", 0x009d},
		{"AES128-SHA", 0x002f},
		{"AES256-SHA", 0x0035},
	}
	if len(spec.CipherSuites) != len(wantCiphers) {
		t.Fatalf("ciphers = %d, want %d", len(spec.CipherSuites), len(wantCiphers))
	}
	for i, want := range wantCiphers {
		if spec.CipherSuites[i] != want.id {
			t.Errorf("cipher[%d] = %#04x, want %#04x (%s)", i, spec.CipherSuites[i], want.id, want.name)
		}
	}

	// The hybrid key-share group leads, then X2559, then the two classical
	// groups; P-521 is not offered.
	var curves []tls.CurveID
	for _, ext := range spec.Extensions {
		if e, ok := ext.(*tls.SupportedCurvesExtension); ok {
			curves = append(curves, e.Curves...)
		}
	}
	if want := []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384}; fmt.Sprint(curves) != fmt.Sprint(want) {
		t.Errorf("curves = %v, want %v", curves, want)
	}
	if curves[len(curves)-1] != tls.CurveP384 {
		t.Error("the capture ends its group list at P-384; P-521 is not offered")
	}

	// The key shares are the hybrid pair, in the same order.
	var shares []string
	for _, ext := range spec.Extensions {
		if e, ok := ext.(*tls.KeyShareExtension); ok {
			for _, share := range e.KeyShares {
				shares = append(shares, share.Group.String())
			}
		}
	}
	if want := []string{"X25519MLKEM768", "X25519"}; fmt.Sprint(shares) != fmt.Sprint(want) {
		t.Errorf("key shares = %v, want %v", shares, want)
	}

	var sigalgs []string
	for _, ext := range spec.Extensions {
		if e, ok := ext.(*tls.SignatureAlgorithmsExtension); ok {
			for _, alg := range e.SupportedSignatureAlgorithms {
				sigalgs = append(sigalgs, alg.String())
			}
		}
	}
	wantSigalgs := []string{
		"ECDSAWithP256AndSHA256",
		"PSSWithSHA256",
		"PKCS1WithSHA256",
		"ECDSAWithP384AndSHA384",
		"PSSWithSHA384",
		"PKCS1WithSHA384",
		"PSSWithSHA512",
		"PKCS1WithSHA512",
		"Ed25519",
		"ECDSAWithP521AndSHA512",
		"PKCS1WithSHA1",
	}
	if fmt.Sprint(sigalgs) != fmt.Sprint(wantSigalgs) {
		t.Errorf("sigalgs = %v, want %v", sigalgs, wantSigalgs)
	}

	var alpn []string
	for _, ext := range spec.Extensions {
		if e, ok := ext.(*tls.ALPNExtension); ok {
			alpn = e.AlpnProtocols
		}
	}
	if want := []string{"http/1.1"}; fmt.Sprint(alpn) != fmt.Sprint(want) {
		t.Errorf("ALPN = %v, want %v", alpn, want)
	}

	if len(spec.CompressionMethods) != 1 || spec.CompressionMethods[0] != 0 {
		t.Errorf("compression methods = %v, want [0]", spec.CompressionMethods)
	}
}

// TestClaudeCodeWireSpec_ExtensionPermutation pins the captured extension
// permutation by its wire codes, so a spec that grew or lost an extension, or
// reordered them, fails here rather than quietly changing the fingerprint.
func TestClaudeCodeWireSpec_ExtensionPermutation(t *testing.T) {
	spec := claudeCodeWireSpec()
	wantCodes := []uint16{0, 23, 65281, 10, 11, 35, 16, 5, 13, 18, 51, 45, 43}
	got := make([]uint16, 0, len(spec.Extensions))
	for _, ext := range spec.Extensions {
		code, ok := claudeWireExtensionCode(ext)
		if !ok {
			t.Fatalf("extension %T has no wire code mapping", ext)
		}
		got = append(got, code)
	}
	if fmt.Sprint(got) != fmt.Sprint(wantCodes) {
		t.Errorf("extension permutation = %v, want %v", got, wantCodes)
	}
}

func TestClaudeCodeWireProfile_Builds(t *testing.T) {
	profile := claudeCodeWireProfile()
	if profile.GetClientHelloStr() == "" {
		t.Error("expected a non-empty client hello string")
	}
	spec, err := profile.GetClientHelloSpec()
	if err != nil {
		t.Fatalf("GetClientHelloSpec: %v", err)
	}
	if len(spec.CipherSuites) != 17 {
		t.Errorf("profile spec ciphers = %d, want 17", len(spec.CipherSuites))
	}
	transport, err := newClaudeWireTransport()
	if err != nil {
		t.Fatalf("newClaudeWireTransport: %v", err)
	}
	if transport == nil || transport.client == nil {
		t.Fatal("wire transport or its client is nil")
	}
	transport.close()
}

// --- the header order ---

func TestClaudeCodeWireHeaderOrder_IsTheCapturedOrder(t *testing.T) {
	want := []string{
		"Accept", "Authorization", "Content-Type", "User-Agent",
		"X-Claude-Code-Session-Id", "X-Stainless-Arch", "X-Stainless-Lang",
		"X-Stainless-OS", "X-Stainless-Package-Version", "X-Stainless-Retry-Count",
		"X-Stainless-Runtime", "X-Stainless-Runtime-Version", "X-Stainless-Timeout",
		"anthropic-beta", "anthropic-dangerous-direct-browser-access",
		"anthropic-dispatch-id", "anthropic-version", "x-app",
		"x-claude-1p-request-class", "x-claude-code-prompt-id",
		"x-claude-code-request-class", "x-claude-code-sandy-plover",
		"x-client-request-id", "Connection", "Host", "Accept-Encoding", "Content-Length",
	}
	if got := claudeCodeWireHeaderOrder; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("header order = %v, want %v", got, want)
	}
}

func TestClaudeCodeWireHeaders_OrderAndCasing(t *testing.T) {
	headers := map[string]string{
		"content-type":        "application/json",
		"user-agent":          "claude-cli/2.1.337 (external, cli)",
		"authorization":       "Bearer sk-ant-oat-test",
		"accept":              "*/*",
		"anthropic-beta":      "claude-code-20250219",
		"x-app":               "cli",
		"x-client-request-id": "6f1a",
		"x-stainless-lang":    "js",
	}
	ordered := claudeCodeWireHeaders(headers, "https://api.anthropic.com/v1/messages")

	names := make([]string, len(ordered))
	for i, header := range ordered {
		names[i] = header.Name
	}
	want := []string{
		"Accept", "Authorization", "Content-Type", "User-Agent",
		"X-Stainless-Lang", "anthropic-beta", "x-app", "x-client-request-id",
		"Connection", "Host", "Accept-Encoding",
	}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("ordered names = %v, want %v", names, want)
	}

	// Host is the target's, and Accept-Encoding is the captured value because
	// the lane set none.
	for _, header := range ordered {
		switch header.Name {
		case "Host":
			if header.Value != "api.anthropic.com" {
				t.Errorf("Host = %q, want api.anthropic.com", header.Value)
			}
		case "Accept-Encoding":
			if header.Value != claudeCodeWireAcceptEncoding {
				t.Errorf("Accept-Encoding = %q, want %q", header.Value, claudeCodeWireAcceptEncoding)
			}
		}
	}
}

// A header the capture does not name still has to be sent, after the ordered
// set: dropping it would silently discard an operator's or the registry's own
// field.
func TestClaudeCodeWireHeaders_KeepsUnknownHeadersAfterTheOrder(t *testing.T) {
	headers := map[string]string{
		"authorization":     "Bearer sk-ant-oat-test",
		"x-relay-path":      "/v1/messages?beta=true",
		"anthropic-version": "2023-06-01",
		"content-type":      "application/json",
	}
	ordered := claudeCodeWireHeaders(headers, "https://api.anthropic.com/v1/messages")
	names := make([]string, len(ordered))
	for i, header := range ordered {
		names[i] = header.Name
	}
	for _, want := range []string{"x-relay-path", "anthropic-version", "Connection", "Host", "Accept-Encoding"} {
		if !containsString(names, want) {
			t.Errorf("%q was dropped: %v", want, names)
		}
	}
	// The sorted tail keeps the request deterministic even though a map is not.
	if last := names[len(names)-1]; last != "x-relay-path" {
		t.Errorf("last header = %q, want x-relay-path (unknown headers sort after the capture)", last)
	}
}

// A streamed answer keeps the identity pin the shared path sets: the ordering
// never overrides a value the lane chose, and the wire must not advertise
// encodings for an answer that has to arrive token by token.
func TestClaudeCodeWireHeaders_StreamKeepsItsIdentityPin(t *testing.T) {
	ordered := claudeCodeWireHeaders(map[string]string{
		"accept":          "text/event-stream",
		"accept-encoding": "identity",
		"content-type":    "application/json",
	}, "https://api.anthropic.com/v1/messages")
	for _, header := range ordered {
		if header.Name == "Accept-Encoding" && header.Value != "identity" {
			t.Errorf("Accept-Encoding = %q, want the identity pin the lane set", header.Value)
		}
		if header.Name == "Content-Length" {
			t.Error("Content-Length must not be seeded: the transfer writer derives it")
		}
	}
}

// --- the captured wire, end to end ---

// captureServer answers every request it is sent and records each raw request
// head. The order is asserted on the bytes rather than on the parsed request,
// because a parsed http.Header is a map and the order is gone — this is the only
// place the fingerprint is still observable.
type captureServer struct {
	listener net.Listener
	mu       sync.Mutex
	heads    []string
	bodies   []string
}

func newCaptureServer(t *testing.T, responseBody string) *captureServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := &captureServer{listener: listener}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			server.serve(conn, responseBody)
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	return server
}

// serve reads one request head and body, records them, and answers with a fixed
// JSON response.
func (s *captureServer) serve(conn net.Conn, responseBody string) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	reader := bufio.NewReader(conn)
	head := &bytes.Buffer{}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		head.WriteString(line)
		if line == "\r\n" {
			break
		}
	}
	raw := head.String()
	length := 0
	if start := strings.Index(raw, "Content-Length: "); start >= 0 {
		value := strings.TrimSpace(strings.SplitN(raw[start+len("Content-Length: "):], "\r\n", 2)[0])
		length, _ = strconv.Atoi(value)
	}
	requestBody := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(reader, requestBody); err != nil {
			return
		}
	}
	s.mu.Lock()
	s.heads = append(s.heads, raw)
	s.bodies = append(s.bodies, string(requestBody))
	s.mu.Unlock()

	_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(responseBody), responseBody)
}

func (s *captureServer) url() string { return "http://" + s.listener.Addr().String() }

func (s *captureServer) lastRequestBody() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.bodies) == 0 {
		return ""
	}
	return s.bodies[len(s.bodies)-1]
}

func (s *captureServer) lastRequestHead() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.heads) == 0 {
		return ""
	}
	return s.heads[len(s.heads)-1]
}

func (s *captureServer) firstRequestHead() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.heads) == 0 {
		return ""
	}
	return s.heads[0]
}

// TestClaudeCodeWireForward_WritesTheCapturedHeaderOrder drives a request
// through the built wire client and reads the bytes the server was sent.
func TestClaudeCodeWireForward_WritesTheCapturedHeaderOrder(t *testing.T) {
	awaitClaudeWireReady(t)

	server := newCaptureServer(t, `{"id":"msg_1"}`)
	cfg := claudeWireTestConfig(claudeWireMessagesURL(server.url()))
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)

	resp, err := claudeWireSend(context.Background(), cfg.BaseURL,
		proxy.ForwardOpenAIHeaders(cfg, "sk-ant-oat-test", false), body, claudeWireCurrent.Load())
	if err != nil {
		t.Fatalf("claudeWireSend: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	head := server.lastRequestHead()
	if !strings.HasPrefix(head, "POST /v1/messages HTTP/1.1\r\n") {
		t.Fatalf("request line = %q", strings.SplitN(head, "\r\n", 2)[0])
	}
	gotOrder := headerOrderOf(head)
	wantOrder := []string{
		"Accept", "Authorization", "Content-Type", "User-Agent",
		"anthropic-version", "x-app", "Connection", "Host", "Accept-Encoding", "Content-Length",
	}
	if fmt.Sprint(gotOrder) != fmt.Sprint(wantOrder) {
		t.Errorf("wire header order = %v, want %v\nfull request:\n%s", gotOrder, wantOrder, head)
	}

	if got := server.lastRequestBody(); got != string(body) {
		t.Errorf("body = %q, want %q", got, body)
	}
	for _, want := range []string{
		"Host: 127.0.0.1",
		"Accept-Encoding: gzip, deflate, br, zstd",
		"Connection: keep-alive",
	} {
		if !strings.Contains(head, want) {
			t.Errorf("request is missing %q:\n%s", want, head)
		}
	}
}

// The wire must not send Go's alphabetical order: that is the difference the
// edge reads, so the same request is also sent through the shared transport for
// contrast.
func TestClaudeCodeWireForward_LeavesAlphabeticalOrderToTheSharedPath(t *testing.T) {
	server := newCaptureServer(t, `{"id":"msg_1"}`)
	cfg := claudeWireTestConfig(claudeWireMessagesURL(server.url()))
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)

	sharedResp, err := proxy.ForwardOpenAI(context.Background(), plainHTTPClient(), cfg, "sk-ant-oat-test", body, false)
	if err != nil {
		t.Fatalf("shared path: %v", err)
	}
	defer sharedResp.Body.Close()
	sharedOrder := headerOrderOf(server.firstRequestHead())
	if len(sharedOrder) == 0 || sharedOrder[0] != "Host" {
		t.Fatalf("the shared path did not reach the capture server: %v", sharedOrder)
	}

	awaitClaudeWireReady(t)
	wireResp, err := claudeWireSend(context.Background(), cfg.BaseURL,
		proxy.ForwardOpenAIHeaders(cfg, "sk-ant-oat-test", false), body, claudeWireCurrent.Load())
	if err != nil {
		t.Fatalf("claudeWireSend: %v", err)
	}
	defer wireResp.Body.Close()
	wireOrder := headerOrderOf(server.lastRequestHead())

	if fmt.Sprint(wireOrder) == fmt.Sprint(sharedOrder) {
		t.Errorf("the wire order %v is the shared path's order; the fingerprint is not being applied", wireOrder)
	}
	if wireOrder[0] != "Accept" {
		t.Errorf("wire order starts at %q, want Accept", wireOrder[0])
	}
	if wireOrder[len(wireOrder)-1] != "Content-Length" {
		t.Errorf("wire order ends at %q, want Content-Length", wireOrder[len(wireOrder)-1])
	}
}

// --- lazy, fail-open ---

// TestClaudeWireReady_NeverBlocksTheChatPath proves the contract the whole lane
// rests on: the client is built in the background, so a chat request that
// arrives while the build is still running is answered instead of waiting. It
// also proves the request is served on the shared transport in the meantime and
// rides the wire once the build lands.
func TestClaudeWireReady_NeverBlocksTheChatPath(t *testing.T) {
	resetClaudeWireForTest(t)

	release := make(chan struct{})
	built := make(chan struct{})
	previousBuild := claudeWireBuild
	claudeWireBuild = func() (*claudeWireTransport, error) {
		<-release
		close(built)
		return newClaudeWireTransport()
	}
	t.Cleanup(func() { claudeWireBuild = previousBuild })

	start := time.Now()
	ready := ClaudeWireReady()
	elapsed := time.Since(start)
	if elapsed > 50*time.Millisecond {
		t.Errorf("ClaudeWireReady blocked for %v while the build was still running", elapsed)
	}
	if ready {
		t.Fatal("the wire must report unready while its build is in flight")
	}

	server := newCaptureServer(t, `{"id":"msg_1"}`)
	cfg := claudeWireTestConfig(claudeWireMessagesURL(server.url()))
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)

	resp, err := ClaudeCodeWireForward(context.Background(), plainHTTPClient(), cfg, "sk-ant-oat-test", body, false)
	if err != nil {
		t.Fatalf("ClaudeCodeWireForward before the build landed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 on the shared transport", resp.StatusCode)
	}
	fallbackOrder := headerOrderOf(server.firstRequestHead())
	if len(fallbackOrder) < 4 {
		t.Errorf("the fallback request carried %v, want the shared path's header set", fallbackOrder)
	}

	close(release)
	select {
	case <-built:
	case <-time.After(5 * time.Second):
		t.Fatal("the background build never finished")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !ClaudeWireReady() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !ClaudeWireReady() {
		t.Fatal("the wire never became ready after the build finished")
	}

	wireServer := newCaptureServer(t, `{"id":"msg_2"}`)
	wireCfg := claudeWireTestConfig(claudeWireMessagesURL(wireServer.url()))
	resp, err = ClaudeCodeWireForward(context.Background(), plainHTTPClient(), wireCfg, "sk-ant-oat-test", body, false)
	if err != nil {
		t.Fatalf("ClaudeCodeWireForward after the build landed: %v", err)
	}
	defer resp.Body.Close()
	wireOrder := headerOrderOf(wireServer.lastRequestHead())
	if len(wireOrder) < 8 {
		t.Errorf("the ready lane did not ride the wire: %v", wireOrder)
	}
	if fmt.Sprint(wireOrder) == fmt.Sprint(fallbackOrder) {
		t.Errorf("the ready lane still writes the shared path's order: %v", wireOrder)
	}
}

// A connection an operator routed through a proxy must not have that egress
// silently replaced: the wire client dials direct, so such a request keeps the
// shared transport — which carries the proxy — rather than leaving from the host
// IP while the dashboard still shows the connection as proxied.
func TestClaudeCodeWireForward_KeepsAProxiedConnectionOnTheSharedTransport(t *testing.T) {
	awaitClaudeWireReady(t)

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() {
			t.Errorf("the shared transport must send a proxied request in absolute form, got %q", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"via_proxy"}`))
	}))
	defer proxy.Close()

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a proxied wire request must not reach the target directly")
	}))
	defer target.Close()

	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatalf("parse the proxy URL: %v", err)
	}
	proxied := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	cfg := claudeWireTestConfig(claudeWireMessagesURL(target.URL))
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	resp, err := ClaudeCodeWireForward(context.Background(), proxied, cfg, "sk-ant-oat-test", body, false)
	if err != nil {
		t.Fatalf("ClaudeCodeWireForward: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 from the proxied shared transport", resp.StatusCode)
	}
	decoded, _ := io.ReadAll(resp.Body)
	if strings.TrimSpace(string(decoded)) != `{"id":"via_proxy"}` {
		t.Errorf("body = %q, want the answer the assigned proxy returned", decoded)
	}
	if !ClaudeWireReady() {
		t.Error("a proxied connection must not retire the wire")
	}
}

// The request advertises the captured Accept-Encoding, and the transport the
// wire client runs on unwraps what the edge answers with (it sees a request that
// offers gzip, so gzip, deflate, br and zstd are all decoded before the caller
// reads the body). A compressed answer must still arrive as JSON.
func TestClaudeCodeWireForward_DecodesANegotiatedEncoding(t *testing.T) {
	awaitClaudeWireReady(t)

	var compressed []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(compressed)
	}))
	defer server.Close()

	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(`{"id":"msg_gzip"}`)); err != nil {
		t.Fatalf("gzip the fixture: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close the gzip stream: %v", err)
	}
	compressed = buf.Bytes()

	cfg := claudeWireTestConfig(claudeWireMessagesURL(server.URL))
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	resp, err := ClaudeCodeWireForward(context.Background(), plainHTTPClient(), cfg, "sk-ant-oat-test", body, false)
	if err != nil {
		t.Fatalf("ClaudeCodeWireForward: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Errorf("Content-Encoding = %q, want it stripped with the body decoded", got)
	}
	decoded, _ := io.ReadAll(resp.Body)
	if strings.TrimSpace(string(decoded)) != `{"id":"msg_gzip"}` {
		t.Errorf("body = %q, want the decoded answer", decoded)
	}
	if !ClaudeWireReady() {
		t.Error("a decoded response must leave the wire enabled")
	}
}

func TestClaudeCodeWireForward_DecodesGzipDespiteIdentity(t *testing.T) {
	awaitClaudeWireReady(t)
	const frame = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, frame)
		_ = zw.Close()
	}))
	defer server.Close()
	cfg := claudeWireTestConfig(claudeWireMessagesURL(server.URL))
	resp, err := ClaudeCodeWireForward(context.Background(), plainHTTPClient(), cfg, "sk-ant-oat-test", []byte(`{"stream":true}`), true)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != frame {
		t.Fatalf("read SSE: got %q, err %v, want %q", got, err, frame)
	}
}

// A TLS-inspecting proxy that re-signs the chain fails verification on the wire
// client, which must retire itself and replay the request on the shared
// transport — the one path in this codebase that owns the insecure retry.
func TestClaudeCodeWireForward_CertFailureFallsBackToTheSharedTransport(t *testing.T) {
	awaitClaudeWireReady(t)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"msg_tls"}`))
	}))
	defer server.Close()

	cfg := claudeCodeWireTLSConfig(claudeWireMessagesURL(server.URL))
	body := []byte(`{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	resp, err := ClaudeCodeWireForward(context.Background(), plainHTTPClient(), cfg, "sk-ant-oat-test", body, false)
	if err != nil {
		t.Fatalf("ClaudeCodeWireForward: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 from the insecure replay", resp.StatusCode)
	}
	if ClaudeWireReady() {
		t.Error("a certificate verification failure must retire the wire for the process")
	}
}

// TestClaudeWireCertError_ClassifiesTheChain proves the classification walks the
// error chain rather than matching text: utls answers with its own verification
// error type, which unwraps to the x509 causes.
func TestClaudeWireCertError_ClassifiesTheChain(t *testing.T) {
	verify := &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}
	if !claudeWireCertError(fmt.Errorf("wrapped: %w", &urlError{err: verify})) {
		t.Error("a utls verification failure must be classified as a certificate error")
	}
	if !claudeWireCertError(verify) {
		t.Error("a utls verification failure must be classified as a certificate error")
	}
	if claudeWireCertError(errors.New("connection refused")) {
		t.Error("a dial failure must not be classified as a certificate error")
	}
	if claudeWireCertError(&urlError{err: errors.New("proxy connect tunnel failed")}) {
		t.Error("a proxy failure must not be classified as a certificate error")
	}
}

// --- the pool timeout ---

func TestResolveClaudeTLSPoolIdleTimeout(t *testing.T) {
	t.Setenv("CLAUDE_TLS_POOL_IDLE_TIMEOUT_MS", "")
	if got := constants.ResolveClaudeTLSPoolIdleTimeout(); got != 90*time.Second {
		t.Errorf("default idle timeout = %v, want 90s", got)
	}
	t.Setenv("CLAUDE_TLS_POOL_IDLE_TIMEOUT_MS", "5000")
	if got := constants.ResolveClaudeTLSPoolIdleTimeout(); got != 5*time.Second {
		t.Errorf("CLAUDE_TLS_POOL_IDLE_TIMEOUT_MS=5000 gave %v, want 5s", got)
	}
	for _, value := range []string{"", "abc", "0", "-1"} {
		t.Setenv("CLAUDE_TLS_POOL_IDLE_TIMEOUT_MS", value)
		if got := constants.ResolveClaudeTLSPoolIdleTimeout(); got != 90*time.Second {
			t.Errorf("%q gave %v, want the 90s default", value, got)
		}
	}
}

// --- helpers ---

func resetClaudeWireForTest(t *testing.T) {
	t.Helper()
	ResetClaudeWireForTest()
	t.Cleanup(ResetClaudeWireForTest)
}

// awaitClaudeWireReady arms the lazy build and waits for it, because a test that
// exercises the wire itself needs the client rather than the fallback.
func awaitClaudeWireReady(t *testing.T) {
	t.Helper()
	resetClaudeWireForTest(t)
	if ClaudeWireReady() {
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	for !ClaudeWireReady() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !ClaudeWireReady() {
		t.Fatal("the wire never became ready")
	}
}

// claudeWireExtensionCode maps a spec extension to its TLS extension_type, so a
// test can assert the captured permutation itself rather than a shape of it.
func claudeWireExtensionCode(ext tls.TLSExtension) (uint16, bool) {
	switch ext.(type) {
	case *tls.SNIExtension:
		return 0, true
	case *tls.ExtendedMasterSecretExtension:
		return 23, true
	case *tls.RenegotiationInfoExtension:
		return 65281, true
	case *tls.SupportedCurvesExtension:
		return 10, true
	case *tls.SupportedPointsExtension:
		return 11, true
	case *tls.SessionTicketExtension:
		return 35, true
	case *tls.ALPNExtension:
		return 16, true
	case *tls.StatusRequestExtension:
		return 5, true
	case *tls.SignatureAlgorithmsExtension:
		return 13, true
	case *tls.SCTExtension:
		return 18, true
	case *tls.KeyShareExtension:
		return 51, true
	case *tls.PSKKeyExchangeModesExtension:
		return 45, true
	case *tls.SupportedVersionsExtension:
		return 43, true
	default:
		return 0, false
	}
}

func claudeWireTestConfig(baseURL string) *providers.ProviderConfig {
	return &providers.ProviderConfig{
		BaseURL:    baseURL,
		AuthScheme: "bearer",
		AuthHeader: "Authorization",
		StaticHeaders: map[string]string{
			"anthropic-version": "2023-06-01",
			"x-app":             "cli",
			"User-Agent":        "claude-cli/2.1.337 (external, cli)",
		},
	}
}

// claudeCodeWireTLSConfig is the same lane against a TLS test server: the wire
// client's own roots reject that certificate, which is the MITM case the lane
// has to survive.
func claudeCodeWireTLSConfig(baseURL string) *providers.ProviderConfig {
	cfg := claudeWireTestConfig(baseURL)
	cfg.StaticHeaders = map[string]string{"Content-Type": "application/json"}
	return cfg
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// headerOrderOf reads the header names off a raw request head, in the order they
// were written.
func headerOrderOf(head string) []string {
	order := make([]string, 0, 12)
	for _, line := range strings.Split(head, "\r\n")[1:] {
		name, _, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		order = append(order, strings.TrimSpace(name))
	}
	return order
}

// urlError is the shape Go wraps a transport failure in, so the classification
// tests can prove errors.As walks through it.
type urlError struct {
	err error
}

func (e *urlError) Error() string { return "Get \"url\": " + e.err.Error() }

func (e *urlError) Unwrap() error { return e.err }

// plainHTTPClient is the client the shared transport uses for the tests here:
// a capture server speaks plain HTTP, so nothing special is configured.
func plainHTTPClient() *http.Client { return &http.Client{} }

// claudeWireMessagesURL points a capture server at the Messages path, the one
// the captured request is written for.
func claudeWireMessagesURL(base string) string { return base + "/v1/messages" }
