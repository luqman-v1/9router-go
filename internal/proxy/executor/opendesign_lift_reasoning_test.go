package executor

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// The OpenDesign chat lane writes the upstream body itself, so a delta that
// streams thinking under the vendor aliases never saw the generic
// passthrough's reasoning lift (upstream decolua/9router#9fe7ccb0). This pins
// the lift at the lane's writer: aliases are kept and reasoning_content added.
func TestForwardOpenDesign_LiftsReasoningAliasesOnChatLane(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"hmm\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	req := &Request{
		Client: srv.Client(),
		Config: &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey: "sk-amr-test",
		Body:   []byte(`{"model":"deepseek-v3","messages":[{"role":"user","content":"hi"}]}`),
	}
	if err := ForwardOpenDesign(rec, req); err != nil {
		t.Fatalf("ForwardOpenDesign: %v", err)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"reasoning_content":"hmm"`) {
		t.Errorf("reasoning_content not lifted on the chat lane:\n%s", out)
	}
	if !strings.Contains(out, `"reasoning":"hmm"`) {
		t.Errorf("the alias must stay intact for clients that read it:\n%s", out)
	}
	if !strings.Contains(out, `"content":"hi"`) || !strings.Contains(out, "[DONE]") {
		t.Errorf("payload framing damaged:\n%s", out)
	}
}

// A payload without an alias field must pass through byte-identical: the lift
// parses nothing it does not have to touch.
func TestForwardOpenDesign_LeavesAliasFreeStreamsAlone(t *testing.T) {
	stream := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	req := &Request{
		Client: srv.Client(),
		Config: &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey: "sk-amr-test",
		Body:   []byte(`{"model":"deepseek-v3","messages":[{"role":"user","content":"hi"}]}`),
	}
	if err := ForwardOpenDesign(rec, req); err != nil {
		t.Fatalf("ForwardOpenDesign: %v", err)
	}
	if rec.Body.String() != stream {
		t.Errorf("alias-free stream rewritten:\ngot  %q\nwant %q", rec.Body.String(), stream)
	}
}

// The lift is chat-lane only: the Responses lane keeps its own wire shape.
func TestForwardOpenDesign_ResponsesLaneIsNotLifted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"hmm\"}}]}\n\n")
	}))
	defer srv.Close()

	rec := httptest.NewRecorder()
	req := &Request{
		Client: srv.Client(),
		Config: &providers.ProviderConfig{BaseURL: srv.URL},
		APIKey: "sk-amr-test",
		Body:   []byte(`{"model":"deepseek-v4-pro","input":[{"role":"user","content":"hi"}]}`),
	}
	if err := ForwardOpenDesign(rec, req); err != nil {
		t.Fatalf("ForwardOpenDesign: %v", err)
	}
	if strings.Contains(rec.Body.String(), "reasoning_content") {
		t.Errorf("Responses lane must not be lifted:\n%s", rec.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(rec.Body.String()), "data: ")), &m); err != nil {
		t.Fatalf("Responses payload no longer parses: %v", err)
	}
}

// The shared patch reader must split a final read that carries its EOF with
// the last bytes: patching that tail as one blob leaves every payload in it
// unpatched (a multi-line tail is not one JSON object).
func TestSSEPayloadPatchReader_PatchesTheTailRead(t *testing.T) {
	src := &eofWithDataReader{data: []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"hmm\"}}]}\n\ndata: [DONE]\n\n")}
	r := &ssePayloadPatchReader{src: src, patch: liftReasoningAliasesPayload}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(out), `"reasoning_content":"hmm"`) {
		t.Errorf("tail read left the payload unpatched:\n%s", out)
	}
}

// eofWithDataReader returns its whole payload together with io.EOF, the shape
// a small buffered upstream body produces.
type eofWithDataReader struct {
	data []byte
	done bool
}

func (r *eofWithDataReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	n := copy(p, r.data)
	return n, io.EOF
}
