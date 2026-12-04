package executor

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
)

const qoderRSAPublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`

func parseQoderPublicKey() (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(qoderRSAPublicKeyPEM))
	if block == nil {
		return nil, fmt.Errorf("invalid PEM block")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("not RSA public key")
	}
	return rsaPub, nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padding := blockSize - (len(data) % blockSize)
	padText := bytes.Repeat([]byte{byte(padding)}, padding)
	return append(data, padText...)
}

func aesEncryptCBCBase64(plaintext []byte, key []byte) (string, error) {
	if len(key) != 16 {
		return "", fmt.Errorf("aes key must be 16 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	mode := cipher.NewCBCEncrypter(block, key)
	mode.CryptBlocks(ciphertext, padded)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

func rsaEncryptBase64(data []byte) (string, error) {
	pub, err := parseQoderPublicKey()
	if err != nil {
		return "", err
	}
	enc, err := rsa.EncryptPKCS1v15(rand.Reader, pub, data)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}

func md5Hex(data []byte) string {
	h := md5.Sum(data)
	return hex.EncodeToString(h[:])
}

// qoderCosySigPath mirrors upstream shared/qoder/cosy.js computeSigPath: the
// request pathname with the leading "/algo" stripped.
func qoderCosySigPath(requestURL string) string {
	u, err := url.Parse(requestURL)
	if err != nil {
		return requestURL
	}
	pathname := u.Path
	if pathname == "" {
		pathname = requestURL
	}
	return strings.TrimPrefix(pathname, "/algo")
}

// QoderCosyCreds carries the identity a COSY signature is bound to. Mirrors
// upstream's `creds` argument (open-sse/shared/qoder/cosy.js buildCosyHeaders).
// UserID and MachineID come from the connection's providerSpecificData, not
// from the request: Qoder rejects a signature made with any other account.
type QoderCosyCreds struct {
	UserID    string
	AuthToken string
	Name      string
	Email     string
	MachineID string
}

// BuildQoderCosyHeaders signs a Qoder request for any COSY path (chat and the
// model list share the scheme). Exported for the dashboard key-validate probe.
func BuildQoderCosyHeaders(body []byte, requestURL string, creds QoderCosyCreds, signatureBody ...[]byte) (map[string]string, error) {
	return buildQoderCosyHeaders(body, requestURL, creds, signatureBody...)
}

func buildQoderCosyHeaders(body []byte, requestURL string, creds QoderCosyCreds, signatureBody ...[]byte) (map[string]string, error) {
	// Upstream throws on a missing user id or token rather than inventing one:
	// a signature over a made-up account is rejected with
	// 403 {"code":"105","message":"Login expired"}, which reads as an expired
	// login instead of the real problem (a connection that never stored its
	// userId). Failing here names it.
	if creds.UserID == "" {
		return nil, fmt.Errorf("qoder: COSY signing needs the account user id — re-authorize this connection")
	}
	if creds.AuthToken == "" {
		return nil, fmt.Errorf("qoder: COSY signing needs an auth token")
	}
	userID, token := creds.UserID, creds.AuthToken

	aesKeyStr := uuid.New().String()[:16]
	aesKey := []byte(aesKeyStr)

	userInfoJSON, err := json.Marshal(map[string]string{
		"uid":                  userID,
		"security_oauth_token": token,
		"name":                 creds.Name,
		"aid":                  "",
		"email":                creds.Email,
	})
	if err != nil {
		return nil, err
	}

	infoB64, err := aesEncryptCBCBase64(userInfoJSON, aesKey)
	if err != nil {
		return nil, err
	}

	cosyKeyB64, err := rsaEncryptBase64(aesKey)
	if err != nil {
		return nil, err
	}

	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	reqID := uuid.New().String()

	payloadJSON, _ := json.Marshal(map[string]string{
		"version":     "v1",
		"requestId":   reqID,
		"info":        infoB64,
		"cosyVersion": "1.0.0",
		"ideVersion":  "",
	})
	payloadB64 := base64.StdEncoding.EncodeToString(payloadJSON)

	signatureBytes := body
	if len(signatureBody) > 0 && len(signatureBody[0]) > 0 {
		signatureBytes = signatureBody[0]
	}
	sigPath := qoderCosySigPath(requestURL)
	sigInput := fmt.Sprintf("%s\n%s\n%s\n%s\n%s", payloadB64, cosyKeyB64, timestamp, string(signatureBytes), sigPath)
	sig := md5Hex([]byte(sigInput))

	// Upstream persists the machine UUID on the connection so every request
	// from one auth presents the same machine (cosy.js generateMachineId).
	// Connections that predate machine-id persistence (PAT connections) have
	// none stored: a random uuid per request makes each call look like a
	// brand-new device, and a new device rejoins the back of the model queue.
	// A stable derivation from the user id keeps the queue position instead.
	machineID := creds.MachineID
	if machineID == "" {
		machineID = QoderDeriveMachineID(creds.UserID)
	}
	bodyHash := md5Hex(body)
	bodyLength := fmt.Sprintf("%d", len(body))

	headers := map[string]string{
		"Authorization":          "Bearer COSY." + payloadB64 + "." + sig,
		"Cosy-Key":               cosyKeyB64,
		"Cosy-User":              userID,
		"Cosy-Date":              timestamp,
		"Cosy-Version":           "1.0.0",
		"Cosy-Machineid":         machineID,
		"Cosy-Machinetoken":      machineID,
		"Cosy-Machinetype":       "5",
		"Cosy-Machineos":         "x86_64_windows",
		"Cosy-Clienttype":        "5",
		"Cosy-Clientip":          "127.0.0.1",
		"Cosy-Bodyhash":          bodyHash,
		"Cosy-Bodylength":        bodyLength,
		"Cosy-Sigpath":           sigPath,
		"Cosy-Data-Policy":       "disagree",
		"Cosy-Organization-Id":   "",
		"Cosy-Organization-Tags": "",
		"Login-Version":          "v2",
		"X-Request-Id":           reqID,
	}

	return headers, nil
}

// qoderCosyCreds reads the signing identity off the connection's
// providerSpecificData. Upstream does the same (qoderModels.js
// cosyCredsFromConnection), and the userId is not optional: it is the account
// the signature is verified against, so a connection without one cannot sign
// a usable request.
func qoderCosyCreds(psd map[string]any, token string) QoderCosyCreds {
	creds := QoderCosyCreds{AuthToken: token}
	if psd == nil {
		return creds
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := psd[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	creds.UserID = pick("userId", "user_id", "id")
	creds.MachineID = pick("machineId", "machine_id")
	creds.Name = pick("name", "displayName")
	creds.Email = pick("email")
	return creds
}

// qoderSilentTimeoutDefault bounds how long an attempt may go without its
// first SSE event. Qoder answers its queue signals on the first frame, so a
// call that sends headers (or nothing at all) and then holds the body open is
// parked, not slow: without this the pending first read waits forever and the
// 504 never reaches the caller. Port of upstream's QUEUE.silent watchdog
// (magpie-community/plugins packages/qoder 0.2.76, commit 9e507465e).
const qoderSilentTimeoutDefault = 120 * time.Second

// qoderSilentTimeout is the package-level seam tests shorten so a silent-call
// case does not have to wait two minutes.
var qoderSilentTimeout = qoderSilentTimeoutDefault

// ForwardQoder handles requests for Qoder using COSY signing. The chat
// endpoint comes from the provider's own registry config, so Qoder and
// Qoder CN each talk to their own gateway (upstream registry transport.baseUrl)
// without either provider being aliased onto the other.
//
// The client's OpenAI body is not forwarded. Qoder's agent_chat_generation
// routes to an `agent_router` node that has no flow for an OpenAI request and
// answers 400 "flow nodes found for router agent_router" on every model, so
// the body has to be rewritten into Qoder's own payload shape, WAF-encoded,
// and signed — in that order, because the COSY signature covers the encoded
// bytes.
func ForwardQoder(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	region := qoderRegionForEndpoint(qoderEndpoint(req))
	creds := qoderCosyCreds(req.ConnData, req.APIKey)
	if err := qoderRejectMissingIdentity(creds); err != nil {
		return err
	}

	do := qoderHTTPDoer(req.Client)
	creds, err := qoderResolveCredential(ctx, do, creds, region)
	if err != nil {
		return err
	}
	built, err := qoderBuildRequest(ctx, do, req, creds, region)
	if err != nil {
		return err
	}

	targetURL := qoderChatURL(qoderEndpoint(req), region, creds.AuthToken)

	// COSY signs the encoded body, so every attempt needs a fresh signature —
	// replaying one reuses its requestId and upstream answers 403/code 103.
	// The attempt context is the watchdog's cancel handle: it lets the silent
	// timer abort a call parked before its first event without touching the
	// parent request context.
	sendAttempt := func(attemptCtx context.Context) (*http.Response, error) {
		plain, err := json.Marshal(built.Payload)
		if err != nil {
			return nil, fmt.Errorf("ForwardQoder marshal payload: %w", err)
		}
		encoded := QoderEncodeBody(plain)
		headers, err := buildQoderCosyHeaders(encoded, targetURL, creds)
		if err != nil {
			return nil, fmt.Errorf("build Qoder COSY headers: %w", err)
		}
		qoderApplyChatHeaders(headers, built)
		resp, err := proxy.DoRequest(attemptCtx, req.Client, http.MethodPost, targetURL, headers, encoded)
		if err != nil {
			return nil, fmt.Errorf("ForwardQoder: %w", err)
		}
		return resp, nil
	}

	// While a model is out of capacity the inference endpoint answers
	// 10605/isQueued instead of a completion. qodercli does not treat that as
	// fatal and does not replay blindly: it polls the queue-status endpoint
	// (keyed by the request set id) and replays once that reports
	// isQueued:false, honouring the server's retryAfterSeconds. The poll is a
	// cheap GET that does not consume a queue slot.
	maxQueueWait := qoderQueueMaxWaitMs()
	queueWaitStart := time.Now()
	statusPollsEnabled := true
	readyReplayUsed := false
	queuedSeen := false
	defer func() {
		if queuedSeen {
			qoderQueueFinish(context.Background(), req.Client, targetURL, creds,
				qoderPayloadString(built.Payload, "request_set_id"), built.QoderKey, queueWaitStart)
		}
	}()
	siteName := "Qoder"
	if region == QoderRegionCN {
		siteName = "Qoder CN"
	}
	for {
		resp, queueInfo, err := runQoderAttempt(ctx, w, req, sendAttempt, built, siteName)
		if err != nil {
			return err
		}
		if queueInfo == nil {
			// runQoderAttempt already streamed the completion to the client;
			// its deferred cancelAttempt released the attempt context when the
			// stream ended.
			return nil
		}

		// Queued: the model is briefly out of capacity, so hold the request
		// open and replay rather than failing it as a billing block.
		//
		// Closing without draining is deliberate. Qoder answers a queued model
		// with an SSE stream it holds open for the whole queue window, so
		// draining it here blocks for retryAfterSeconds before the retry logic
		// ever runs — measured at 44s of a 45s probe budget. The refusal is
		// already parsed, and Close releases the connection; the body is not
		// read to completion because it is not reused.
		_ = resp.Body.Close()

		queuedSeen = queuedSeen || queueInfo != nil
		log.Warn("qoder", "queue wait", "status", qoderQueueSays(queueInfo))

		waited := time.Since(queueWaitStart)
		if waited >= time.Duration(maxQueueWait)*time.Millisecond {
			return qoderQueuedTimeout(built.QoderKey, queueInfo, waited)
		}

		delayMs := computeQoderQueueDelayMs(queueInfo, false)
		if statusPollsEnabled {
			polled, ok := qoderFetchQueueStatus(ctx, req.Client, targetURL, creds, qoderQueueStatusQuery{
				ModelKey:     orDefault(queueInfo.ModelKey, built.QoderKey),
				QueueType:    queueInfo.QueueType,
				RequestSetID: qoderPayloadString(built.Payload, "request_set_id"),
				RequestID:    qoderPayloadString(built.Payload, "request_id"),
				SessionID:    qoderPayloadString(built.Payload, "session_id"),
			})
			if ok {
				log.Warn("qoder", "queue status", "status", qoderQueueSays(polled))
			}
			if !ok {
				// No usable status endpoint — keep the timed-replay behaviour.
				statusPollsEnabled = false
			} else if qoderQueueReady(polled) {
				// The status endpoint has been observed saying ready while the
				// inference call is still refused. Replay once on its word; if
				// that is refused too, stop trusting it.
				if readyReplayUsed {
					statusPollsEnabled = false
				} else {
					readyReplayUsed = true
					delayMs = 0
				}
			} else {
				delayMs = computeQoderQueueDelayMs(&qoderQueueInfo{
					RetryAfterSec: polled.RetryAfterSec,
					WaitTime:      polled.WaitTime,
				}, true)
			}
		}

		if delayMs > 0 {
			// Sleep only when the queue can plausibly clear inside what the
			// caller has left. Qoder's window is 30s and a dashboard probe
			// allows 45s, so the first refusal already decides the outcome:
			// sleeping into a deadline the request cannot survive turns a
			// 1s answer into a 45s one and reports it as a timeout.
			if !qoderQueueFitsBudget(ctx, delayMs, time.Since(queueWaitStart), maxQueueWait) {
				return qoderQueuedTimeout(built.QoderKey, queueInfo, time.Since(queueWaitStart))
			}
			if sleepErr := qoderSleep(ctx, delayMs); sleepErr != nil {
				// The caller gave up while the model was still queued. Its
				// deadline is not the model's fault and says nothing about
				// why the request stopped, so answer with the queue state
				// instead of a bare "context canceled" that reads like a
				// client hangup.
				return qoderQueuedTimeout(built.QoderKey, queueInfo, time.Since(queueWaitStart))
			}
		}
	}
}

// runQoderAttempt performs one signed attempt: send, first-frame peek, and —
// when the frame is not a queue signal — the stream hand-back. The attempt
// context is cancelled by a defer, so it stays alive for the whole progressive
// stream (execSSEStream / qoderNonStream run to completion before this
// function returns) and is released at the end of a queued iteration before
// the next attempt begins.
func runQoderAttempt(
	ctx context.Context,
	w http.ResponseWriter,
	req *Request,
	sendAttempt func(context.Context) (*http.Response, error),
	built qoderBuiltChat,
	siteName string,
) (*http.Response, *qoderQueueInfo, error) {
	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()

	var silentTimedOut atomic.Bool
	// respPtr is shared with the watchdog goroutine; atomic so the timer can
	// close the body without a mutex held across the first-frame read.
	var respPtr atomic.Pointer[http.Response]
	// The watchdog covers the whole first-event window: a call that hangs on
	// headers and one that sends headers then holds the body open both look
	// the same from here, so the timer is armed before the attempt is sent.
	// It is stopped the moment the first frame is read, so a normal long
	// stream after its first event is never killed.
	timer := time.AfterFunc(qoderSilentTimeout, func() {
		silentTimedOut.Store(true)
		if r := respPtr.Load(); r != nil && r.Body != nil {
			_ = r.Body.Close()
		}
		cancelAttempt()
	})

	resp, sendErr := sendAttempt(attemptCtx)
	if sendErr == nil && resp != nil {
		respPtr.Store(resp)
		if silentTimedOut.Load() && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}

	var peek qoderPeekResult
	var peekErr error
	if sendErr == nil && !silentTimedOut.Load() {
		peek, peekErr = qoderPeekFirstFrame(resp.Body)
	}
	timer.Stop()

	if silentTimedOut.Load() && ctx.Err() == nil {
		return nil, nil, &proxy.UpstreamError{
			StatusCode: http.StatusGatewayTimeout,
			Body: qoderErrorBody(fmt.Sprintf("%s sent nothing for %ds after the request (no first event); the call was dropped",
				siteName, int(math.Round(qoderSilentTimeout.Seconds()))), http.StatusGatewayTimeout),
		}
	}
	if sendErr != nil {
		return nil, nil, sendErr
	}

	if peekErr == nil && peek.parsed && peek.envelope.StatusCodeValue != 200 {
		queueInfo := qoderQueueInfoFromEnvelope(peek.envelope.Body)
		if queueInfo == nil {
			// A first-frame refusal that is not a queue signal is the upstream
			// error itself — a billing block or a hard failure, carrying no
			// completion bytes. Raise it as that HTTP status instead of
			// relaying the marker inside a 200 stream: the in-band shape read
			// as success, so a dfmodel out of credits never reached the
			// failover loop and the client saw the raw marker. Upstream
			// wrapQoderSSE answers the same envelope with a JSON error
			// Response and cancels the reader.
			_ = resp.Body.Close()
			return nil, nil, qoderFirstFrameError(peek.envelope)
		}
		return resp, queueInfo, nil
	}

	// Not a queue signal: a mid-stream error is marked by the coalescer and a
	// clean stream just continues. The peek consumed the head, so hand the
	// already-read bytes back instead of re-sending — one upstream call per
	// attempt. The body is closed when the stream ends.
	defer func() { _ = resp.Body.Close() }()
	rewoundR, rewoundW := io.Pipe()
	go func() {
		source := io.MultiReader(bytes.NewReader(peek.consumed), peek.reader)
		if peekErr != nil {
			_ = rewoundW.CloseWithError(peekErr)
			return
		}
		_ = rewoundW.CloseWithError(qoderSSERewrite(source, rewoundW, built.QoderKey))
	}()
	if req.IsStream {
		return nil, nil, execSSEStream(w, rewoundR, req)
	}
	return nil, nil, qoderNonStream(w, req, rewoundR)
}

// qoderPayloadString reads a string field off the chat payload.
func qoderPayloadString(payload map[string]any, key string) string {
	s, _ := payload[key].(string)
	return s
}

// qoderSleep waits ms, aborting early when the client hangs up so a long
// queue wait does not outlive the request.
func qoderSleep(ctx context.Context, ms int) error {
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// qoderEndpoint is the request's configured chat endpoint, falling back to the
// intl default when no provider config reached the executor.
func qoderEndpoint(req *Request) string {
	if req != nil && req.Config != nil && strings.TrimSpace(req.Config.BaseURL) != "" {
		return strings.TrimSpace(req.Config.BaseURL)
	}
	return ""
}

// qoderRegionForEndpoint derives the deployment from the endpoint host.
//
// The executor is registered for both qoder and qoder-cn, and the two must
// never be routed to each other's host (AGENTS.md section 3.A). The host is
// what actually decides: qoder-cn's gateway is gateway.qoder.com.cn, and a
// connection-level baseUrl override names its own host too. An override on
// either host is treated as a local test target and stays intl, which is
// harmless — only the endpoint and the model list host follow from it.
func qoderRegionForEndpoint(endpoint string) QoderRegion {
	if strings.Contains(endpoint, "qoder.com.cn") {
		return QoderRegionCN
	}
	return QoderRegionIntl
}

// qoderChatURL is the COSY-signed inference endpoint plus the Encode flag the
// server needs in order to decode the body we just obfuscated.
func qoderChatURL(endpoint string, region QoderRegion, token string) string {
	if endpoint == "" {
		endpoint = "https://" + qoderInferenceHost(region, token) + "/algo" + QoderChatSigPath
	}
	return endpoint + "?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
}

// qoderInferenceHost picks the chat host for a token kind. Job tokens (jt-…)
// are rejected by api3 with "Login expired" 403; the official qodercli serves
// them from api2. Qoder CN has no such split — one gateway serves every kind.
func qoderInferenceHost(region QoderRegion, token string) string {
	if region == QoderRegionCN {
		return "gateway.qoder.com.cn"
	}
	if strings.HasPrefix(token, qoderJobTokenPrefix) {
		return "api2.qoder.sh"
	}
	return "api3.qoder.sh"
}

// qoderRejectMissingIdentity names the two credential problems that used to
// surface as an opaque signing failure inside buildQoderCosyHeaders, and which
// upstream answers with a clean 401 so the dashboard nudges a re-auth instead
// of bubbling a 500.
func qoderRejectMissingIdentity(creds QoderCosyCreds) error {
	if creds.UserID == "" {
		return &proxy.UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Body:       qoderErrorBody("qoder credential is missing userId; reconnect the account", http.StatusUnauthorized),
		}
	}
	if creds.AuthToken == "" {
		return &proxy.UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Body:       qoderErrorBody("qoder credential is missing accessToken; reconnect the account", http.StatusUnauthorized),
		}
	}
	return nil
}

// qoderResolveCredential trades a Personal Access Token for a short-lived job
// token. A PAT cannot sign COSY requests, so chat must exchange it before
// either the model list or the POST will work. Device (dt-…) and job (jt-…)
// tokens pass through unchanged.
func qoderResolveCredential(ctx context.Context, do QoderDoer, creds QoderCosyCreds, region QoderRegion) (QoderCosyCreds, error) {
	if !IsQoderPAT(creds.AuthToken) {
		return creds, nil
	}
	endpoints := QoderEndpointsFor(qoderProviderIDForRegion(region))
	token, err := ExchangeQoderJobToken(ctx, do, endpoints.JobTokenExchangeURL, creds.AuthToken)
	if err != nil {
		return creds, &proxy.UpstreamError{
			StatusCode: http.StatusUnauthorized,
			Body:       qoderErrorBody(fmt.Sprintf("qoder PAT exchange failed: %v", err), http.StatusUnauthorized),
		}
	}
	creds.AuthToken = token
	if creds.UserID == "" {
		creds.UserID = FetchQoderUserID(ctx, do, endpoints.UserInfoURL, token)
	}
	return creds, nil
}

// qoderHTTPDoer is the transport chat uses: the connection's proxy-bound
// client, through the shared retry/proxy-pool path.
func qoderHTTPDoer(client *http.Client) QoderDoer {
	if client == nil {
		client = http.DefaultClient
	}
	return func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		ctx, cancel := context.WithTimeout(ctx, qoderCatalogTimeout)
		defer cancel()
		resp, err := proxy.DoRequest(ctx, client, method, rawURL, headers, body)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		out, readErr := io.ReadAll(io.LimitReader(resp.Body, qoderMaxCatalogBytes))
		if readErr != nil {
			return resp.StatusCode, nil, readErr
		}
		return resp.StatusCode, out, nil
	}
}

// qoderBuildRequest resolves model_config and maps the client's OpenAI body
// onto Qoder's payload. Splitting the model key out first keeps the error
// message naming the model when the catalogue cannot answer.
func qoderBuildRequest(ctx context.Context, do QoderDoer, req *Request, creds QoderCosyCreds, region QoderRegion) (qoderBuiltChat, error) {
	modelKey, err := qoderRequestModelKey(req.Body)
	if err != nil {
		return qoderBuiltChat{}, err
	}
	modelConfig, err := qoderModelConfig(ctx, do, creds, region, modelKey)
	if err != nil {
		return qoderBuiltChat{}, err
	}
	return buildQoderChatRequestWithAttachments(ctx, req.Body, modelConfig, creds, time.Now().UnixMilli(), region, req.Client, nil)
}

// qoderRequestModelKey reads the wire model id and reduces it to the key Qoder
// knows the model by.
func qoderRequestModelKey(body []byte) (string, error) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		return "", fmt.Errorf("qoder: parse request body: %w", err)
	}
	model, _ := request["model"].(string)
	if key := qoderModelKey(model); key != "" {
		return key, nil
	}
	return "", fmt.Errorf("qoder: request carries no model")
}

// qoderApplyChatHeaders adds the non-COSY headers Qoder expects. Accept
// matters because the endpoint only ever streams; identity encoding matters
// because gzip makes the CDN re-validate the signature.
func qoderApplyChatHeaders(headers map[string]string, built qoderBuiltChat) {
	headers["Content-Type"] = "application/json"
	headers["Accept"] = "text/event-stream"
	headers["Cache-Control"] = "no-cache"
	headers["User-Agent"] = "qodercli/1.0.0"
	headers["X-Model-Key"] = built.QoderKey
	headers["X-Model-Source"] = qoderModelSource(built)
	headers["Accept-Encoding"] = "identity"
}

// qoderModelSource is the catalogue entry's `source`, defaulting to "system"
// the way the IDE does when the account published none.
func qoderModelSource(built qoderBuiltChat) string {
	if source, ok := built.ModelConfig["source"].(string); ok && source != "" {
		return source
	}
	return "system"
}

// maxQoderSSEBytes caps the buffered read. Qoder answers from an SSE endpoint
// whatever `stream` says, so a non-streaming request still has to hold the
// stream in memory; the cap keeps a slow or endless upstream from growing the
// heap without bound, matching the codex non-streaming path.
const maxQoderSSEBytes = 10 << 20

// qoderNonStream answers a `stream:false` request. jsonResponse already folds
// an event stream into one chat.completion; the step before it exists because
// Qoder reports failures *inside* that stream, and folding alone would turn a
// real upstream error into a successful empty completion (issue #41).
func qoderNonStream(w http.ResponseWriter, req *Request, upstream io.Reader) error {
	body, err := io.ReadAll(io.LimitReader(upstream, maxQoderSSEBytes))
	if err != nil {
		return fmt.Errorf("ForwardQoder read response: %w", err)
	}
	// The envelope is already unwrapped by this point, so a failure now
	// arrives as an error chunk the rewriter marked.
	if err := qoderRewoundStreamError(body); err != nil {
		return err
	}
	return jsonResponse(req.Ctx, w, bytes.NewReader(body), req.TranslateResp, req.ResponseBuf)
}

// qoderRewoundStreamError surfaces a failure Qoder reported inside its
// always-SSE response.
//
// A non-200 envelope becomes an error chunk carrying `qoder_error`, and the
// envelope is gone by the time this sees the stream — so the unwrapped chunk
// is what has to be recognized. Folding it as a completion would hand the
// client a 200 with the error text as the answer (issue #41).
func qoderRewoundStreamError(body []byte) error {
	for _, frame := range sseDataFrames(body) {
		var chunk map[string]any
		if err := json.Unmarshal(frame, &chunk); err != nil {
			continue
		}
		// A billing/quota refusal is emitted as a plain `error` envelope with
		// its own status (403). Without this branch it reached the caller as a
		// 200 body carrying an error, which EmptyUpstreamError turned into a
		// 502 — a gateway fault rather than the quota refusal upstream meant,
		// so chatCore could not read it as insufficient_quota and fall back.
		if billing, ok := chunk["error"].(map[string]any); ok {
			message, _ := billing["message"].(string)
			status := int(qoderNumber(billing["status"]))
			if status == 0 {
				status = http.StatusForbidden
			}
			if message == "" {
				message = "qoder billing block"
			}
			return &proxy.UpstreamError{StatusCode: status, Body: qoderErrorBody(message, status)}
		}
		marker, ok := chunk["qoder_error"].(map[string]any)
		if !ok {
			continue
		}
		status := int(qoderNumber(marker["status"]))
		message, _ := marker["message"].(string)
		if message == "" {
			message = "qoder upstream error"
		}
		return &proxy.UpstreamError{
			StatusCode: status,
			Body:       qoderErrorBody(message, status),
		}
	}
	return nil
}

// qoderFirstFrameError raises a refusal Qoder put on the very first SSE frame
// as the HTTP error it already is: 403 for a billing block (chatCore reads it
// as insufficient_quota), the envelope's own status when it is a 4xx/5xx, and
// 502 for anything else — the mapping upstream wrapQoderSSE uses. A refusal on
// the first frame carries no completion bytes, so there is nothing to stream.
func qoderFirstFrameError(envelope qoderEnvelope) error {
	inner := qoderEnvelopeBody(envelope.Body)
	if qoderIsBillingBlock(inner) {
		return &proxy.UpstreamError{
			StatusCode: http.StatusForbidden,
			Body:       qoderErrorBody(inner, http.StatusForbidden),
		}
	}
	status := envelope.StatusCodeValue
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	return &proxy.UpstreamError{
		StatusCode: status,
		Body:       qoderErrorBody(orDefault(inner, fmt.Sprintf("upstream status %d", status)), status),
	}
}

// qoderErrorBody wraps an upstream message in the OpenAI error envelope the
// gateway already speaks, so the client reads it instead of SSE text.
func qoderErrorBody(message string, status int) []byte {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    status,
		},
	})
	return body
}

// qoderQueuedTimeout reports a model that is still capacity-throttled. 503 is
// the retryable status: 10605/RESOURCE_LIMIT is a transient queue signal, not
// a quota block, so callers may replay it. The "still queued" wording is
// load-bearing — isModelQuotaText matches it, so the timeout locks the model
// alone and never the connection. The message also names the queue so an
// operator reading the dashboard sees "throttled upstream" rather than a
// transport failure.
func qoderQueuedTimeout(modelKey string, info *qoderQueueInfo, waited time.Duration) error {
	queueType := "?"
	if info != nil {
		queueType = orDefault(info.QueueType, "?")
		log.Warn("qoder", "queue timeout", "status", qoderQueueSays(info))
	}
	return &proxy.UpstreamError{
		StatusCode: http.StatusServiceUnavailable,
		Body: qoderErrorBody(fmt.Sprintf(
			"qoder model %q is still queued after %ds (queueType=%s); retry shortly",
			modelKey, int(waited.Seconds()), queueType,
		), http.StatusServiceUnavailable),
	}
}

// qoderQueueAttemptReserve is the time kept back from a caller's deadline so
// the request that follows a queue window can still complete and, if it is
// refused again, answer. Without it a window that "fits" exactly consumes the
// whole budget and the caller learns nothing it did not already know.
const qoderQueueAttemptReserve = 2 * time.Second

// qoderQueueFitsBudget reports whether one more queue window leaves room to
// act on the result, inside both the executor's budget and the caller's
// deadline.
//
// Waiting when it cannot is what made a throttled model feel broken: Qoder
// answers 10605 with retryAfterSeconds=30, the dashboard probe allows 45s, and
// the gateway slept through window after window until the deadline expired —
// so a click took 45s to learn what the first response already said. Refusing
// here keeps the 503 and its queue reason but returns it in the time the
// refusal took.
func qoderQueueFitsBudget(ctx context.Context, delayMs int, waited time.Duration, maxWaitMs int) bool {
	delay := time.Duration(delayMs) * time.Millisecond
	if waited+delay+qoderQueueAttemptReserve > time.Duration(maxWaitMs)*time.Millisecond {
		return false
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return true
	}
	return time.Now().Add(delay + qoderQueueAttemptReserve).Before(deadline)
}
