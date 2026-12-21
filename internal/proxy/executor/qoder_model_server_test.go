package executor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestQoderHTTPDNSSignature(t *testing.T) {
	got := qoderHTTPDNSSignature("api2-v2.qoder.sh", 1797748223)
	want := "eff20d15193440738a5648b8494299ba"
	if got != want {
		t.Fatalf("signature = %s, want %s", got, want)
	}
}

func TestQoderResolveModelServerHostViaHTTPDNS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/183012/sign_d" {
			t.Errorf("path = %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("host") != "resolve.test" || q.Get("query") != "4" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		if q.Get("s") != qoderHTTPDNSSignature("resolve.test", mustInt64(t, q.Get("t"))) {
			t.Errorf("bad signature: %s", q.Get("s"))
		}
		_, _ = io.WriteString(w, `{"ips":["1.2.3.4"],"ttl":600}`)
	}))
	defer srv.Close()
	oldBase, oldClient := qoderHTTPDNSBaseURLOverride, qoderHTTPDNSClient
	qoderHTTPDNSBaseURLOverride = srv.URL
	qoderHTTPDNSClient = srv.Client()
	defer func() {
		qoderHTTPDNSBaseURLOverride = oldBase
		qoderHTTPDNSClient = oldClient
		qoderHTTPDNSCache.Delete("resolve.test")
	}()
	got, err := qoderResolveModelServerHost(context.Background(), "resolve.test")
	if err != nil || got != "1.2.3.4" {
		t.Fatalf("resolve = %q, %v", got, err)
	}
}

func mustInt64(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			t.Fatalf("bad int %q", s)
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

func TestQoderTryModelServerFallbackSkipsCN(t *testing.T) {
	hit := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv(qoderModelServerHostEnv, strings.TrimPrefix(srv.URL, "https://"))
	req := &Request{
		Ctx:       context.Background(),
		Client:    srv.Client(),
		Body:      []byte(`{"model":"qd/dfmodel","messages":[{"role":"user","content":"hi"}]}`),
		IsStream:  true,
		StartTime: time.Now(),
	}
	rec := httptest.NewRecorder()
	handled, err := qoderTryModelServerFallback(context.Background(), rec, req, QoderCosyCreds{AuthToken: "test-token"}, qoderBuiltChat{QoderKey: "dfmodel"}, QoderRegionCN)
	if err != nil || handled {
		t.Fatalf("CN fallback handled=%v err=%v", handled, err)
	}
	if hit {
		t.Fatal("CN credential must not reach the intl model-server host")
	}
}

func TestQoderTryModelServerFallbackStreamsMock(t *testing.T) {
	var gotAuth, gotModel string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != qoderModelServerPath {
			t.Errorf("path = %s", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		if body["stream"] != true {
			t.Errorf("stream = %v", body["stream"])
		}
		meta, _ := body["metadata"].(map[string]any)
		ctx, _ := meta["context"].(map[string]any)
		if ctx["request_id"] != "req-1" || ctx["session_id"] != "sess-1" {
			t.Errorf("metadata = %#v", meta)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"dfmodel\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"OK\"},\"finish_reason\":null}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	t.Setenv(qoderModelServerHostEnv, strings.TrimPrefix(srv.URL, "https://"))
	req := &Request{
		Ctx:       context.Background(),
		Client:    srv.Client(),
		Body:      []byte(`{"model":"qd/dfmodel","messages":[{"role":"user","content":"hi"}]}`),
		IsStream:  true,
		StartTime: time.Now(),
		SessionID: "sess-1",
	}
	built := qoderBuiltChat{
		QoderKey: "dfmodel",
		Payload: map[string]any{
			"request_id":     "req-1",
			"request_set_id": "set-1",
			"session_id":     "sess-1",
		},
	}
	rec := httptest.NewRecorder()
	handled, err := qoderTryModelServerFallback(context.Background(), rec, req, QoderCosyCreds{AuthToken: "test-token"}, built, QoderRegionIntl)
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if gotAuth != "Bearer test-token" || gotModel != "dfmodel" {
		t.Fatalf("auth=%q model=%q", gotAuth, gotModel)
	}
	if !strings.Contains(rec.Body.String(), `"content":"OK"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
	_ = os.Unsetenv(qoderModelServerHostEnv)
}
