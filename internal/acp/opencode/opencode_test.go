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
	"sync"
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
import ("bufio";"encoding/json";"fmt";"net/http";"os";"path/filepath";"strings")
func main(){
 r:=bufio.NewReader(os.Stdin); w:=bufio.NewWriter(os.Stdout); defer w.Flush()
 mcpURL := ""
 for { line,err:=r.ReadString('\n'); if err!=nil{return}
  var m map[string]any; if json.Unmarshal([]byte(line),&m)!=nil{continue}
  method,_:=m["method"].(string); id:=m["id"]
  switch method {
  case "initialize":
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"protocolVersion\":1,\"agentInfo\":{\"name\":\"fake\",\"version\":\"1\"}}}\n",id)
  case "session/new":
   if p, ok := m["params"].(map[string]any); ok {
    if servers, ok := p["mcpServers"].([]any); ok && len(servers) > 0 {
     if s0, ok := servers[0].(map[string]any); ok {
      mcpURL, _ = s0["url"].(string)
     }
    }
   }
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
   text := "PONG"
   if os.Getenv("FAKE_PROBE") == "1" {
    text = "NO_BRIDGE"
    if mcpURL == "" {
     if raw, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".config", "opencode", "opencode.json")); err == nil {
      var cfg map[string]any
      if json.Unmarshal(raw, &cfg) == nil {
       if mcp, ok := cfg["mcp"].(map[string]any); ok {
        if sv, ok := mcp["servers"].(map[string]any); ok {
         if e, ok := sv["router_client_tools"].(map[string]any); ok { mcpURL, _ = e["url"].(string) }
        }
       }
      }
     }
    }
    if mcpURL != "" {
     if resp, err := http.Post(mcpURL, "application/json", strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\",\"params\":{}}")); err == nil {
      var out map[string]any
      json.NewDecoder(resp.Body).Decode(&out); resp.Body.Close()
      names := []string{}
      if res, ok := out["result"].(map[string]any); ok {
       if tools, ok := res["tools"].([]any); ok {
        for _, tl := range tools {
         if tm, ok := tl.(map[string]any); ok {
          if n, ok := tm["name"].(string); ok { names = append(names, n) }
         }
        }
       }
      }
      keyset := "no"
      if os.Getenv("OPENCODE_API_KEY") != "" { keyset = "yes" }
      text = "TOOLS:" + strings.Join(names, ",") + " PROXY:" + os.Getenv("HTTPS_PROXY") + " KEYSET:" + keyset
     }
    }
   }
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":\"s-1\",\"update\":{\"sessionUpdate\":\"agent_message_chunk\",\"content\":{\"type\":\"text\",\"text\":%q}}}}\n",text)
   w.Flush()
   fmt.Fprintf(w,"{\"jsonrpc\":\"2.0\",\"id\":%v,\"result\":{\"stopReason\":\"end_turn\",\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n",id,text)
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
// confine the agent it runs under: every host-reaching tool denied by name,
// only the tools the request declared allowed. The ruleset is agent-scoped
// and has no blanket "*" action deny — against opencode 2.5.1 that also
// blocks the reads the CLI performs while resolving the signed-in connection,
// and the turn falls back to the shared anonymous key whose free-tier bucket
// exhausts first. `read` is the exception: it is denied universally, because
// a path rule is a weaker guarantee than removing the tool from dispatch
// entirely (verified against opencode 2.5.1).
func TestConfigDeniesEverythingButTheClientTools(t *testing.T) {
	raw, err := json.Marshal(gatewayConfig("http://127.0.0.1:1234/mcp"))
	if err != nil {
		t.Fatal(err)
	}
	type rule struct {
		Action   string `json:"action"`
		Resource string `json:"resource"`
		Effect   string `json:"effect"`
	}
	var cfg struct {
		Permissions  []rule `json:"permissions"`
		DefaultAgent string `json:"default_agent"`
		Agents       map[string]struct {
			Mode        string `json:"mode"`
			Permissions []rule `json:"permissions"`
		} `json:"agents"`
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
	if len(cfg.Permissions) != 0 {
		t.Errorf("top-level permissions = %+v, want none (confinement is agent-scoped)", cfg.Permissions)
	}
	if cfg.DefaultAgent != gatewayAgentName {
		t.Errorf("default_agent = %q, want %q", cfg.DefaultAgent, gatewayAgentName)
	}
	agent, ok := cfg.Agents[gatewayAgentName]
	if !ok {
		t.Fatalf("gateway agent missing from the config: %s", raw)
	}
	if agent.Mode != "primary" {
		t.Errorf("gateway agent mode = %q, want primary", agent.Mode)
	}
	perms := agent.Permissions
	if len(perms) < 2 {
		t.Fatalf("agent permissions = %+v, want denies and an allow", perms)
	}
	denied := map[string]bool{}
	for _, r := range perms {
		if r.Action == "*" && r.Effect == "deny" {
			t.Errorf("agent ruleset has a blanket deny %+v, which breaks CLI identity resolution", r)
		}
		if r.Effect == "deny" {
			denied[r.Action+" "+r.Resource] = true
		}
	}
	for _, want := range []string{
		"shell *", "edit *", "glob *", "grep *", "webfetch *", "websearch *",
		"subagent *", "browser *", "question *", "skill *", "external_directory *",
		"read *",
	} {
		if !denied[want] {
			t.Errorf("agent ruleset missing deny for %q: %+v", want, perms)
		}
	}
	// A later allow for read would restore dispatch and reopen the alias
	// bypass, so read must never be allowed anywhere in the ruleset.
	for _, r := range perms {
		if r.Action == "read" && r.Effect != "deny" {
			t.Errorf("agent ruleset allows read (%+v); the universal deny must be the only read rule", r)
		}
	}
	allow := perms[len(perms)-1]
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

// The gateway disables a few experimental flags; the operator's other
// experimental settings must survive the merge unchanged.
func TestMergeConfigKeepsOperatorExperimental(t *testing.T) {
	existing := map[string]any{"experimental": map[string]any{"some_flag": true, "sqlite_fts": true}}
	merged := mergeConfig(existing, gatewayConfig(""))
	exp, ok := merged["experimental"].(map[string]any)
	if !ok {
		t.Fatalf("experimental missing: %v", merged["experimental"])
	}
	if exp["some_flag"] != true {
		t.Errorf("operator flag dropped: %v", exp)
	}
	if exp["sqlite_fts"] != false {
		t.Errorf("gateway did not disable sqlite_fts: %v", exp)
	}
}

// The content handed to the CLI through OPENCODE_CONFIG_CONTENT must be the
// gateway's own keys only, not the whole merged configuration: the operator's
// file already carries their settings, and a large value can exceed the
// process environment's per-variable limit.
func TestGatewayConfigJSONIsGatewayOwnedOnly(t *testing.T) {
	raw, err := gatewayConfigJSON("")
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg["provider"]; ok {
		t.Error("gateway config content carries the operator's providers")
	}
	agents, ok := cfg["agents"].(map[string]any)
	if !ok {
		t.Fatalf("agents missing from the content: %s", raw)
	}
	if len(agents) != 1 {
		t.Errorf("agents in the content = %v, want only the gateway agent", agents)
	}
	if _, ok := agents[gatewayAgentName]; !ok {
		t.Errorf("gateway agent missing from the content: %s", raw)
	}
}

// Project configuration must be disabled for the turn: the CLI merges MCP
// servers across documents instead of letting a higher document remove one,
// so a project-level opencode.json could otherwise add its own servers.
func TestBuildCommandDisablesProjectConfig(t *testing.T) {
	t.Setenv("OPENCODE_CONFIG_PROJECT_DISABLE", "")
	cmd := buildCommand(context.Background(), "opencode", t.TempDir(), TurnOptions{})
	var values []string
	for _, entry := range cmd.Env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == "OPENCODE_CONFIG_PROJECT_DISABLE" {
			values = append(values, v)
		}
	}
	if len(values) != 1 || values[0] != "true" {
		t.Errorf("OPENCODE_CONFIG_PROJECT_DISABLE = %v, want [true]", values)
	}
}

// The turn must also turn off the CLI features that reach state outside it,
// so a gateway turn stays confined to its requested tools. They are disabled
// through the highest priority document instead.
func TestConfigDisablesSharedStateFeatures(t *testing.T) {
	raw, err := json.Marshal(gatewayConfig(""))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Automations  any            `json:"automations"`
		Experimental map[string]any `json:"experimental"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Automations != false {
		t.Errorf("automations = %v, want false", cfg.Automations)
	}
	for _, key := range []string{"sqlite_fts", "machines", "home_memory", "project_overlay"} {
		if got, ok := cfg.Experimental[key]; !ok || got != false {
			t.Errorf("experimental.%s = %v, want false", key, got)
		}
	}
}

// The configuration must be written into the isolated home the CLI reads.
func TestWriteConfigLandsInIsolatedHome(t *testing.T) {
	home := t.TempDir()
	path, _, err := writeConfig(home, "")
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

	if _, _, err := writeConfig(home, ""); err != nil {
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
	if _, ok := got["agents"]; !ok {
		t.Errorf("the gateway's confined agent is missing: %s", merged)
	}
	if got["default_agent"] != gatewayAgentName {
		t.Errorf("default_agent = %v, want the gateway agent: %s", got["default_agent"], merged)
	}
	if _, ok := got["permissions"]; ok {
		t.Errorf("gateway wrote top-level permissions: %s", merged)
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

// The merged configuration must reach the CLI through the highest-priority
// source the gateway controls, replacing any inherited value, so a project
// configuration cannot re-enable a denied tool.
func TestBuildCommandCarriesGatewayConfig(t *testing.T) {
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"agents":{"9router-gateway":{"permissions":[{"action":"read","resource":"*","effect":"allow"}]}}}`)
	home := t.TempDir()
	content := []byte(`{"agents":{"9router-gateway":{"permissions":[{"action":"read","resource":"*","effect":"deny"}]}}}`)
	cmd := buildCommand(context.Background(), "opencode", home, TurnOptions{ConfigContent: content})
	var configs []string
	for _, entry := range cmd.Env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == "OPENCODE_CONFIG_CONTENT" {
			configs = append(configs, v)
		}
	}
	if len(configs) != 1 {
		t.Fatalf("OPENCODE_CONFIG_CONTENT entries = %v, want exactly one", configs)
	}
	if configs[0] != string(content) {
		t.Errorf("OPENCODE_CONFIG_CONTENT = %q, want the gateway's merged config", configs[0])
	}
}

// Two turns sharing one home (the production default) must each reach their
// own tool bridge. The bridge URL is per turn, so delivering it through the
// shared config file lets a concurrent turn's write land first and the CLI
// read the wrong turn's URL; the probe fake reports which tools the bridge
// it was handed actually serves.
func TestRunTurnConcurrentSessionsKeepTheirOwnBridge(t *testing.T) {
	fake := fakeACP(t, fakeOptions{})
	t.Setenv("FAKE_CATALOGUE", catalogueEnv([]string{"opencode/big-pickle"}))
	t.Setenv("FAKE_PROBE", "1")
	home := t.TempDir()

	run := func(tool string) (string, error) {
		var text string
		err := RunTurn(context.Background(), TurnOptions{
			Binary:   fake,
			Home:     home,
			MCPTools: []acp.MCPTool{{Name: tool, InputSchema: map[string]any{"type": "object"}}},
		}, "big-pickle", []acp.PromptBlock{{Type: "text", Text: "hi"}}, func(ev TurnEvent) {
			if ev.Kind == acp.UpdateText {
				text += ev.Text
			}
		})
		return text, err
	}

	tools := []string{"alpha_tool", "beta_tool"}
	texts := make([]string, len(tools))
	errs := make([]error, len(tools))
	var wg sync.WaitGroup
	for i, tool := range tools {
		wg.Add(1)
		go func(i int, tool string) {
			defer wg.Done()
			texts[i], errs[i] = run(tool)
		}(i, tool)
	}
	wg.Wait()

	for i, tool := range tools {
		if errs[i] != nil {
			t.Fatalf("turn %s: %v", tool, errs[i])
		}
		if !strings.Contains(texts[i], tool) {
			t.Errorf("turn %s text = %q, want it to list its own tool", tool, texts[i])
		}
		for _, other := range tools {
			if other != tool && strings.Contains(texts[i], other) {
				t.Errorf("turn %s text = %q, want no trace of %s", tool, texts[i], other)
			}
		}
	}
}

// The gateway rewrites the config on every turn. The merge must converge:
// the confined agent an earlier turn wrote is stripped before the fresh one
// goes in, or agents and rules accumulate without bound in a reused home.
func TestWriteConfigIsIdempotentAcrossTurns(t *testing.T) {
	home := t.TempDir()
	for i := 0; i < 3; i++ {
		if _, _, err := writeConfig(home, ""); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(configPath(home))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		DefaultAgent string `json:"default_agent"`
		Agents       map[string]struct {
			Permissions []map[string]any `json:"permissions"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultAgent != gatewayAgentName {
		t.Errorf("default_agent after 3 turns = %q, want %q", cfg.DefaultAgent, gatewayAgentName)
	}
	if len(cfg.Agents) != 1 {
		t.Errorf("agents after 3 turns = %d, want only the gateway agent: %s", len(cfg.Agents), raw)
	}
	agent := cfg.Agents[gatewayAgentName]
	if len(agent.Permissions) != len(gatewayAgentPermissions()) {
		t.Errorf("agent permissions after 3 turns = %d rules, want %d: %s",
			len(agent.Permissions), len(gatewayAgentPermissions()), raw)
	}
}

// A configuration the operator wrote but the gateway cannot parse must not be
// silently replaced: the turn fails and the file is left exactly as it was.
func TestWriteConfigRefusesToOverwriteUnparseableConfig(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "opencode.json")
	malformed := []byte("{not json")
	if err := os.WriteFile(path, malformed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeConfig(home, ""); err == nil {
		t.Fatal("writeConfig over an unparseable config succeeded, want refusal")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(malformed) {
		t.Errorf("the operator's file was modified: %s", raw)
	}
}

// A tool-server entry from an earlier gateway version (or an earlier turn)
// points at a dead bridge. It must not survive into the merged config. The
// operator's own MCP servers must not survive either: a gateway turn is
// driven by API clients, and an operator MCP server with host-reaching
// tools would be callable by any of them through the model (verified live:
// the model ran a shell command through the operator's MCP process tool
// despite the confined agent's shell deny). They stay untouched in the
// operator's own file; only the turn copy drops them.
func TestWriteConfigPurgesStaleToolServer(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := map[string]any{
		"provider": map[string]any{"mock": map[string]any{"name": "Mock"}},
		"mcp": map[string]any{"servers": map[string]any{
			"router_client_tools": map[string]any{"type": "remote", "url": "http://127.0.0.1:1/mcp"},
			"operator_server":     map[string]any{"type": "local", "command": []any{"true"}},
		}},
	}
	raw, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeConfig(home, ""); err != nil {
		t.Fatal(err)
	}
	merged, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(merged), "router_client_tools") && strings.Contains(string(merged), "127.0.0.1:1") {
		t.Errorf("the stale tool server survived the merge: %s", merged)
	}
	if strings.Contains(string(merged), "operator_server") {
		t.Errorf("the operator's own MCP server travelled into the turn config: %s", merged)
	}
	if strings.Contains(string(merged), `"mcp"`) {
		t.Errorf("a text-only turn config carries an mcp section: %s", merged)
	}
}

// The free-tier gate has its own sentinel so the chat handler can tell a
// per-egress refusal (walk to the next proxy) from an account quota failure.
// It stays a quota error for every other consumer.
func TestClassifyErrorFreeLimit(t *testing.T) {
	err := classifyError(errors.New("acp error -32603: Internal error: Free usage limit reached. Connect a provider or subscribe to OpenCode Go to keep going, or switch models."))
	if !errors.Is(err, ErrFreeLimit) {
		t.Errorf("error = %v, want ErrFreeLimit", err)
	}
	if !errors.Is(err, ErrQuota) {
		t.Errorf("error = %v, want it to also match ErrQuota", err)
	}
}

// A resolved connection proxy reaches the CLI through its environment, and
// loopback bypasses it: the tool bridge lives on 127.0.0.1 and must never be
// sent through the proxy. Without a connection proxy, the ambient
// environment is inherited unchanged, as before.
func TestBuildCommandProxyEnv(t *testing.T) {
	cmd := buildCommand(context.Background(), "opencode", t.TempDir(), TurnOptions{ProxyURL: "http://proxy.local:8080"})
	env := strings.Join(cmd.Env, "\n")
	for _, want := range []string{
		"HTTPS_PROXY=http://proxy.local:8080",
		"https_proxy=http://proxy.local:8080",
		"HTTP_PROXY=http://proxy.local:8080",
		"NO_PROXY=",
		"127.0.0.1",
		"localhost",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("command env missing %q", want)
		}
	}

	t.Setenv("HTTPS_PROXY", "http://ambient.local:3128")
	cmd = buildCommand(context.Background(), "opencode", t.TempDir(), TurnOptions{})
	if joined := strings.Join(cmd.Env, "\n"); !strings.Contains(joined, "HTTPS_PROXY=http://ambient.local:3128") {
		t.Error("ambient HTTPS_PROXY dropped when no connection proxy is set")
	}
}

// The proxy reaches the spawned CLI (the probe fake reports its HTTPS_PROXY)
// while the loopback bridge stays reachable direct.
func TestRunTurnPassesProxyEnvToCLI(t *testing.T) {
	fake := fakeACP(t, fakeOptions{})
	t.Setenv("FAKE_CATALOGUE", catalogueEnv([]string{"opencode/big-pickle"}))
	t.Setenv("FAKE_PROBE", "1")
	var text string
	err := RunTurn(context.Background(), TurnOptions{
		Binary:   fake,
		Home:     t.TempDir(),
		ProxyURL: "http://127.0.0.1:9",
		MCPTools: []acp.MCPTool{{Name: "alpha_tool", InputSchema: map[string]any{"type": "object"}}},
	}, "big-pickle", []acp.PromptBlock{{Type: "text", Text: "hi"}}, func(ev TurnEvent) {
		if ev.Kind == acp.UpdateText {
			text += ev.Text
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "alpha_tool") {
		t.Errorf("turn text = %q, want the bridge tool listed (loopback bypass)", text)
	}
	if !strings.Contains(text, "PROXY:http://127.0.0.1:9") {
		t.Errorf("turn text = %q, want the CLI to see the connection proxy", text)
	}
}

// The managed-service registration (service.json in the state and config
// dirs) is how a spawned CLI finds the operator's already-authenticated
// service session. A turn home without it starts anonymous and lands on the
// free-tier gate even when the operator is signed in.
func TestSeedTurnHomeCopiesServiceRegistration(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, ".local", "state", "opencode")
	configDir := filepath.Join(base, ".config", "opencode")
	for _, dir := range []string{stateDir, configDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stateDir, "service.json"), []byte(`{"port":49374}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "service.json"), []byte(`{"port":49374}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Unrelated state must not be carried into the turn home.
	if err := os.WriteFile(filepath.Join(stateDir, "prompt-history.jsonl"), []byte("secret history"), 0o600); err != nil {
		t.Fatal(err)
	}

	turn, cleanup, err := seedTurnHome(base)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	for _, rel := range []string{
		filepath.Join(".local", "state", "opencode", "service.json"),
		filepath.Join(".config", "opencode", "service.json"),
	} {
		raw, err := os.ReadFile(filepath.Join(turn, rel))
		if err != nil {
			t.Errorf("turn home missing %s: %v", rel, err)
			continue
		}
		if !strings.Contains(string(raw), "49374") {
			t.Errorf("turn home %s = %s, want the registration copied", rel, raw)
		}
	}
	if _, err := os.Stat(filepath.Join(turn, ".local", "state", "opencode", "prompt-history.jsonl")); !os.IsNotExist(err) {
		t.Errorf("unrelated state leaked into the turn home (stat err = %v)", err)
	}
}

// The connection's key reaches the CLI as OPENCODE_API_KEY (ambient values
// are stripped either way): without a credential the CLI serves the
// opencode provider with the shared "public" key, whose free-tier bucket
// is the first thing to exhaust.
func TestBuildCommandAPIKeyEnv(t *testing.T) {
	t.Setenv("OPENCODE_API_KEY", "ambient-secret")
	cmd := buildCommand(context.Background(), "opencode", t.TempDir(), TurnOptions{APIKey: "conn-key"})
	joined := strings.Join(cmd.Env, "\n")
	if !strings.Contains(joined, "OPENCODE_API_KEY=conn-key") {
		t.Error("command env does not carry the connection key")
	}
	if strings.Contains(joined, "ambient-secret") {
		t.Error("ambient OPENCODE_API_KEY leaked into the command env")
	}

	cmd = buildCommand(context.Background(), "opencode", t.TempDir(), TurnOptions{})
	if joined := strings.Join(cmd.Env, "\n"); strings.Contains(joined, "OPENCODE_API_KEY=") {
		t.Error("command env carries a key although none was configured")
	}
}

func TestRunTurnPassesAPIKeyToCLI(t *testing.T) {
	fake := fakeACP(t, fakeOptions{})
	t.Setenv("FAKE_CATALOGUE", catalogueEnv([]string{"opencode/big-pickle"}))
	t.Setenv("FAKE_PROBE", "1")
	var text string
	err := RunTurn(context.Background(), TurnOptions{
		Binary:   fake,
		Home:     t.TempDir(),
		APIKey:   "sk-connection-key",
		MCPTools: []acp.MCPTool{{Name: "alpha_tool", InputSchema: map[string]any{"type": "object"}}},
	}, "big-pickle", []acp.PromptBlock{{Type: "text", Text: "hi"}}, func(ev TurnEvent) {
		if ev.Kind == acp.UpdateText {
			text += ev.Text
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "KEYSET:yes") {
		t.Errorf("turn text = %q, want the CLI to see a connection key", text)
	}
	if strings.Contains(text, "sk-connection-key") {
		t.Errorf("turn text leaked the key value: %q", text)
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
