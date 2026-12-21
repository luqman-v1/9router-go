package agy

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gatedPoolACP builds a fake ACP agent whose session/new blocks until a gate
// file appears, logging each RPC to a per-process log so a test can observe
// interleaving on the wire.
func gatedPoolACP(t *testing.T) (bin, logDir, gate string) {
	t.Helper()
	dir := t.TempDir()
	logDir = filepathJoin(dir, "logs")
	gate = filepathJoin(dir, "gate")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepathJoin(dir, "gatedfake"+exeSuffix)
	src := `package main
import ("bufio";"encoding/json";"fmt";"os";"path/filepath";"sync/atomic";"time")
var n atomic.Int64
func logf(s string){
 f,err:=os.OpenFile(filepath.Join(os.Getenv("AGY_TEST_LOGDIR"),fmt.Sprintf("log-%d",os.Getpid())),os.O_APPEND|os.O_CREATE|os.O_WRONLY,0644)
 if err!=nil{return}
 fmt.Fprintln(f,s)
 f.Close()
}
func main(){
 r:=bufio.NewReader(os.Stdin); w:=bufio.NewWriter(os.Stdout); defer w.Flush()
 for { line,err:=r.ReadString('\n'); if err!=nil{return}
  var m map[string]any; if json.Unmarshal([]byte(line),&m)!=nil{continue}
  method,_:=m["method"].(string); id:=m["id"]
  switch method {
  case "initialize":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"protocolVersion\":1}}\n",id)
  case "session/set_model":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{}}\n",id)
  case "session/new":
   logf("session/new:start")
   for { if _,err:=os.Stat(os.Getenv("AGY_TEST_GATE")); err==nil { break }; time.Sleep(5*time.Millisecond) }
   logf("session/new:end")
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"sessionId\":\"s-%d-%d\",\"models\":{\"currentModelId\":\"m\"}}}\n",id,os.Getpid(),n.Add(1))
  case "session/prompt":
   logf("session/prompt")
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"stopReason\":\"end_turn\"}}\n",id)
  }
  w.Flush()
 }
}
`
	if err := writeTestFile(filepathJoin(dir, "gatedhelper.go"), src); err != nil {
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(goBin, "build", "-o", path, filepathJoin(dir, "gatedhelper.go")).CombinedOutput(); err != nil {
		t.Fatalf("build gated fake: %v: %s", err, out)
	}
	return path, logDir, gate
}

// logContents returns every per-process log line in logDir.
func logContents(t *testing.T, logDir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(logDir, "log-*"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, m := range matches {
		f, err := os.Open(m)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		f.Close()
	}
	return lines
}

// waitForLogLine fails after timeout unless some log file contains want.
func waitForLogLine(t *testing.T, logDir, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, line := range logContents(t, logDir) {
			if line == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in logs", want)
}

// TestRefillBlocksAcquireOfRefillingWorker pins that acquire() never leases a
// worker whose background session/new refill is still in flight: the leased
// turn's session/prompt would interleave with the open session/new on the
// same one-prompt-at-a-time connection.
func TestRefillBlocksAcquireOfRefillingWorker(t *testing.T) {
	p := isolatedPoolDeferred(t)
	p.max = 1
	defer p.Close()
	fake, logDir, gate := gatedPoolACP(t)
	t.Setenv("AGY_TEST_LOGDIR", logDir)
	t.Setenv("AGY_TEST_GATE", gate)
	opts := TurnOptions{AccountRoot: t.TempDir(), Credentials: Credentials{AccessToken: "a", RefreshToken: "r"}}
	ctx := context.Background()

	l1, err := p.acquire(ctx, opts, fake, "m")
	if err != nil {
		t.Fatal(err)
	}
	entry := l1.entry
	l1.release() // healthy lease back to the pool; the refill starts session/new

	// Wait until the fake worker is inside the gated session/new.
	waitForLogLine(t, logDir, "session/new:start", 10*time.Second)

	// A second acquire must not lease the refilling worker.
	l2, err2 := p.acquire(ctx, opts, fake, "m")
	if err2 == nil {
		p.mu.Lock()
		same := l2.entry == entry
		p.mu.Unlock()
		if same {
			t.Errorf("acquire() leased the worker while its session/new refill was in flight")
			// The turn-side harm: session/prompt on the re-leased worker
			// hangs behind the gated session/new (agent's single request
			// slot), so bound the call.
			pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
			if _, err := l2.entry.client.Call(pctx, "session/prompt", map[string]any{
				"sessionId": "s-x", "prompt": []any{},
			}); err != nil {
				t.Errorf("session/prompt on the re-leased worker failed: %v", err)
			} else {
				t.Errorf("session/prompt interleaved with an in-flight session/new on the same worker")
			}
			pcancel()
		}
		l2.release()
	}

	// Let the refill complete, then check the wire log of the gated worker:
	// no session/prompt may appear between session/new:start and :end.
	if err := os.WriteFile(gate, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForLogLine(t, logDir, "session/new:end", 10*time.Second)
	var startIdx, endIdx = -1, -1
	for i, line := range logContents(t, logDir) {
		switch line {
		case "session/new:start":
			if startIdx == -1 {
				startIdx = i
			}
		case "session/new:end":
			if startIdx != -1 && endIdx == -1 {
				endIdx = i
			}
		}
	}
	if startIdx == -1 || endIdx == -1 {
		t.Fatalf("incomplete log: %v", logContents(t, logDir))
	}
	for _, line := range logContents(t, logDir)[startIdx+1 : endIdx] {
		if strings.HasPrefix(line, "session/prompt") {
			t.Fatalf("session/prompt interleaved with an in-flight session/new on the same worker: %v", logContents(t, logDir))
		}
	}
}
