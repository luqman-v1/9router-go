package executor

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/proxy"
)

func qoderEnvelopeFirstFrame(payload []byte) (qoderEnvelope, bool) {
	var envelope qoderEnvelope
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return envelope, false
	}
	return envelope, true
}

// qoderQueueInfoFromEnvelope extracts the queue signal from an envelope body
// (a JSON string inside the envelope's body field).
func qoderQueueInfoFromEnvelope(body jsontext.Value) *qoderQueueInfo {
	inner := qoderEnvelopeBody(body)
	if inner == "" {
		return nil
	}
	return ParseQoderQueueInfo(inner)
}

// qoderPeekResult is the first frame of an inference response, read without
// consuming the stream: a queued model announces itself there, and reading to
// completion would lose the ability to hand the same response back when it
// turns out to be a normal completion.
type qoderPeekResult struct {
	envelope qoderEnvelope
	parsed   bool
	consumed []byte // every byte read so far, for the hand-back
	reader   io.Reader
}

// qoderPeekFirstFrame reads upstream until the first complete SSE data frame
// and parses it as a Qoder envelope. The returned reader continues from where
// the peek stopped (buffered bytes included), so the caller can replay the
// consumed head plus the remainder as one intact stream.
func qoderPeekFirstFrame(r io.Reader) (qoderPeekResult, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	out := qoderPeekResult{reader: br}
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			out.consumed = append(out.consumed, line...)
			trimmed := strings.TrimSpace(string(line))
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload != "" && payload != "[DONE]" {
					if envelope, ok := qoderEnvelopeFirstFrame([]byte(payload)); ok {
						out.envelope = envelope
						out.parsed = true
					}
					return out, nil
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return out, nil
			}
			return out, fmt.Errorf("qoder stream peek: %w", err)
		}
	}
}

// qoderQueueStatusQuery carries the correlation ids the status poll needs;
// qodercli correlates the poll with the original inference request.
type qoderQueueStatusQuery struct {
	ModelKey     string
	QueueType    string
	RequestSetID string
	RequestID    string
	SessionID    string
}

// qoderFetchQueueStatus polls the model-queue status endpoint. The bool is
// false when the endpoint is missing, erroring, or answering an unknown
// shape, which the caller treats as "fall back to timed replays".
func qoderFetchQueueStatus(ctx context.Context, client *http.Client, chatTargetURL string, creds QoderCosyCreds, q qoderQueueStatusQuery) (*qoderQueueStatus, bool) {
	base, err := url.Parse(chatTargetURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, false
	}
	statusURL := qoderQueueStatusURL(base.Scheme+"://"+base.Host, q.RequestSetID, q.ModelKey, q.QueueType)

	headers, err := buildQoderCosyHeaders(nil, statusURL, creds)
	if err != nil {
		return nil, false
	}
	headers["Accept"] = "application/json"
	// gzip triggers signature validation on Qoder's CDN; force identity.
	headers["Accept-Encoding"] = "identity"
	headers["X-Request-ID"] = q.RequestID
	headers["X-Session-ID"] = q.SessionID

	pollCtx, cancel := context.WithTimeout(ctx, qoderCatalogTimeout)
	defer cancel()
	resp, err := proxy.DoRequest(pollCtx, client, http.MethodGet, statusURL, headers, nil)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, qoderMaxCatalogBytes))
	if err != nil {
		return nil, false
	}
	info := parseQoderQueueStatus(string(body))
	if info == nil {
		return nil, false
	}
	return info, true
}

// qoderQueueFinish releases a held queue lease, best-effort. Port of upstream's
// queueFinish: POST /algo/api/v2/service/ask/finish?Encode=1, signed, body
// {payload, encodeVersion:"1"}, payload a JSON string carrying model_key,
// request_set_id, user_id, time_consumed (ms since began).
func qoderQueueFinish(ctx context.Context, client *http.Client, chatTargetURL string, creds QoderCosyCreds, requestSetID, modelKey string, began time.Time) {
	if creds.UserID == "" {
		return
	}
	base, err := url.Parse(chatTargetURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return
	}
	finishURL := base.Scheme + "://" + base.Host + "/algo/api/v2/service/ask/finish?Encode=1"

	inner, err := json.Marshal(map[string]any{
		"model_key":      modelKey,
		"request_set_id": requestSetID,
		"user_id":        creds.UserID,
		"time_consumed":  time.Since(began).Milliseconds(),
	})
	if err != nil {
		return
	}
	outer, err := json.Marshal(map[string]any{
		"payload":       string(inner),
		"encodeVersion": "1",
	})
	if err != nil {
		return
	}
	encoded := QoderEncodeBody(outer)

	headers, err := buildQoderCosyHeaders(encoded, finishURL, creds)
	if err != nil {
		return
	}
	headers["Accept"] = "application/json"
	headers["Accept-Encoding"] = "identity"
	headers["Content-Type"] = "application/json"

	finishCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	resp, err := proxy.DoRequest(finishCtx, client, http.MethodPost, finishURL, headers, encoded)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
}

// qoderQueueReady reports whether a polled queue status means the model is
// actually ready to serve. isQueued:false with serviceAvailable:false must NOT
// be treated as ready — Qoder would just re-queue the request.
func qoderQueueReady(st *qoderQueueStatus) bool {
	if st == nil || st.IsQueued == nil || *st.IsQueued {
		return false
	}
	if st.ServiceAvailable != nil && !*st.ServiceAvailable {
		return false
	}
	return true
}

// qoderQueueSays renders a queue status/info as a diagnostic string, matching
// upstream's queueSays (QUEUE_FIELDS). Used in logs and error messages.
func qoderQueueSays(st any) string {
	var obj map[string]any
	switch v := st.(type) {
	case *qoderQueueStatus:
		if v == nil {
			return "nothing of the queue"
		}
		obj = map[string]any{
			"isQueued":          qoderQueueBool(v.IsQueued),
			"serviceAvailable":  qoderQueueBool(v.ServiceAvailable),
			"queueType":         v.QueueType,
			"queueCount":        qoderQueueNumber(v.QueueCount),
			"retryAfterSeconds": qoderQueueNumber(v.RetryAfterSec),
			"waitTime":          qoderQueueNumber(v.WaitTime),
			"modelKey":          v.ModelKey,
		}
	case *qoderQueueInfo:
		if v == nil {
			return "nothing of the queue"
		}
		obj = map[string]any{
			"isQueued":          qoderQueueBool(v.IsQueued),
			"serviceAvailable":  qoderQueueBool(v.ServiceAvailable),
			"queueType":         v.QueueType,
			"queueCount":        qoderQueueNumber(v.QueueCount),
			"retryAfterSeconds": qoderQueueNumber(v.RetryAfterSec),
			"waitTime":          qoderQueueNumber(v.WaitTime),
			"subCode":           v.SubCode,
			"modelKey":          v.ModelKey,
		}
	case map[string]any:
		obj = v
	default:
		return "nothing of the queue"
	}
	fields := []string{"isQueued", "serviceAvailable", "queueType", "queueCount", "retryAfterSeconds", "waitTime", "subCode", "modelKey"}
	var parts []string
	for _, k := range fields {
		val, ok := obj[k]
		if !ok || val == nil {
			continue
		}
		s := fmt.Sprintf("%v", val)
		if s == "" {
			continue
		}
		parts = append(parts, k+" "+s)
	}
	if len(parts) == 0 {
		return "nothing of the queue"
	}
	return strings.Join(parts, ", ")
}

// qoderQueueBool renders a *bool as a printable string (or "" when nil),
// so qoderQueueSays never formats a pointer address.
func qoderQueueBool(p *bool) string {
	if p == nil {
		return ""
	}
	return strconv.FormatBool(*p)
}

// qoderQueueNumber renders a *float64 as a printable string (or "" when nil),
// so qoderQueueSays never formats a pointer address.
func qoderQueueNumber(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', -1, 64)
}
