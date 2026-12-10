package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"9router/proxy/internal/acp"
)

// fakeACP builds a tiny scripted ACP server used as a stand-in for the
// OpenCode CLI. It speaks NDJSON on stdin/stdout and drives the client through
// the initialize -> session/new -> session/set_config_option -> session/prompt
// handshake the real CLI uses.
func fakeACP(t *testing.T, opts fakeOptions) string {
	t.Helper()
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
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"protocolVersion\":1,\"agentInfo\":{\"name\":\"fake\",\"version\":\"1\"}}}\n",id)
  case "session/new":
   var models []string
   if raw := os.Getenv("FAKE_CATALOGUE"); raw != "" {
    json.Unmarshal([]byte(raw), &models)
   }
   opts := []map[string]any{}
   current := ""
   for _, mv := range models {
    opts = append(opts, map[string]any{"value": mv})
    if current == "" { current = mv }
   }
   result := map[string]any{
    "sessionId": "s-1",
    "configOptions": []map[string]any{
     {"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": current, "options": opts},
    },
   }
   resp := map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
   b, _ := json.Marshal(resp)
   fmt.Fprintln(w, string(b))
  case "session/set_config_option":
   if ` + fmt.Sprintf("%q", opts.setModelFails) + ` != "" {
    fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"error\":{\"code\":-32602,\"message\":\"Unknown model ID\"}}\n",id)
   } else {
    fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{}}\n",id)
   }
  case "session/prompt":
   fmt.Fprintln(w,"{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"s-1\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":\"PONG\"}}}}")
   w.Flush()
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"stopReason\":\"end_turn\",\"content\":[{\"type\":\"text\",\"text\":\"PONG\"}]}}\n",id)
  }
  w.Flush()
 }
}
`
	if err := os.WriteFile(helper, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fakeopencode")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(goBin, "build", "-o", bin, helper).CombinedOutput(); err != nil {
		t.Fatalf("build fake opencode: %v: %s", err, out)
	}
	return bin
}

// catalogueEnv returns the value the fake reads its advertised model
// catalogue from. The value is the JSON array itself; the variable name is
// set by the caller.
func catalogueEnv(catalogue []string) string {
	raw, _ := json.Marshal(catalogue)
	return string(raw)
}

// fakeOptions describes the behaviour the scripted server should exhibit.
type fakeOptions struct {
	// setModelFails makes session/set_config_option answer with an invalid
	// params error, the way the CLI answers for a model it does not offer.
	setModelFails string
	// catalogue is the model list the session advertises, the way the real
	// CLI publishes the models the signed-in account may run. Empty means the
	// session publishes no catalogue at all.
	catalogue []string
}

func TestResolveModel(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"big-pickle", "big-pickle", true},
		{"opencode/big-pickle", "big-pickle", true},
		{"ocacp/big-pickle", "big-pickle", true},
		{"opencode-acp/big-pickle", "big-pickle", true},
		{"muse-ember-1.1-free", "muse-ember-1.1-free", true},
		{"totally-unknown", "totally-unknown", true},
		{"", "", false},
		{"other/model", "", false},
		{"anthropic/claude-opus-5", "", false},
		{"model#variant", "", false},
	}
	for _, tc := range cases {
		got, ok := ResolveModel(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ResolveModel(%q) = %q,%v; want %q,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// The published roster and the resolver must agree: a model the dashboard
// lists but the executor refuses is a dead model.
func TestAvailableModelsResolve(t *testing.T) {
	for _, m := range AvailableModels() {
		got, ok := ResolveModel(m)
		if !ok {
			t.Errorf("published model %q does not resolve", m)
			continue
		}
		if got != m {
			t.Errorf("ResolveModel(%q) = %q, want %q", m, got, m)
		}
	}
}

func TestRunTurnStreamsAnswer(t *testing.T) {
	fake := fakeACP(t, fakeOptions{})
	t.Setenv("FAKE_CATALOGUE", "")
	opts := TurnOptions{Binary: fake, Home: t.TempDir()}
	var text string
	err := RunTurn(context.Background(), opts, "big-pickle",
		[]acp.PromptBlock{{Type: "text", Text: "hi"}}, func(ev TurnEvent) {
			if ev.Kind == acp.UpdateText {
				text += ev.Text
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "PONG") {
		t.Errorf("turn text = %q, want it to contain PONG", text)
	}
}

// A model the CLI does not offer must fail loudly instead of silently
// serving the session's default model. The CLI publishes its own catalogue in
// session/new, and the turn checks the requested model against it.
func TestRunTurnRejectsModelTheCLIDoesNotOffer(t *testing.T) {
	fake := fakeACP(t, fakeOptions{})
	t.Setenv("FAKE_CATALOGUE", catalogueEnv([]string{"opencode/big-pickle"}))
	err := RunTurn(context.Background(), TurnOptions{Binary: fake, Home: t.TempDir()},
		"muse-ember-1.1-free", []acp.PromptBlock{{Type: "text", Text: "hi"}}, func(TurnEvent) {})
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("error = %v, want ErrNoModel", err)
	}
}

// A model the CLI does offer is served, even when it is outside the free
// roster the gateway publishes: a signed-in account serves more models than
// the unsigned one.
func TestRunTurnServesModelOutsideTheFreeRoster(t *testing.T) {
	fake := fakeACP(t, fakeOptions{})
	t.Setenv("FAKE_CATALOGUE", catalogueEnv([]string{"opencode/paid-model"}))
	var text string
	err := RunTurn(context.Background(), TurnOptions{Binary: fake, Home: t.TempDir()},
		"paid-model", []acp.PromptBlock{{Type: "text", Text: "hi"}}, func(ev TurnEvent) {
			if ev.Kind == acp.UpdateText {
				text += ev.Text
			}
		})
	if err != nil {
		t.Fatalf("a model the CLI offers was refused: %v", err)
	}
	if !strings.Contains(text, "PONG") {
		t.Errorf("turn text = %q, want it to contain PONG", text)
	}
}

// The gateway writes the CLI's configuration into the isolated home. It must
// deny the agent every tool but the ones the request declared: a coding agent
// with shell and filesystem access must not reach the host behind the
// gateway's back.
func TestConfigDeniesEverythingButTheClientTools(t *testing.T) {
	raw, err := json.Marshal(gatewayConfig(ConfigOptions{ToolServerURL: "http://127.0.0.1:1234/mcp"}))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Permissions []struct {
			Action string `json:"action"`
			Effect string `json:"effect"`
		} `json:"permissions"`
		MCP struct {
			Servers map[string]struct {
				Type     string `json:"type"`
				URL      string `json:"url"`
				Codemode bool   `json:"codemode"`
			} `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Permissions) < 2 {
		t.Fatalf("permissions = %+v, want a deny and an allow", cfg.Permissions)
	}
	if cfg.Permissions[0].Effect != "deny" || cfg.Permissions[0].Action != "*" {
		t.Errorf("first rule = %+v, want a blanket deny", cfg.Permissions[0])
	}
	allow := cfg.Permissions[len(cfg.Permissions)-1]
	if allow.Effect != "allow" || !strings.HasPrefix(allow.Action, "router_client_tools_") {
		t.Errorf("last rule = %+v, want an allow for the tool server", allow)
	}
	server, ok := cfg.MCP.Servers["router_client_tools"]
	if !ok {
		t.Fatalf("tool server missing from the config: %s", raw)
	}
	if server.URL != "http://127.0.0.1:1234/mcp" {
		t.Errorf("tool server url = %q", server.URL)
	}
	// Code Mode replaces a server's tools with a program that calls them, so
	// the model never sees the tool names it must call. The gateway's
	// contract is a tool call per declared tool, so the tools stay direct.
	if server.Codemode {
		t.Error("codemode must stay off so the model sees the declared tools")
	}
}

// The configuration must be written into the isolated home the CLI reads.
func TestWriteConfigLandsInIsolatedHome(t *testing.T) {
	home := t.TempDir()
	path, err := writeConfig(home, ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".config", "opencode", "opencode.json")
	if path != want {
		t.Errorf("config path = %q, want %q", path, want)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"permissions"`) {
		t.Errorf("config missing the permission ruleset: %s", raw)
	}
}

// The operator's own configuration is theirs: the gateway adds its settings
// and must not drop the providers they configured. Overwriting the file
// would leave the CLI with no provider at all, and every turn would fail.
func TestWriteConfigKeepsTheOperatorsProviders(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := map[string]any{
		"provider": map[string]any{
			"mock": map[string]any{
				"npm":     "@ai-sdk/openai-compatible",
				"name":    "Mock",
				"options": map[string]any{"baseURL": "http://127.0.0.1:9/v1", "apiKey": "sk-test"},
				"models":  map[string]any{"mock-model": map[string]any{"name": "Mock Model"}},
			},
		},
		"model": "mock/mock-model",
	}
	raw, _ := json.Marshal(operator)
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := writeConfig(home, ConfigOptions{ToolServerURL: "http://127.0.0.1:1234/mcp"}); err != nil {
		t.Fatal(err)
	}
	merged, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["provider"]; !ok {
		t.Errorf("the operator's providers were dropped: %s", merged)
	}
	if got["model"] != "mock/mock-model" {
		t.Errorf("the operator's default model was dropped: %s", merged)
	}
	if _, ok := got["permissions"]; !ok {
		t.Errorf("the gateway's permission ruleset is missing: %s", merged)
	}
}

// The isolated home is where the CLI reads its configuration from, and where
// the gateway writes it. A CLI that looked elsewhere would read the host's
// configuration and ignore the gateway's ruleset.
func TestConfigDirMatchesTheCLIsConfigHome(t *testing.T) {
	home := t.TempDir()
	cmd := buildCommand(context.Background(), "opencode", home, TurnOptions{})
	var configHome string
	for _, entry := range cmd.Env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == "XDG_CONFIG_HOME" {
			configHome = v
		}
	}
	if configHome == "" {
		t.Fatal("the command does not set XDG_CONFIG_HOME")
	}
	// The CLI reads <XDG_CONFIG_HOME>/opencode/opencode.json, so the file the
	// gateway writes has to be exactly that one.
	want := filepath.Join(configHome, "opencode", "opencode.json")
	if got := configPath(home); got != want {
		t.Errorf("the CLI would read %q, the gateway writes %q", want, got)
	}
}

// The CLI must run with the host's OpenCode configuration and credentials
// removed, or a turn would inherit the operator's own providers and keys.
func TestBuildCommandIsolatesEnv(t *testing.T) {
	t.Setenv("HOME", "/host/home")
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
	t.Setenv("OPENCODE_API_KEY", "secret")

	home := t.TempDir()
	cmd := buildCommand(context.Background(), "opencode", home, TurnOptions{})

	var homes, configs, keys []string
	for _, entry := range cmd.Env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch k {
		case "HOME":
			homes = append(homes, v)
		case "OPENCODE_CONFIG_CONTENT":
			configs = append(configs, v)
		case "OPENCODE_API_KEY":
			keys = append(keys, v)
		}
	}
	if len(homes) != 1 || homes[0] != home {
		t.Errorf("HOME entries = %v, want single [%q]", homes, home)
	}
	if len(configs) != 0 {
		t.Errorf("OPENCODE_CONFIG_CONTENT leaked into the subprocess env: %v", configs)
	}
	if len(keys) != 0 {
		t.Errorf("OPENCODE_API_KEY leaked into the subprocess env: %v", keys)
	}
}

func TestClassifyError(t *testing.T) {
	cases := []struct {
		err  error
		want error
	}{
		{errors.New("401 unauthorized"), ErrAuth},
		{errors.New("Free usage limit reached"), ErrQuota},
		{errors.New("429 rate limit"), ErrQuota},
		{errors.New("account disabled by policy"), ErrPolicy},
	}
	for _, tc := range cases {
		got := classifyError(tc.err)
		if !errors.Is(got, tc.want) {
			t.Errorf("classifyError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
