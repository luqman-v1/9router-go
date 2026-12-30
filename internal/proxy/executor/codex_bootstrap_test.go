package executor

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/proxy"
)

// A startup overload arrives inside the HTTP 200 handshake (after
// response.created / response.in_progress). It must fail over to another
// account as a clean 503 before a single byte reaches the client stream —
// upstream decolua/9router 6677f5ab. On the old path the handshake frames were
// already committed when the error frame landed, so the client saw a broken
// stream instead of a retry.
func TestHandleCodexStream_StartupOverloadFailsOverBeforeCommit(t *testing.T) {
	raw := "event: response.created\ndata: " + `{"type":"response.created","response":{"id":"r1","status":"in_progress"}}` + "\n\n" +
		"event: response.in_progress\ndata: " + `{"type":"response.in_progress","response":{"id":"r1"}}` + "\n\n" +
		"event: error\ndata: " + `{"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"The inference service is overloaded"}}` + "\n\n"
	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: true}
	err := handleCodexStream(rec, req, strings.NewReader(raw))
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want a *proxy.UpstreamError the fallback loop can rotate on", err)
	}
	if ue.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 so the account loop treats it as a gateway fault", ue.StatusCode)
	}
	if !strings.Contains(string(ue.Body), "overloaded") {
		t.Errorf("upstream message lost, body = %s", ue.Body)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("client stream was committed before the refusal, body = %q", rec.Body.String())
	}
}

// The account-fallback overload shape (model at capacity) is the same failover.
func TestHandleCodexStream_ModelAtCapacityFailsOverBeforeCommit(t *testing.T) {
	raw := "data: " + `{"type":"response.created","response":{"id":"r1"}}` + "\n\n" +
		"data: " + `{"type":"response.failed","response":{"id":"r1","status":"failed","error":{"code":"model_at_capacity","message":"selected model is at capacity"}}}` + "\n\n"
	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: true}
	err := handleCodexStream(rec, req, strings.NewReader(raw))
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want 503 *proxy.UpstreamError", err)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("client stream was committed before the refusal, body = %q", rec.Body.String())
	}
}

// A non-overload failure inside the handshake window is not a failover signal:
// the stream is released and the error is forwarded in-band, as before.
func TestHandleCodexStream_NonOverloadErrorDuringHandshakeStaysInBand(t *testing.T) {
	raw := "data: " + `{"type":"response.created","response":{"id":"r1"}}` + "\n\n" +
		"data: " + `{"type":"error","error":{"type":"invalid_request_error","message":"bad schema"}}` + "\n\n"
	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: true}
	err := handleCodexStream(rec, req, strings.NewReader(raw))
	var ue *proxy.UpstreamError
	if errors.As(err, &ue) && ue.StatusCode == http.StatusServiceUnavailable {
		t.Fatalf("non-overload error was refused as 503: %v", err)
	}
}

// The handshake window is bounded: past maxCodexBootstrapEvents handshake
// frames the stream is released untouched instead of holding forever.
func TestHandleCodexStream_HandshakeWindowIsBounded(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < maxCodexBootstrapEvents+1; i++ {
		sb.WriteString("data: " + `{"type":"response.in_progress","response":{"id":"r1"}}` + "\n\n")
	}
	sb.WriteString("data: " + `{"type":"response.output_text.delta","delta":"hi"}` + "\n\n")
	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: true}
	if err := handleCodexStream(rec, req, strings.NewReader(sb.String())); err != nil {
		t.Fatalf("bounded stream returned %v", err)
	}
	if !strings.Contains(rec.Body.String(), "hi") {
		t.Errorf("output lost after the handshake bound, body = %q", rec.Body.String())
	}
}

// A healthy stream passes through the peek unchanged: handshake frames and
// output all reach the client, in order.
func TestHandleCodexStream_HealthyStreamSurvivesPeek(t *testing.T) {
	raw := "data: " + `{"type":"response.created","response":{"id":"r1"}}` + "\n\n" +
		"data: " + `{"type":"response.output_text.delta","delta":"hello"}` + "\n\n" +
		"data: " + `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}` + "\n\n"
	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: true}
	if err := handleCodexStream(rec, req, strings.NewReader(raw)); err != nil {
		t.Fatalf("healthy stream returned %v", err)
	}
	if !strings.Contains(rec.Body.String(), "hello") {
		t.Errorf("content lost, body = %q", rec.Body.String())
	}
}

// Codex holds a queued request open with ": keep-alive" comments, then a
// keepalive data event, then response.metadata, and only then reports the
// in-stream overload. The heartbeats carry no generated output: committing
// the stream on the keepalive frame let the overload reach the client as an
// empty 200 instead of rotating to the next account — wire order captured
// 2026-12-11, upstream decolua/9router 2ea6de0d.
func TestHandleCodexStream_QueuedKeepalivesBeforeOverloadFailOver(t *testing.T) {
	raw := "event: response.created\ndata: " + `{"type":"response.created","response":{"id":"r1","status":"in_progress"}}` + "\n\n" +
		"event: response.in_progress\ndata: " + `{"type":"response.in_progress","response":{"id":"r1"}}` + "\n\n" +
		strings.Repeat(": keep-alive\n\n", 5) +
		"event: keepalive\ndata: " + `{"type":"keepalive","sequence_number":2}` + "\n\n" +
		"event: response.metadata\ndata: " + `{"type":"response.metadata","response_id":"r1","metadata":{}}` + "\n\n" +
		"event: error\ndata: " + `{"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"The inference service is overloaded"}}` + "\n\n"
	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: true}
	err := handleCodexStream(rec, req, strings.NewReader(raw))
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want a 503 *proxy.UpstreamError the account loop can rotate on", err)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("client stream was committed on the queue heartbeats, body = %q", rec.Body.String())
	}
}

// Heartbeats must not spend the frame bound: a Codex queue comments about
// every 6s, so counting them released the stream after a ~79s wait, before
// the overload arrived — upstream decolua/9router 2ea6de0d. Unlabelled frames
// carry the event type in the payload, as the captured wire does.
func TestHandleCodexStream_LongQueueHeartbeatsDoNotExhaustFrameBound(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("data: " + `{"type":"response.created","response":{"id":"r1"}}` + "\n\n")
	sb.WriteString("data: " + `{"type":"response.in_progress","response":{"id":"r1"}}` + "\n\n")
	for i := 0; i < 25; i++ {
		sb.WriteString(": keep-alive\n\n")
		if i%5 == 4 {
			sb.WriteString("data: " + `{"type":"keepalive","sequence_number":3}` + "\n\n")
		}
	}
	sb.WriteString("data: " + `{"type":"response.metadata","response_id":"r1","metadata":{}}` + "\n\n")
	sb.WriteString("event: error\ndata: " + `{"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"The inference service is overloaded"}}` + "\n\n")
	rec := httptest.NewRecorder()
	req := &Request{IsStream: true, TranslateResp: true}
	err := handleCodexStream(rec, req, strings.NewReader(sb.String()))
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want a 503 *proxy.UpstreamError the account loop can rotate on", err)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("client stream was committed on the queue heartbeats, body = %q", rec.Body.String())
	}
}

// peekCodexBootstrap must replay exactly the bytes it consumed, including
// CRLF line endings split across reads.
func TestPeekCodexBootstrap_ReplayIsByteExact(t *testing.T) {
	raw := "event: response.created\r\ndata: " + `{"type":"response.created","response":{"id":"r1"}}` + "\r\n\r\n" +
		"data: " + `{"type":"response.output_text.delta","delta":"hi"}` + "\n\n"
	replay, err := peekCodexBootstrap(&oneByteReader{s: raw}, time.Now())
	if err != nil {
		t.Fatalf("peek returned %v", err)
	}
	got, err := io.ReadAll(replay)
	if err != nil {
		t.Fatalf("replay read: %v", err)
	}
	if string(got) != raw {
		t.Errorf("replay mismatch:\n got %q\nwant %q", got, raw)
	}
}

// Past the wait bound the held stream is released untouched, so an overload
// that arrives after a 4-minute queue is forwarded in-band instead of held
// forever — decolua/9router 2ea6de0d.
func TestPeekCodexBootstrap_TimeBoundReleasesHeldStream(t *testing.T) {
	raw := "data: " + `{"type":"response.created","response":{"id":"r1"}}` + "\n\n" +
		strings.Repeat(": keep-alive\n\ndata: "+`{"type":"keepalive","sequence_number":2}`+"\n\n", 3) +
		"event: error\ndata: " + `{"type":"error","error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"The inference service is overloaded"}}` + "\n\n"
	// Drive the bound without sleeping through it: the hold began long ago.
	replay, err := peekCodexBootstrap(strings.NewReader(raw), time.Now().Add(-maxCodexBootstrapWait-time.Minute))
	if err != nil {
		t.Fatalf("peek returned %v, want the stream released untouched", err)
	}
	got, err := io.ReadAll(replay)
	if err != nil {
		t.Fatalf("replay read: %v", err)
	}
	if string(got) != raw {
		t.Errorf("replay mismatch:\n got %q\nwant %q", got, raw)
	}
}

type oneByteReader struct {
	s string
	i int
}

func (r *oneByteReader) Read(p []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	p[0] = r.s[r.i]
	r.i++
	return 1, nil
}
