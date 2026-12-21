package executor

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// Qoder model-server fallback: Qoder's newer HTTP surface bypasses the COSY
// managed queue (p4/RESOURCE_LIMIT). Reverse-engineered from qodercli-wake
// 1.1.58: POST /model/v1/chat/completions on api2-v2.qoder.sh, SSE response,
// host resolved through Qoder's signed Aliyun HTTPDNS endpoint. The host
// currently has no HTTPDNS A records (probed 2026-12-20); resolution is cached
// and an empty answer skips the fallback instead of delaying COSY.
// The HTTPDNS account id and signing secret are the official client SDK
// constants embedded in qodercli-wake's qoder_auth_wasm, not operator secrets;
// the account id cannot be configured away without a replacement resolver.
const (
	qoderModelServerHostEnv     = "QODER_MODEL_SERVER_HOST"
	qoderModelServerHostDefault = "api2-v2.qoder.sh"
	qoderModelServerPath        = "/model/v1/chat/completions"
	qoderHTTPDNSAccountID       = "183012"
	qoderHTTPDNSSecret          = "9f1dff714a390b20aeb19175ecc496e6"
	qoderHTTPDNSBaseURL         = "https://203.107.1.100"
	qoderHTTPDNSHostHeader      = "resolvers.httpdns.aliyuncs.com"
	qoderHTTPDNSEmptyTTL        = 5 * time.Minute
)

var (
	qoderHTTPDNSBaseURLOverride = "" // tests point this at httptest
	qoderHTTPDNSClient          = &http.Client{Timeout: 5 * time.Second}
	qoderHTTPDNSCache           sync.Map // host -> {ip string, expires time.Time}
)

type qoderHTTPDNSCacheEntry struct {
	ip      string
	expires time.Time
}

func qoderModelServerHost() string {
	if h := strings.TrimSpace(os.Getenv(qoderModelServerHostEnv)); h != "" {
		return strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
	}
	return qoderModelServerHostDefault
}

func qoderHTTPDNSSignature(host string, ts int64) string {
	sum := md5.Sum([]byte(fmt.Sprintf("%s-%s-%d", host, qoderHTTPDNSSecret, ts)))
	return hex.EncodeToString(sum[:])
}

// qoderResolveModelServerHost returns an IP for the Qoder model-server host.
// Hosts that already contain a port or are IP literals are used as-is.
func qoderResolveModelServerHost(ctx context.Context, host string) (string, error) {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host, nil
	}
	if net.ParseIP(host) != nil {
		return host, nil
	}
	if entry, ok := qoderHTTPDNSCache.Load(host); ok {
		e := entry.(qoderHTTPDNSCacheEntry)
		if time.Now().Before(e.expires) {
			if e.ip == "" {
				return "", fmt.Errorf("qoder model-server host %s has no HTTPDNS A record", host)
			}
			return e.ip, nil
		}
	}
	base := qoderHTTPDNSBaseURL
	if qoderHTTPDNSBaseURLOverride != "" {
		base = qoderHTTPDNSBaseURLOverride
	}
	ts := time.Now().Unix()
	params := url.Values{}
	params.Set("host", host)
	params.Set("query", "4")
	params.Set("t", fmt.Sprintf("%d", ts))
	params.Set("s", qoderHTTPDNSSignature(host, ts))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/%s/sign_d?%s", base, qoderHTTPDNSAccountID, params.Encode()), nil)
	if err != nil {
		return "", err
	}
	req.Host = qoderHTTPDNSHostHeader
	resp, err := qoderHTTPDNSClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("qoder HTTPDNS status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	var parsed struct {
		IPs []string `json:"ips"`
		TTL int      `json:"ttl"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", err
	}
	ttl := qoderHTTPDNSEmptyTTL
	if parsed.TTL > 0 {
		ttl = time.Duration(parsed.TTL) * time.Second
	}
	if len(parsed.IPs) == 0 {
		qoderHTTPDNSCache.Store(host, qoderHTTPDNSCacheEntry{expires: time.Now().Add(ttl)})
		return "", fmt.Errorf("qoder model-server host %s has no HTTPDNS A record", host)
	}
	qoderHTTPDNSCache.Store(host, qoderHTTPDNSCacheEntry{ip: parsed.IPs[0], expires: time.Now().Add(ttl)})
	return parsed.IPs[0], nil
}

func qoderModelServerClient(req *Request, host, ip string) *http.Client {
	var base *http.Transport
	if req.Client != nil {
		if tr, ok := req.Client.Transport.(*http.Transport); ok && tr != nil {
			base = tr.Clone()
		}
	}
	if base == nil {
		base = http.DefaultTransport.(*http.Transport).Clone()
	}
	addr := host
	if ip != "" {
		if _, port, err := net.SplitHostPort(host); err == nil {
			addr = net.JoinHostPort(ip, port)
		} else {
			addr = net.JoinHostPort(ip, "443")
		}
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	base.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, addr)
	}
	return &http.Client{Transport: base, Timeout: 0}
}

// qoderTryModelServerFallback sends the original OpenAI request to Qoder's
// model-server HTTP surface. It returns handled=true only after it has written
// a successful response to w; any failure returns false so the caller resumes
// the COSY queue loop.
func qoderTryModelServerFallback(
	ctx context.Context,
	w http.ResponseWriter,
	req *Request,
	creds QoderCosyCreds,
	built qoderBuiltChat,
	region QoderRegion,
) (bool, error) {
	if region != QoderRegionIntl {
		return false, nil
	}
	host := qoderModelServerHost()
	resolved, err := qoderResolveModelServerHost(ctx, host)
	if err != nil {
		log.Warn("qoder", "model-server fallback skipped", "host", host, "error", err.Error())
		return false, nil
	}
	ip := ""
	if net.ParseIP(resolved) != nil {
		ip = resolved
	}
	var body map[string]any
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return false, nil
	}
	body["model"] = built.QoderKey
	body["stream"] = true
	body["stream_options"] = map[string]any{"include_usage": true}
	requestID := qoderPayloadString(built.Payload, "request_id")
	requestSetID := qoderPayloadString(built.Payload, "request_set_id")
	sessionID := qoderPayloadString(built.Payload, "session_id")
	if requestID == "" {
		requestID = qoderPayloadString(built.Payload, "requestId")
	}
	if sessionID == "" {
		sessionID = requestID
	}
	meta, _ := body["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta["context"] = map[string]any{
		"request_id":     requestID,
		"request_set_id": requestSetID,
		"session_id":     sessionID,
		"client_type":    "5",
	}
	body["metadata"] = meta
	raw, err := json.Marshal(body)
	if err != nil {
		log.Warn("qoder", "model-server fallback marshal failed", "error", err.Error())
		return false, nil
	}
	endpoint := fmt.Sprintf("https://%s%s", host, qoderModelServerPath)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(raw)))
	if err != nil {
		log.Warn("qoder", "model-server fallback request invalid", "host", host, "error", err.Error())
		return false, nil
	}
	httpReq.Host = host
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Authorization", "Bearer "+creds.AuthToken)
	httpReq.Header.Set("X-Request-ID", requestID)
	httpReq.Header.Set("X-Session-ID", sessionID)
	httpReq.Header.Set("User-Agent", providers.QoderUserAgent())
	httpReq.Header.Set("Cosy-Version", providers.QoderCLIVersion())
	httpReq.Header.Set("Cosy-ClientType", "5")
	httpReq.Header.Set("Cosy-MachineOS", qoderMachineOS())
	httpReq.Header.Set("Cosy-MachineHostname", qoderMachineHostname())
	client := qoderModelServerClient(req, host, ip)
	resp, err := client.Do(httpReq)
	if err != nil {
		log.Warn("qoder", "model-server fallback failed", "host", host, "error", err.Error())
		return false, nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !isEventStreamResponse(resp.Header) {
		preview, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		log.Warn("qoder", "model-server fallback rejected", "host", host, "status", resp.StatusCode, "body", strings.TrimSpace(string(preview)))
		return false, nil
	}
	log.Info("qoder", "model-server fallback active", "host", host, "model", built.QoderKey)
	if req.IsStream {
		return true, execSSEStream(w, resp.Body, req)
	}
	return true, qoderNonStream(w, req, resp.Body)
}

func qoderMachineOS() string {
	if v := strings.TrimSpace(os.Getenv("QODER_MACHINE_OS")); v != "" {
		return v
	}
	// Current official CLI reports x86_64_linux / x86_64_windows; match the
	// gateway binary so Windows builds do not claim Linux.
	if runtime.GOOS == "windows" {
		return "x86_64_windows"
	}
	return "x86_64_linux"
}

func qoderMachineHostname() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "unknown"
}
