package proxy

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// TestInjectGeminiContinuationToken: the hop re-send carries the token inside
// the Cloud Code envelope's request member, and every other member keeps its
// original bytes — re-encoding a thought signature corrupts it.
func TestInjectGeminiContinuationToken(t *testing.T) {
	envelope := []byte(`{"project":"proj","model":"gemini-4-hydrogen-high","request":{"contents":[{"role":"user","parts":[{"text":"prove it"}]}],"generationConfig":{"maxOutputTokens":262144},"thoughtSignature":{"z":1,"a":2}}}`)

	got := string(injectGeminiContinuationToken(envelope, "tok1"))

	for _, want := range []string{
		`"project":"proj"`,
		`"thoughtSignature":{"z":1,"a":2}`,
		`"continuationToken":"tok1"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("hop body = %s, want it to contain %s", got, want)
		}
	}
	var parsed struct {
		Request map[string]any `json:"request"`
	}
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("unmarshal hop body: %v", err)
	}
	if parsed.Request["continuationToken"] != "tok1" {
		t.Errorf("request.continuationToken = %v, want tok1", parsed.Request["continuationToken"])
	}
	if contents, _ := parsed.Request["contents"].([]any); len(contents) != 1 {
		t.Errorf("request.contents = %v, want the untouched turn", parsed.Request["contents"])
	}

	// A plain Gemini body (no envelope) takes the token at the top level.
	plain := []byte(`{"contents":[{"role":"user","parts":[{"text":"prove it"}]}]}`)
	got = string(injectGeminiContinuationToken(plain, "tok2"))
	if !strings.Contains(got, `"continuationToken":"tok2"`) {
		t.Errorf("plain hop body = %s, want a top-level continuationToken", got)
	}

	// No token and an unparseable body leave the request untouched.
	if got := injectGeminiContinuationToken(envelope, ""); string(got) != string(envelope) {
		t.Errorf("empty token rewrote the body: %s", got)
	}
	notJSON := []byte("not json")
	if got := injectGeminiContinuationToken(notJSON, "tok1"); string(got) != string(notJSON) {
		t.Errorf("unparseable body was rewritten: %s", got)
	}
}

// TestForwardGeminiContinuationSendsTheToken: the next-hop hook posts the
// identical envelope with the token inside request, and the response comes back
// to the caller to relay.
func TestForwardGeminiContinuationSendsTheToken(t *testing.T) {
	var gotBody []byte
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"next\"}]}}]}\n\n"))
	}))
	defer upstream.Close()

	cfg := &providers.ProviderConfig{BaseURL: upstream.URL}
	body := `{"model":"gemini-4-hydrogen-high","messages":[{"role":"user","content":"prove it"}],"max_tokens":262144}`
	resp, err := ForwardGeminiContinuation(context.Background(), upstream.Client(), cfg, "key", body, "tok1", true, "proj", "gemini-4-hydrogen-high", "")
	if err != nil {
		t.Fatalf("ForwardGeminiContinuation: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var sent struct {
		Request map[string]any `json:"request"`
	}
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil {
		t.Fatalf("unmarshal hop body: %v", err)
	}
	if sent.Request["continuationToken"] != "tok1" {
		t.Errorf("request.continuationToken = %v, want tok1", sent.Request["continuationToken"])
	}
	if !strings.Contains(gotPath, "streamGenerateContent") {
		t.Errorf("hop URL = %s, want the streaming action", gotPath)
	}
	if relayed, _ := io.ReadAll(resp.Body); !strings.Contains(string(relayed), "next") {
		t.Errorf("hop response body = %q, want the upstream's event stream", relayed)
	}
}
