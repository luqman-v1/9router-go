package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// modelSwitchACP is a scripted ACP server that answers session/set_model
// according to the models it was given. It records the requested model id so
// a test can assert the gateway actually asked for the model the caller
// asked for — agy 1.5.23 opens a session on the account default and ignores
// session/new's model field (live capture 2026-12-03).
func modelSwitchACP(t *testing.T, known map[string]bool, logPath string) string {
	t.Helper()
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper.go")
	src := `package main
import ("bufio";"encoding/json";"fmt";"os")
func main(){
 r:=bufio.NewReader(os.Stdin); w:=bufio.NewWriter(os.Stdout); defer w.Flush()
 known:=map[string]bool{` + modelSwitchJSON(known) + `}
 logPath:=` + strconv.Quote(logPath) + `
 for { line,err:=r.ReadString('\n'); if err!=nil{return}
  var m map[string]any; if json.Unmarshal([]byte(line),&m)!=nil{continue}
  method,_:=m["method"].(string); id:=m["id"]
  switch method {
  case "initialize":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"protocolVersion\":1}}\n",id)
  case "session/new":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"sessionId\":\"s-1\",\"models\":{\"currentModelId\":\"gemini-4-hydrogen-high\"}}}\n",id)
  case "session/set_model":
   p,_:=m["params"].(map[string]any)
   mid,_:=p["modelId"].(string)
   if f,err:=os.OpenFile(logPath,os.O_APPEND|os.O_CREATE|os.O_WRONLY,0o600);err==nil{
     fmt.Fprintln(f,mid); f.Close()
   }
   if known[mid] {
    fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{}}\n",id)
   } else {
    fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"error\":{\"code\":-32602,\"message\":\"Unknown model ID: %s\"}}\n",id,mid)
   }
  case "session/prompt":
   fmt.Fprintln(w,"{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"s-1\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"OK\"}}}}")
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"stopReason\":\"end_turn\"}}\n",id)
  }
  w.Flush()
 }
}
`
	if err := os.WriteFile(helper, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "modelswitch"+exeSuffix)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(goBin, "build", "-o", path, helper).CombinedOutput(); err != nil {
		t.Fatalf("build model switch fake: %v: %s", err, out)
	}
	return path
}

// modelSwitchJSON renders the known-model set as a Go map literal.
func modelSwitchJSON(known map[string]bool) string {
	parts := make([]string, 0, len(known))
	for k, v := range known {
		parts = append(parts, `"`+k+`":`+boolLiteral(v))
	}
	return strings.Join(parts, ",")
}

func boolLiteral(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// TestSelectModelAsksForTheRequestedModel pins the fix for agy 1.5.23: the
// session opens on the account default, so the requested model is only
// honoured when the client sends session/set_model.
func TestSelectModelAsksForTheRequestedModel(t *testing.T) {
	p := isolatedPoolDeferred(t)
	defer p.Close()
	logPath := filepath.Join(t.TempDir(), "models.log")
	fake := modelSwitchACP(t, map[string]bool{
		"gemini-4-hydrogen-medium": true,
		"gemini-4-hydrogen-high":   true,
	}, logPath)
	t.Setenv("AGY_PATH", fake)

	err := RunTurn(context.Background(), TurnOptions{
		AccountRoot: t.TempDir(),
		Credentials: Credentials{AccessToken: "a", RefreshToken: "r"},
	}, "gemini-4-hydrogen-medium", []PromptBlock{{Type: "text", Text: "hi"}}, func(TurnEvent) {})
	if err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read model switch log: %v", err)
	}
	// The pool may record this switch more than once: the turn sets the model
	// on the session it created, and release() refills a prepared session off
	// the request path, which switches the same model again on the worker it
	// hands back. Both writes are correct and both land in this file, so the
	// assertion is that every recorded switch asked for the requested model —
	// not that exactly one was recorded, which depended on whether the refill
	// goroutine finished before the read.
	asked := strings.Fields(strings.TrimSpace(string(raw)))
	if len(asked) == 0 {
		t.Fatal("session/set_model was never called")
	}
	for _, got := range asked {
		if got != "gemini-4-hydrogen-medium" {
			t.Errorf("session/set_model asked for %q, want %q", got, "gemini-4-hydrogen-medium")
		}
	}
}

// TestSelectModelRejectsModelTheAccountDoesNotOffer pins that an unavailable
// model fails loudly instead of silently serving the account default.
func TestSelectModelRejectsModelTheAccountDoesNotOffer(t *testing.T) {
	p := isolatedPoolDeferred(t)
	defer p.Close()
	logPath := filepath.Join(t.TempDir(), "models.log")
	fake := modelSwitchACP(t, map[string]bool{
		"gemini-4-hydrogen-high": true,
	}, logPath)
	t.Setenv("AGY_PATH", fake)

	var texts []string
	err := RunTurn(context.Background(), TurnOptions{
		AccountRoot: t.TempDir(),
		Credentials: Credentials{AccessToken: "a", RefreshToken: "r"},
	}, "claude-sonnet-5-5", []PromptBlock{{Type: "text", Text: "hi"}}, func(ev TurnEvent) {
		if ev.Kind == UpdateText {
			texts = append(texts, ev.Text)
		}
	})
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("error = %v, want ErrNoModel", err)
	}
	if len(texts) != 0 {
		t.Errorf("unavailable model leaked to client as text: %q", texts)
	}
}

// TestSelectModelToleratesOlderAgyWithoutTheMethod pins the compatibility
// path: an agy that has no session/set_model answers -32601, and the turn
// continues on the session's own model.
func TestSelectModelToleratesOlderAgyWithoutTheMethod(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper.go")
	src := `package main
import ("bufio";"encoding/json";"fmt";"os")
func main(){
 r:=bufio.NewReader(os.Stdin); w:=bufio.NewWriter(os.Stdout); defer w.Flush()
 for { line,err:=r.ReadString('\n'); if err!=nil{return}
  var m map[string]any; if json.Unmarshal([]byte(line),&m)!=nil{continue}
  method,_:=m["method"].(string); id:=m["id"]
  switch method {
  case "initialize":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"protocolVersion\":1}}\n",id)
  case "session/new":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"sessionId\":\"s-1\"}}\n",id)
  case "session/set_model":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"error\":{\"code\":-32601,\"message\":\"method not found\"}}\n",id)
  case "session/prompt":
   fmt.Fprintln(w,"{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"s-1\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"OK\"}}}}")
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"stopReason\":\"end_turn\"}}\n",id)
  }
  w.Flush()
 }
}
`
	if err := os.WriteFile(helper, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "oldagy"+exeSuffix)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(goBin, "build", "-o", path, helper).CombinedOutput(); err != nil {
		t.Fatalf("build old agy fake: %v: %s", err, out)
	}

	p := isolatedPoolDeferred(t)
	defer p.Close()
	t.Setenv("AGY_PATH", path)

	var text string
	err = RunTurn(context.Background(), TurnOptions{
		AccountRoot: t.TempDir(),
		Credentials: Credentials{AccessToken: "a", RefreshToken: "r"},
	}, "gemini-4-hydrogen-medium", []PromptBlock{{Type: "text", Text: "hi"}}, func(ev TurnEvent) {
		if ev.Kind == UpdateText {
			text += ev.Text
		}
	})
	if err != nil {
		t.Fatalf("older agy without session/set_model failed: %v", err)
	}
	if !strings.Contains(text, "OK") {
		t.Errorf("turn output = %q, want it to contain OK", text)
	}
}

// TestClassifyErrorMapsGoogleBanToPolicy pins the banner verdict: Google's
// permanent ban is a policy failure, so the gateway parks the account and
// advances to the next one instead of billing the banner as model output.
func TestClassifyErrorMapsGoogleBanToPolicy(t *testing.T) {
	ban := errors.New("agy-acp: ⚠ This service has been disabled in this account for violation of Terms of Service.")
	if !errors.Is(classifyError(ban), ErrPolicy) {
		t.Errorf("classifyError(ban) = %v, want ErrPolicy", classifyError(ban))
	}
	license := errors.New("agy-acp: ⚠ You do not have a valid license of this product.")
	if !errors.Is(classifyError(license), ErrPolicy) {
		t.Errorf("classifyError(license) = %v, want ErrPolicy", classifyError(license))
	}
}

// TestIsAgentDiagnosticRecognisesGoogleBan pins that the ban banner is read
// as a fault banner, so it never reaches the client as billed model output.
func TestIsAgentDiagnosticRecognisesGoogleBan(t *testing.T) {
	ban := "\n⚠ This service has been disabled in this account for violation of Terms of Service. Please submit an appeal to continue using this product.\n"
	if !isAgentDiagnostic(ban) {
		t.Error("google ban banner not recognised as a diagnostic")
	}
	license := "⚠ You do not have a valid license of this product."
	if !isAgentDiagnostic(license) {
		t.Error("missing-license banner not recognised as a diagnostic")
	}
}

// TestModelSwitchJSONRoundTrip keeps the fake server's known-model map a
// valid Go literal.
func TestModelSwitchJSONRoundTrip(t *testing.T) {
	out := modelSwitchJSON(map[string]bool{"a": true, "b": false})
	var got map[string]bool
	if err := json.Unmarshal([]byte("{"+out+"}"), &got); err != nil {
		t.Fatalf("model switch map is not valid JSON: %v", err)
	}
	if !got["a"] || got["b"] {
		t.Errorf("model switch map = %v", got)
	}
}
