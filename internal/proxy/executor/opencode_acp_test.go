package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"9router/proxy/internal/acp/opencode"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// buildFakeOpenCode writes a tiny ACP-speaking Go binary used as the
// OpenCode CLI. It answers the handshake the real CLI uses:
// initialize -> session/new -> session/set_config_option -> session/prompt.
func buildFakeOpenCode(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "main.go")
	src := `package main
import ("bufio";"encoding/json";"fmt";"os")
func main(){
 r:=bufio.NewReader(os.Stdin); w:=bufio.NewWriter(os.Stdout); defer w.Flush()
 for { line,err:=r.ReadString('\n'); if err!=nil{return}
  var m map[string]any; if json.Unmarshal([]byte(line),&m)!=nil{continue}
  method,_:=m["method"].(string); id:=m["id"]
  switch method {
  case "initialize":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"protocolVersion\":1,\"agentInfo\":{\"name\":\"fake\",\"version\":\"1\"}}}\n",id)
  case "session/new":
   // The real CLI publishes the models the session may run as the options
   // of the "model" config option.
   result := map[string]any{
    "sessionId": "s-1",
    "configOptions": []map[string]any{
     {"id": "model", "name": "Model", "category": "model", "type": "select",
      "currentValue": "opencode/big-pickle",
      "options": []map[string]any{
       {"value": "opencode/big-pickle"},
       {"value": "opencode/muse-ember-1.1-free"},
      }},
    },
   }
   resp := map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
   b, _ := json.Marshal(resp)
   fmt.Fprintln(w, string(b))
  case "session/set_config_option":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{}}\n",id)
  case "session/prompt":
   fmt.Fprintln(w,"{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"s-1\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"PONG\"}}}}")
   w.Flush()
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"stopReason\":\"end_turn\",\"content\":[{\"type\":\"text\",\"text\":\"PONG\"}]}}\n",id)
  }
  w.Flush()
 }
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fakeopencode")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, srcPath)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake opencode: %v: %s", err, out)
	}
	return bin
}

func TestForwardOpenCodeACPNonStream(t *testing.T) {
	fake := buildFakeOpenCode(t)
	body, _ := json.Marshal(map[string]any{
		"model":    "big-pickle",
		"messages": []map[string]any{{"role": "user", "content": "ping"}},
		"stream":   false,
	})
	req := &Request{
		Ctx:      context.Background(),
		Config:   &providers.ProviderConfig{BaseURL: "opencode-acp://acp/stdio"},
		Provider: "opencode-acp",
		Body:     body,
		ConnData: map[string]any{"opencodePath": fake, "opencodeHome": t.TempDir()},
	}
	rec := httptest.NewRecorder()
	if err := ForwardOpenCodeACP(rec, req); err != nil {
		t.Fatalf("ForwardOpenCodeACP: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v: %s", err, rec.Body.String())
	}
	if len(out.Choices) == 0 || !strings.Contains(out.Choices[0].Message.Content, "PONG") {
		t.Errorf("unexpected content: %s", rec.Body.String())
	}
}

func TestForwardOpenCodeACPStream(t *testing.T) {
	fake := buildFakeOpenCode(t)
	body, _ := json.Marshal(map[string]any{
		"model":    "big-pickle",
		"messages": []map[string]any{{"role": "user", "content": "ping"}},
		"stream":   true,
	})
	req := &Request{
		Ctx:      context.Background(),
		Config:   &providers.ProviderConfig{BaseURL: "opencode-acp://acp/stdio"},
		Provider: "opencode-acp",
		Body:     body,
		IsStream: true,
		ConnData: map[string]any{"opencodePath": fake, "opencodeHome": t.TempDir()},
	}
	rec := httptest.NewRecorder()
	if err := ForwardOpenCodeACP(rec, req); err != nil {
		t.Fatalf("ForwardOpenCodeACP: %v", err)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content-type = %q", ct)
	}
	raw := rec.Body.String()
	if !strings.Contains(raw, "PONG") || !strings.Contains(raw, "[DONE]") {
		t.Errorf("stream missing content/DONE: %s", raw)
	}
}

// A model the CLI does not offer must not be served silently: the request
// fails instead of the agent answering with whatever the session defaulted to.
//
// The check is the CLI's own catalogue, published in session/new, so a model
// the signed-in account cannot run fails the same way.
func TestForwardOpenCodeACPUnknownModelFails(t *testing.T) {
	fake := buildFakeOpenCode(t)
	body, _ := json.Marshal(map[string]any{
		"model":    "not-a-model",
		"messages": []map[string]any{{"role": "user", "content": "ping"}},
	})
	req := &Request{
		Ctx:      context.Background(),
		Config:   &providers.ProviderConfig{BaseURL: "opencode-acp://acp/stdio"},
		Provider: "opencode-acp",
		Body:     body,
		ConnData: map[string]any{"opencodePath": fake, "opencodeHome": t.TempDir()},
	}
	rec := httptest.NewRecorder()
	err := ForwardOpenCodeACP(rec, req)
	if err == nil {
		t.Fatal("unknown model was served")
	}
	if !strings.Contains(err.Error(), "not in the opencode catalogue") {
		t.Errorf("error = %v, want the catalogue error", err)
	}
}

func TestOpenCodeACPRegistered(t *testing.T) {
	if Get("opencode-acp") == nil {
		t.Fatal("opencode-acp executor not registered")
	}
	if _, ok := providers.KnownProviders["opencode-acp"]; !ok {
		t.Fatal("opencode-acp not in the provider config")
	}
	if _, ok := providers.ProviderModels["opencode-acp"]; !ok {
		t.Fatal("opencode-acp has no published models")
	}
	if _, ok := opencode.ResolveModel("big-pickle"); !ok {
		t.Fatal("a published opencode model did not resolve")
	}
}

// A free-tier refusal must keep the gate's FreeUsageLimitError token in the
// body: the chat handler's proxy walk recognizes the refusal by that token,
// and a 429 without it parks the connection instead of walking egresses.
func TestOpenCodeACPErrorFreeLimitMarker(t *testing.T) {
	err := fmt.Errorf("opencode-acp: %w", opencode.ErrFreeLimit)
	got := opencodeACPError(err)
	var ue *proxy.UpstreamError
	if !errors.As(got, &ue) {
		t.Fatalf("error = %T %v, want *proxy.UpstreamError", got, got)
	}
	if ue.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want %d", ue.StatusCode, http.StatusTooManyRequests)
	}
	if !strings.Contains(string(ue.Body), "FreeUsageLimitError") {
		t.Errorf("body = %s, want the FreeUsageLimitError token", ue.Body)
	}
}
