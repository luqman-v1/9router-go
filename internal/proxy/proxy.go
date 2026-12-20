package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"

	"9router/proxy/internal/log"
)

// UpstreamError captures a non-200 upstream response.
type UpstreamError struct {
	StatusCode int
	Body       []byte
	// Header is the upstream response's headers. Rate-limit carriers such as
	// Retry-After live only here — a Gemini/Antigravity 429 body repeats the
	// wait in a google.rpc.RetryInfo payload at best — and the error is built
	// where the response is still in hand, so this is the only chance to keep
	// them.
	Header http.Header
	// Local marks a refusal this gateway produced itself, before the upstream
	// was dialed (admission control: a full per-connection queue). Downstream
	// failover must not cool an account over it — the credential was never
	// exercised — and it must never be inferred from the body: an upstream that
	// echoes a matching payload would otherwise dodge its own cooldown.
	Local bool
	// ReadErr records a failure to read the error body in full (a truncated or
	// mis-declared response). The status and whatever bytes arrived are still
	// valid and callers branch on the status, so a read failure must not erase
	// it — See doRequestOnce.
	ReadErr error
}

func (e *UpstreamError) Error() string {
	// Include the upstream body (truncated) so 4xx/5xx failures are diagnosable
	// from the fallback log alone — the body often carries Google/Antigravity's
	// actual rejection reason ("Invalid tool parameters", unknown model, etc.).
	body := strings.TrimSpace(string(e.Body))
	if strings.HasPrefix(body, "<!DOCTYPE html") || strings.HasPrefix(body, "<html") {
		lower := strings.ToLower(body)
		if strings.Contains(lower, "cloudflare") || strings.Contains(lower, "attention required") {
			return fmt.Sprintf("upstream returned %d: Cloudflare WAF challenge (Attention Required!): check User-Agent or network proxy", e.StatusCode)
		}
		if titleStart := strings.Index(lower, "<title>"); titleStart != -1 {
			titleEnd := strings.Index(lower[titleStart:], "</title>")
			if titleEnd != -1 {
				titleText := strings.TrimSpace(body[titleStart+7 : titleStart+titleEnd])
				return fmt.Sprintf("upstream returned %d: HTML page (%s)", e.StatusCode, titleText)
			}
		}
		return fmt.Sprintf("upstream returned %d: HTML error page", e.StatusCode)
	}
	if len(body) > 512 {
		body = body[:512] + "... (truncated)"
	}
	if body != "" {
		return fmt.Sprintf("upstream returned %d: %s", e.StatusCode, body)
	}
	return fmt.Sprintf("upstream returned %d", e.StatusCode)
}

// ErrStrictProxyRequired reports a request that was told never to leave over
// the direct IP and could not honour that. Mirrors upstream's
// "[ProxyFetch] Proxy required but failed (strictProxy=true)" refusal
// (decolua/9router#4333).
var ErrStrictProxyRequired = errors.New("proxy required but failed (strictProxy=true)")

var directProxyClient = &http.Client{
	// Truly direct: this client exists to replay a failed proxied attempt from
	// the host's own address, so it must never route through the ambient proxy
	// NewSafeTransport would install.
	Transport: NewDirectSafeTransport(),
}

// insecureClientCache memoises one InsecureSkipVerify client per proxy URL,
// mirroring the proxyClients cache in the chat handler: a transport pins a
// connection pool, so a client built per retry would leak one pool per
// intercepted request. Only pools an operator actually assigns land here, so
// the map is as small as the connection table and needs no eviction.
var (
	insecureClientsMu sync.RWMutex
	insecureClients   = make(map[string]*http.Client)
)

// strictTLSRequested reports whether the operator opted out of the insecure
// TLS fallback with STRICT_SSL=true or =1, matching upstream's opt-out. Read
// per request rather than cached at init: upstream reads process.env on every
// call, and a test that flips the flag must not need a new process.
func strictTLSRequested() bool {
	v := strings.TrimSpace(os.Getenv("STRICT_SSL"))
	return v == "true" || v == "1"
}

// InsecureClientFor returns the cached client that reaches proxyURL with
// certificate verification disabled, or "" for a direct one. Callers check
// strictTLSRequested first, exactly as upstream checks STRICT_SSL before
// building its insecure dispatcher.
func InsecureClientFor(proxyURL string) *http.Client {
	insecureClientsMu.RLock()
	client, ok := insecureClients[proxyURL]
	insecureClientsMu.RUnlock()
	if ok {
		return client
	}

	insecureClientsMu.Lock()
	defer insecureClientsMu.Unlock()
	if client, ok = insecureClients[proxyURL]; ok {
		return client
	}
	transport := NewSafeTransportForProxy(proxyURL)
	// Mutate rather than replace: replacing the whole config would drop the
	// classical curve fallbacks the shared outbound transport now carries
	// (decolua/9router@bcab1426 parity), and the retry dials the same DPI'd
	// path that failed the first time.
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.InsecureSkipVerify = true
	client = &http.Client{Transport: transport, Timeout: directProxyClient.Timeout}
	insecureClients[proxyURL] = client
	return client
}

func isProxyFailure(err error, resp *http.Response) bool {
	if resp != nil && resp.StatusCode == http.StatusForbidden {
		// X-Proxy-Error is the only marker our own proxy stack sets, so it is
		// the one signal a 403 response carries about where it came from. A
		// full response with a status code means the request reached the far
		// end: an endpoint's own text/plain 403 must surface as an
		// UpstreamError, not re-dial a non-idempotent paid POST direct — the
		// hazard the SendOnce doc names for exactly this shape.
		if resp.Header.Get("X-Proxy-Error") != "" {
			return true
		}
	}
	if err != nil {
		errStr := strings.ToLower(err.Error())
		if strings.Contains(errStr, "proxy") || strings.Contains(errStr, "connect tunnel failed") || strings.Contains(errStr, "blocked-by-allowlist") || strings.Contains(errStr, "forbidden") {
			return true
		}
	}
	return false
}

// strictProxyCtxKey carries the strict-proxy decision down to DoRequest.
type strictProxyCtxKey struct{}

// WithStrictProxy marks ctx so DoRequest refuses to replay a failed proxy
// attempt directly (decolua/9router#4333). intended says whether a proxy was
// configured at all, and it is load-bearing: callers such as the Qoder
// executor set strictProxy to mean "do not replay this request directly if the
// proxy fails" — a replayed COSY signature answers 403 — not "a proxy must
// exist". With nothing configured those callers must keep working direct, so
// the intent test belongs in the flag rather than being assumed at the write
// site.
func WithStrictProxy(ctx context.Context, intended bool) context.Context {
	return context.WithValue(ctx, strictProxyCtxKey{}, intended)
}

// strictOnly reports whether ctx forbids the direct replay.
func strictOnly(ctx context.Context) bool {
	intended, ok := ctx.Value(strictProxyCtxKey{}).(bool)
	return ok && intended
}

// StrictProxy reports whether ctx forbids routing around the assigned proxy.
// Exported for the executor retry layer, which must not answer a strict-proxy
// caller with a direct replay.
func StrictProxy(ctx context.Context) bool { return strictOnly(ctx) }

// newJSONRequest builds one replayable request. body is a []byte, so
// http.NewRequestWithContext installs a GetBody and no replay has to buffer a
// body the first attempt already consumed.
func newJSONRequest(ctx context.Context, method, url string, headers map[string]string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// A streaming lane asks for an event stream. Pin identity so an edge or
	// provider cannot answer with a buffered gzip stream that arrives as one
	// burst instead of token by token. An explicit encoding always wins.
	if req.Header.Get("Accept-Encoding") == "" && strings.Contains(strings.ToLower(req.Header.Get("Accept")), "text/event-stream") {
		req.Header.Set("Accept-Encoding", "identity")
	}
	return req, nil
}

// idleConnClosedError is the wording net/http reports when the peer closed a
// pooled connection under a request that was already being written — Go replays
// that itself only for idempotent methods, and this router sends POSTs. The
// sentinel is unexported, so its text is the only handle on it; no other error
// carries that phrase.
const idleConnClosedError = "http: server closed idle connection"

// isDeadKeepAliveSocket reports whether err is a pooled connection the upstream
// edge had already closed, with no response byte in hand. The nil resp is
// load-bearing: once a header or a status arrived the request reached the
// provider, and replaying it would run the request twice.
//
// The transport hands back the failure in one of two shapes: the stdlib's own
// errServerClosedIdle for a socket closed while the request was in flight, or
// the read error itself — io.EOF from a clean FIN, ECONNRESET ("connection reset
// by peer") or EPIPE ("broken pipe") from an abrupt one. A transport wrapped
// transportReadFromServerError is unwrapped by net/http before the caller sees
// it, so the chain is walked rather than the outer text alone.
//
// ECONNRESET and EPIPE are classified with errors.Is against the syscall errno
// rather than substring text (§4.E): an error chain can wrap them at any depth
// (*net.OpError, *os.SyscallError, *url.Error), and a message that merely
// mentions "broken pipe" from an unrelated cause must not be retried. The
// unexported errServerClosedIdle sentinel has no exported handle, so its
// wording is the only way to recognise it.
func isDeadKeepAliveSocket(err error, resp *http.Response) bool {
	if err == nil || resp != nil {
		return false
	}
	if errors.Is(err, io.EOF) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), idleConnClosedError)
}

// send performs one attempt through client, defaulting to the shared client.
//
// One attempt may land on an idle keep-alive socket the upstream edge already
// reaped (a load balancer's idle timeout, a NAT reaping the mapping). Nothing
// reached the provider, so the request is replayed exactly once on a fresh
// socket — upstream decolua/9router@963787f73. Only a request whose body can be
// rebuilt (req.GetBody, which http.NewRequestWithContext installs for every
// request this file builds) is replayed: the first attempt consumed the bytes
// and a truncated POST is worse than the failure it would replace. A replay that
// still fails is reported verbatim, so the caller sees one error and not two.
//
// shortcut: an origin that closes every keep-alive socket it accepts makes each
// request pay one extra dial. Upstream accepts that cost; track the retry in
// metrics before adding a circuit breaker.
func send(client *http.Client, req *http.Request) (*http.Response, error) {
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if !isDeadKeepAliveSocket(err, resp) {
		return resp, err
	}
	if req.GetBody == nil || req.Context().Err() != nil {
		return resp, err
	}

	body, bodyErr := req.GetBody()
	if bodyErr != nil {
		return nil, fmt.Errorf("rewind body for dead keep-alive retry: %w", bodyErr)
	}
	// Drop the rest of the idle set before redialing, so the retry dials a
	// socket instead of racing another dead one out of the same pool.
	client.CloseIdleConnections()
	log.Warn("proxy", "keep-alive connection closed before the response, retrying on a fresh socket", "url", req.URL.String(), "error", err)

	retryReq := req.Clone(req.Context())
	retryReq.Body = body
	resp, err = client.Do(retryReq)
	if err != nil {
		return nil, fmt.Errorf("upstream request after dead keep-alive retry: %w", err)
	}
	return resp, nil
}

// replayDirect retries the request once through directProxyClient.
func replayDirect(ctx context.Context, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	directReq, err := newJSONRequest(ctx, method, url, headers, body)
	if err != nil {
		return nil, err
	}
	return send(directProxyClient, directReq)
}

// replayInsecureTLS retries the request once through the cached client that
// skips certificate verification.
func replayInsecureTLS(ctx context.Context, proxyURL, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	retryReq, err := newJSONRequest(ctx, method, url, headers, body)
	if err != nil {
		return nil, err
	}
	return send(InsecureClientFor(proxyURL), retryReq)
}

// unwrapHTTPTransport strips router transport wrappers (ForbidDirectReplay and
// FallbackTransport) to recover the underlying *http.Transport. Without this,
// a strict-proxy client's forbidDirectReplayTransport hid its Proxy func from
// stealth TLS clients and insecure-TLS retries, causing strict pools to dial
// direct instead of through the assigned proxy.
func unwrapHTTPTransport(rt http.RoundTripper) *http.Transport {
	for rt != nil {
		switch t := rt.(type) {
		case *http.Transport:
			return t
		case forbidDirectReplayTransport:
			rt = t.base
		case *FallbackTransport:
			rt = t.Base
		case connectBudgetTransport:
			rt = t.base
		default:
			return nil
		}
	}
	return nil
}

// ProxyURLForTarget reports the proxy URL a client dials to reach target, or ""
// when it dials directly. Unwraps router transport wrappers so strict-proxy and
// fallback-wrapped clients preserve their assigned proxy across stealth stacks.
func ProxyURLForTarget(client *http.Client, target *url.URL) string {
	if client == nil || target == nil {
		return ""
	}
	tr := unwrapHTTPTransport(client.Transport)
	if tr == nil || tr.Proxy == nil {
		return ""
	}
	u, err := tr.Proxy(&http.Request{URL: target})
	if err != nil || u == nil {
		return ""
	}
	return u.String()
}

// proxyURLFor reports the proxy a client dials, or "" when it dials directly.
func proxyURLFor(client *http.Client) string {
	// A fixed Proxy func is an *url.URL under the hood, so asking it about a
	// throwaway URL reveals the destination without touching the network.
	return ProxyURLForTarget(client, &url.URL{Scheme: "https", Host: "proxy-target.invalid"})
}

// isCertificateFailure reports whether err is a TLS chain verification
// failure — the class upstream retries with rejectUnauthorized:false. The
// stdlib wraps the cause in a *url.Error, so errors.As unwraps to the typed
// certificate error. A substring test cannot serve here: isProxyFailure's text
// matching would also classify any unrelated error whose message happens to
// mention a proxy.
func isCertificateFailure(err error) bool {
	if err == nil {
		return false
	}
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

// directReplayForbidder is implemented by the transport a strict pool is
// handed, which is how the decision travels with a cached client: proxy
// clients are pooled per URL, so two connections can name the same URL and
// disagree about strict, and no caller should have to know which it holds.
type directReplayForbidder interface {
	forbidsDirectReplay() bool
}

// forbidDirectReplayTransport is the wrapper ForbidDirectReplay installs.
type forbidDirectReplayTransport struct{ base http.RoundTripper }

func (t forbidDirectReplayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}

func (forbidDirectReplayTransport) forbidsDirectReplay() bool { return true }

// ForbidDirectReplay returns a client whose requests may never be replayed
// from the operator's real IP after a proxy refusal (decolua/9router#4333).
func ForbidDirectReplay(client *http.Client) *http.Client {
	clone := *client
	clone.Transport = forbidDirectReplayTransport{base: client.Transport}
	return &clone
}

// forbidsDirectReplay reports whether a pooled client asked for the marker.
func forbidsDirectReplay(client *http.Client) bool {
	if client == nil {
		return false
	}
	marker, ok := client.Transport.(directReplayForbidder)
	return ok && marker.forbidsDirectReplay()
}

// ForbidsDirectReplay reports whether client was marked to refuse the direct
// replay, i.e. whether it is the client a strict pool handed out.
func ForbidsDirectReplay(client *http.Client) bool {
	return forbidsDirectReplay(client)
}

// DoRequest sends an HTTP POST to url with body and auth, returns the raw response.
// Caller must close resp.Body.
//
// A proxy refusal is replayed through the direct client so one dead proxy does
// not take the provider down with it — unless the proxy is one the operator
// assigned, or ctx carries WithStrictProxy. Both turn that replay into an error
// instead of publishing the operator's egress IP (decolua/9router#4333). A
// certificate verification failure gets its own single replay with verification
// disabled, for the corporate proxies and antivirus middleboxes that re-sign
// TLS, unless STRICT_SSL forbids it.
func DoRequest(ctx context.Context, client *http.Client, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	return doPreparedRequest(ctx, client, method, url, headers, canonicalChatBody(body))
}

// All retries must reuse the prepared bytes, including any signature or content encoding.
func doPreparedRequest(ctx context.Context, client *http.Client, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	return retryTransientUpstream(ctx, func(c context.Context) (*http.Response, error) {
		return doRequestOnce(c, client, method, url, headers, body)
	})
}

// SendOnce sends one JSON request through client and returns whatever answer
// arrives, whatever its status. Unlike DoRequest it never replays: no
// transient-status retry, no direct replay after an apparent proxy failure (a
// text/plain 403 from the endpoint itself looks like one), and no insecure-TLS
// retry. It is for requests the router must not repeat on its own initiative,
// such as a custom JSON business endpoint whose operation may already have
// run. The caller owns resp.Body and decides which statuses are errors.
func SendOnce(ctx context.Context, client *http.Client, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	req, err := newJSONRequest(ctx, method, url, headers, canonicalChatBody(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	resp, err := send(client, req)
	if err != nil {
		return nil, fmt.Errorf("upstream request: %w", err)
	}
	return resp, nil
}

// doRequestOnce performs a single attempt.
func doRequestOnce(ctx context.Context, client *http.Client, method, url string, headers map[string]string, body []byte) (*http.Response, error) {
	req, err := newJSONRequest(ctx, method, url, headers, body)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	resp, err := send(client, req)

	switch {
	case isCertificateFailure(err):
		if strictTLSRequested() {
			break
		}
		log.Warn("proxy", "TLS verification failed, retrying without certificate verification", "url", url, "error", err)
		if resp, err = replayInsecureTLS(ctx, proxyURLFor(client), method, url, headers, body); err != nil {
			return nil, fmt.Errorf("upstream request after insecure TLS retry: %w", err)
		}
	case isProxyFailure(err, resp):
		if resp != nil {
			resp.Body.Close()
		}
		// A strict connection refuses on the context; a strict pool refuses
		// through the cached client it handed out, so every caller of the
		// shared cache is covered without threading a flag through each of
		// them. A proxy pool the operator assigned is refused on the same
		// grounds: the direct replay below would answer the request from the
		// host's real IP while the dashboard still shows it as proxied.
		if strictOnly(req.Context()) || forbidsDirectReplay(client) || proxiesViaAssignment(client) {
			return nil, fmt.Errorf("assigned proxy failed, refusing to route direct (%w): %w", err, ErrStrictProxyRequired)
		}
		log.Warn("proxy", "request through the proxy failed, retrying direct", "url", url, "error", err)
		if resp, err = replayDirect(ctx, method, url, headers, body); err != nil {
			return nil, fmt.Errorf("upstream request direct after proxy failure: %w", err)
		}
	}

	if err != nil {
		return nil, fmt.Errorf("upstream request: %w", err)
	}
	UnwrapIdentityGzip(req, resp)
	if resp.StatusCode != http.StatusOK {
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
		resp.Body.Close()
		// Keep the status even when the body could not be read in full. The
		// status is the part callers act on: retryable-error classification,
		// account failover and the free-tier refusal check all branch on it. A
		// plain fmt.Errorf here discarded the code, so a truncated error body
		// turned a 403 into an opaque 502 that no retry could recognise.
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Body: errBody, Header: resp.Header, ReadErr: readErr}
	}
	return resp, nil
}
