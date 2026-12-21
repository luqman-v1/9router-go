package executor

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"9router/proxy/internal/log"
	"9router/proxy/internal/proxy"
)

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
	do := qoderHTTPDoer(req.Client)
	creds, err := qoderPrepareCredential(ctx, creds, do, region)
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
	modelServerTried := false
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
		if !modelServerTried && strings.EqualFold(queueInfo.QueueType, "p4") {
			modelServerTried = true
			handled, err := qoderTryModelServerFallback(ctx, w, req, creds, built, region)
			if err != nil {
				return err
			}
			if handled {
				return nil
			}
		}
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
