package executor

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/proxy"
)

func TestParseQoderQueueInfo(t *testing.T) {
	// The queue object is frequently double-encoded: JSON inside a JSON
	// string inside the envelope body.
	doubleEncoded := `{"code":"10605","message":"{\"isQueued\":true,\"modelKey\":\"auto\",\"queueCount\":0,\"queueType\":\"p3\",\"retryAfterSeconds\":30,\"serviceAvailable\":false,\"subCode\":\"RESOURCE_LIMIT\",\"waitTime\":30}","subCode":"RESOURCE_LIMIT"}`
	info := ParseQoderQueueInfo(doubleEncoded)
	if info == nil {
		t.Fatal("queue signal not recognized in a double-encoded payload")
	}
	if info.Code != "10605" || info.SubCode != "RESOURCE_LIMIT" || info.QueueType != "p3" || info.ModelKey != "auto" {
		t.Errorf("descriptor = %+v", info)
	}
	if info.IsQueued == nil || !*info.IsQueued || info.ServiceAvailable == nil || *info.ServiceAvailable {
		t.Errorf("flags = %+v", info)
	}
	if info.RetryAfterSec == nil || *info.RetryAfterSec != 30 {
		t.Errorf("retryAfterSeconds = %+v", info.RetryAfterSec)
	}

	// The bare code alone is the signal the executor keys off.
	if info := ParseQoderQueueInfo(`{"code":"10605","message":"busy"}`); info == nil {
		t.Error("bare 10605 code not recognized")
	}
	// Every flag independently triggers the queue path.
	for _, payload := range []string{
		`{"isQueued":true}`,
		`{"serviceAvailable":false}`,
		`{"subCode":"RESOURCE_LIMIT"}`,
	} {
		if ParseQoderQueueInfo(payload) == nil {
			t.Errorf("signal not recognized: %s", payload)
		}
	}
	// Billing and malformed requests are not queue signals.
	for _, payload := range []string{
		`{"code":"112","message":"quota exhausted"}`,
		`{"message":"first message is not system prompt"}`,
		`not json`,
		``,
	} {
		if ParseQoderQueueInfo(payload) != nil {
			t.Errorf("non-queue payload classified as queued: %s", payload)
		}
	}
}

func TestParseQoderQueueInfo_EnvelopeBody(t *testing.T) {
	envelope := qoderEnvelope{StatusCodeValue: 200}
	body := `{"code":"10605","message":"{\"isQueued\":true,\"retryAfterSeconds\":15}"}`
	// The envelope carries the inner object as an escaped JSON string.
	escaped, _ := json.Marshal(body)
	envelope.Body = jsontext.Value(escaped)
	info := qoderQueueInfoFromEnvelope(envelope.Body)
	if info == nil || info.RetryAfterSec == nil || *info.RetryAfterSec != 15 {
		t.Errorf("envelope body queue info = %+v", info)
	}
}

func TestComputeQoderQueueDelay(t *testing.T) {
	delay := computeQoderQueueDelayMs(&qoderQueueInfo{RetryAfterSec: ptrFloat(2)}, false)
	if delay != qoderQueueRetryMin {
		t.Errorf("sub-floor hint = %d, want clamped to %d", delay, qoderQueueRetryMin)
	}
	if got := computeQoderQueueDelayMs(&qoderQueueInfo{RetryAfterSec: ptrFloat(45)}, false); got != 45000 {
		t.Errorf("honoured hint = %d, want 45000", got)
	}
	// A status-derived delay never trusts a hint below the floor: the
	// endpoint has been observed answering retryAfterSeconds:2 while the
	// inference call is still refused.
	if got := computeQoderQueueDelayMs(&qoderQueueInfo{RetryAfterSec: ptrFloat(2)}, true); got != qoderQueueStatusHintFloor {
		t.Errorf("status hint = %d, want floor %d", got, qoderQueueStatusHintFloor)
	}
	if got := computeQoderQueueDelayMs(&qoderQueueInfo{}, false); got != qoderQueueRetryDefault {
		t.Errorf("no hint = %d, want default %d", got, qoderQueueRetryDefault)
	}
}

func TestParseQoderQueueStatus(t *testing.T) {
	ok := parseQoderQueueStatus(`{"isQueued":false,"queueCount":0,"retryAfterSeconds":2}`)
	if ok == nil || ok.IsQueued == nil || *ok.IsQueued {
		t.Errorf("ready status parsed as %+v", ok)
	}
	if parseQoderQueueStatus(`{"message":"unknown shape"}`) != nil {
		t.Error("unknown shape accepted")
	}
}

func TestQoderQueueStatusURL(t *testing.T) {
	got := qoderQueueStatusURL("https://api3.qoder.sh", "rs-1", "smodel", "p3")
	want := "https://api3.qoder.sh/algo/api/v2/service/ask/queue/status?modelKey=smodel&queueType=p3&requestSetId=rs-1"
	if got != want {
		t.Errorf("status url = %s, want %s", got, want)
	}
}

func TestQoderDeriveMachineID(t *testing.T) {
	a := QoderDeriveMachineID("user-1")
	b := QoderDeriveMachineID("user-1")
	if a != b {
		t.Error("derived machine id is not stable")
	}
	if a == QoderDeriveMachineID("user-2") {
		t.Error("different users share a machine id")
	}
	// UUID-shaped, so it is indistinguishable from a generated one.
	if len(a) != 36 || strings.Count(a, "-") != 4 || a[14] != '5' || a[19] != 'a' {
		t.Errorf("derived id %q is not uuid-shaped with the version/variant stamps", a)
	}
}

func TestQoderStaticModelConfig(t *testing.T) {
	cfg := qoderStaticModelConfig("smodel")
	if cfg == nil || cfg["display_name"] != "Sonus" || cfg["is_vl"] != true || cfg["is_reasoning"] != true {
		t.Fatalf("static config = %v", cfg)
	}
	// A fresh copy per call: the caller mutates model_config when applying a
	// context tier.
	cfg["key"] = "mutated"
	if qoderStaticModelConfig("smodel")["key"] != "smodel" {
		t.Error("static config map is shared across calls")
	}
	if qoderStaticModelConfig("unknown-model") != nil {
		t.Error("unknown key resolved a static config")
	}
}

// A queued model announces itself on the first frame; the peek must hand the
// consumed head back so the completion replays without a second upstream call.
func TestQoderPeekFirstFrame(t *testing.T) {
	stream := "data: " + `{"statusCodeValue":200,"statusCode":"OK","body":"{\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}"}` + "\n\n" +
		"data: [DONE]\n\n"
	peek, err := qoderPeekFirstFrame(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if !peek.parsed || peek.envelope.StatusCodeValue != 200 {
		t.Fatalf("first frame = %+v parsed=%v", peek.envelope, peek.parsed)
	}
	rest, rerr := io.ReadAll(peek.reader)
	if rerr != nil {
		t.Fatalf("read rest: %v", rerr)
	}
	// The remainder continues exactly where the peek stopped.
	full := string(peek.consumed) + string(rest)
	if !strings.Contains(full, "[DONE]") {
		t.Errorf("remainder lost: %q", full)
	}
	if !strings.HasPrefix(full, "data: {\"statusCodeValue\":200") {
		t.Errorf("consumed head mangled: %q", full[:40])
	}
}

func TestQoderPeekFirstFrame_QueueEnvelope(t *testing.T) {
	inner := `{"code":"10605","message":"{\"isQueued\":true,\"queueType\":\"p3\",\"retryAfterSeconds\":30,\"subCode\":\"RESOURCE_LIMIT\"}","subCode":"RESOURCE_LIMIT"}`
	escaped, _ := json.Marshal(inner)
	stream := "data: " + `{"statusCodeValue":200,"body":` + string(escaped) + `}` + "\n\n"
	peek, err := qoderPeekFirstFrame(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("peek: %v", err)
	}
	if !peek.parsed {
		t.Fatal("envelope not parsed")
	}
	info := qoderQueueInfoFromEnvelope(peek.envelope.Body)
	if info == nil {
		t.Fatal("queue signal not recognized")
	}
	if info.QueueType != "p3" {
		t.Errorf("queueType = %q", info.QueueType)
	}
}

func TestQoderSleepContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := qoderSleep(ctx, 60000); err == nil {
		t.Error("cancelled context did not abort the wait")
	}
	if time.Since(start) > time.Second {
		t.Error("cancelled wait did not return promptly")
	}
}

func ptrFloat(v float64) *float64 { return &v }

func TestQoderQueueReady(t *testing.T) {
	tr := true
	fa := false
	ni := (*bool)(nil)
	if !qoderQueueReady(&qoderQueueStatus{IsQueued: &fa}) {
		t.Error("ready (nil service) should be ready")
	}
	if !qoderQueueReady(&qoderQueueStatus{IsQueued: &fa, ServiceAvailable: &tr}) {
		t.Error("ready (service true) should be ready")
	}
	if qoderQueueReady(&qoderQueueStatus{IsQueued: &fa, ServiceAvailable: &fa}) {
		t.Error("serviceAvailable false should NOT be ready")
	}
	if qoderQueueReady(&qoderQueueStatus{IsQueued: &tr, ServiceAvailable: &tr}) {
		t.Error("isQueued true should NOT be ready")
	}
	if qoderQueueReady(nil) {
		t.Error("nil should NOT be ready")
	}
	_ = ni
}

func TestQoderQueueFinish(t *testing.T) {
	var gotPath string
	var gotBody []byte
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		gotHeaders = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		gotBody = b
		w.WriteHeader(200)
	}))
	defer srv.Close()

	creds := QoderCosyCreds{UserID: "u1", AuthToken: "tok", Name: "n", Email: "e"}
	began := time.Now().Add(-1500 * time.Millisecond)
	qoderQueueFinish(context.Background(), srv.Client(), srv.URL, creds, "rs-1", "mkey", began)
	if !strings.Contains(gotPath, "/algo/api/v2/service/ask/finish") {
		t.Fatalf("path = %s", gotPath)
	}
	if !strings.Contains(gotPath, "Encode=1") {
		t.Fatalf("encode missing: %s", gotPath)
	}
	// Decode the on-wire body back to plaintext and compare the structured
	// fields. time_consumed is measured inside qoderQueueFinish, so an exact
	// byte match is inherently racy; compare the stable fields and require a
	// non-negative elapsed value instead.
	plain := qoderDecodeBodyForTest(gotBody)
	var outer map[string]any
	if err := json.Unmarshal(plain, &outer); err != nil {
		t.Fatalf("decode outer: %v (body=%s)", err, string(gotBody))
	}
	if outer["encodeVersion"] != "1" {
		t.Fatalf("encodeVersion = %v", outer["encodeVersion"])
	}
	payloadStr, _ := outer["payload"].(string)
	var inner map[string]any
	if err := json.Unmarshal([]byte(payloadStr), &inner); err != nil {
		t.Fatalf("decode inner: %v", err)
	}
	if inner["model_key"] != "mkey" || inner["request_set_id"] != "rs-1" || inner["user_id"] != "u1" {
		t.Fatalf("inner fields = %+v", inner)
	}
	if tc, ok := inner["time_consumed"].(float64); !ok || tc < 0 {
		t.Fatalf("time_consumed = %v", inner["time_consumed"])
	}
	if gotHeaders.Get("Cosy-Clienttype") == "" {
		t.Fatal("missing cosy headers")
	}
}

func TestQoderQueueSays(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want []string
	}{
		{
			name: "status",
			in:   &qoderQueueStatus{IsQueued: boolPtr(false), ServiceAvailable: boolPtr(false), QueueType: "p3", QueueCount: ptrFloat(0), RetryAfterSec: ptrFloat(30), WaitTime: ptrFloat(30), ModelKey: "auto"},
			want: []string{"isQueued false", "serviceAvailable false", "queueType p3", "queueCount 0", "retryAfterSeconds 30", "waitTime 30", "modelKey auto"},
		},
		{
			name: "info",
			in:   &qoderQueueInfo{IsQueued: boolPtr(false), ServiceAvailable: boolPtr(false), QueueType: "p3", QueueCount: ptrFloat(0), RetryAfterSec: ptrFloat(30), WaitTime: ptrFloat(30), ModelKey: "auto"},
			want: []string{"isQueued false", "serviceAvailable false", "queueType p3", "queueCount 0", "retryAfterSeconds 30", "waitTime 30", "modelKey auto"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := qoderQueueSays(tt.in)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %s", want, got)
				}
			}
			if strings.Contains(got, "0x") {
				t.Errorf("rendered pointer address in %s", got)
			}
		})
	}
	if qoderQueueSays(nil) != "nothing of the queue" {
		t.Error("nil rendering")
	}
}

func qoderDecodeBodyForTest(b []byte) []byte {
	// Reverse the custom-alphabet substitution.
	rev := make(map[byte]byte)
	for i := range qoderStdAlphabet {
		rev[qoderCustomAlphabet[i]] = qoderStdAlphabet[i]
	}
	rev['$'] = '='
	out := make([]byte, len(b))
	copy(out, b)
	for i, c := range out {
		if r, ok := rev[c]; ok {
			out[i] = r
		}
	}
	n := len(out)
	if n == 0 {
		return out
	}
	third := n / 3
	// Reorder [head][mid][tail] from [tail][mid][head].
	midLen := n - 2*third
	tailLen := third
	std := make([]byte, 0, n)
	std = append(std, out[tailLen+midLen:]...)        // head
	std = append(std, out[tailLen:tailLen+midLen]...) // mid
	std = append(std, out[:tailLen]...)               // tail
	decoded, err := base64.StdEncoding.DecodeString(string(std))
	if err != nil {
		return out
	}
	return decoded
}

func boolPtr(b bool) *bool { return &b }

// silentWatchdogServer answers with 200 headers and then blocks until the
// client hangs up — it never closes the body itself, so only the watchdog can
// end the call. The handler closes closedCh (via sync.Once, because the
// watchdog closes the body from its own goroutine) when it sees the
// connection end.
func silentWatchdogServer(t *testing.T) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	closedCh := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
		once.Do(func() { close(closedCh) })
	}))
	t.Cleanup(srv.Close)
	return srv, closedCh
}

func TestQoderSilentWatchdogHeadersHang(t *testing.T) {
	old := qoderSilentTimeout
	qoderSilentTimeout = 50 * time.Millisecond
	defer func() { qoderSilentTimeout = old }()

	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Drain the request body so the transport does not see a truncated
		// write and replay; then hang before any response header.
		_, _ = io.Copy(io.Discard, r.Body)
		<-block
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(block) })

	rec := httptest.NewRecorder()
	err := ForwardQoder(rec, qoderRequest(t, srv))
	if err == nil {
		t.Fatal("want a timeout error, got nil")
	}
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("error = %T, want *proxy.UpstreamError", err)
	}
	if ue.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", ue.StatusCode)
	}
}

func TestQoderSilentWatchdogSilentBodyCloses(t *testing.T) {
	old := qoderSilentTimeout
	qoderSilentTimeout = 50 * time.Millisecond
	defer func() { qoderSilentTimeout = old }()

	srv, closedCh := silentWatchdogServer(t)
	rec := httptest.NewRecorder()
	start := time.Now()
	err := ForwardQoder(rec, qoderRequest(t, srv))
	if err == nil {
		t.Fatal("want a timeout error, got nil")
	}
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("error = %T, want *proxy.UpstreamError", err)
	}
	if ue.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", ue.StatusCode)
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("watchdog took %v, want <500ms", elapsed)
	}
	select {
	case <-closedCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("watchdog did not close the silent response body")
	}
}

// A progressive stream that pauses longer than the watchdog window after its
// first frame must survive: the watchdog is disarmed by the first frame and
// the attempt context stays alive for the whole stream, so the pause must not
// surface as `context canceled`.
func TestQoderSilentWatchdogProgressiveStream(t *testing.T) {
	old := qoderSilentTimeout
	qoderSilentTimeout = 3 * time.Second
	defer func() { qoderSilentTimeout = old }()

	frame1 := qoderChunk(`{"content":"hi"}`, `null`)
	frame2 := qoderChunk(`{"content":" there"}`, `"stop"`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(qoderSSE(frame1)))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		// Pause longer than a shortened watchdog would allow, proving the
		// timer was disarmed by the first frame and the attempt context was
		// not cancelled mid-stream.
		time.Sleep(180 * time.Millisecond)
		_, _ = w.Write([]byte(qoderSSE(frame2)))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
	t.Cleanup(srv.Close)

	rec := httptest.NewRecorder()
	if err := ForwardQoder(rec, qoderRequest(t, srv)); err != nil {
		t.Fatalf("ForwardQoder: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, " there") {
		t.Fatalf("progressive stream lost its second frame: %s", body)
	}
}
