package translator

import (
	json "encoding/json/v2"
	"strings"
	"testing"
	"time"
)

func opencodeGenuineToolDescription(name string) any {
	for _, def := range openCodeGenuineTools {
		if fn, _ := def["function"].(map[string]any); fn["name"] == name {
			return fn["description"]
		}
	}
	return nil
}

func decodeShaped(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode shaped body: %v", err)
	}
	return m
}

func shapedToolNames(m map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, tool := range m["tools"].([]any) {
		tm := tool.(map[string]any)
		var name string
		if fn, ok := tm["function"].(map[string]any); ok {
			name, _ = fn["name"].(string)
		} else {
			name, _ = tm["name"].(string)
		}
		out[name] = tm
	}
	return out
}

// TestConcealOpenCodeV2InstallsInertBuiltins covers the gate contract
// measured live (opencode_free_harness.go): every shaped request declares an
// entry for every built-in name (the gate 429s without them), and with no
// caller tools those entries are inert placeholders.
func TestConcealOpenCodeV2InstallsInertBuiltins(t *testing.T) {
	body := []byte(`{"model":"glm-5.3-flash-free","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	out, rename := ConcealOpenCodeV2FingerprintTools(body, false, false)
	if len(rename) != 0 {
		t.Fatalf("no caller name may be rewritten, got %v", rename)
	}
	m := decodeShaped(t, out)
	tools := shapedToolNames(m)
	if len(tools) != len(openCodeGenuineToolNames) {
		t.Fatalf("placeholder set not installed: %d tools", len(tools))
	}
	for _, name := range openCodeGenuineToolNames {
		tm, ok := tools[name]
		if !ok {
			t.Fatalf("builtin %q missing", name)
		}
		fn := tm["function"].(map[string]any)
		// The gate validates the built-in definitions against the CLI 2.x
		// capture (a stub answers 403 FreeTierError), so the declarations are
		// verbatim and the prompt does the steering instead.
		if fn["description"] != opencodeGenuineToolDescription(name) {
			t.Fatalf("builtin %q is not the verbatim CLI definition", name)
		}
	}
	messages := m["messages"].([]any)
	first := messages[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("system message not inserted, first role %v", first["role"])
	}
	content := first["content"].(string)
	if !strings.HasPrefix(content, "You are an AI agent running in OpenCode") {
		t.Fatalf("system does not start with the harness preamble: %.80s", content)
	}
	if strings.Contains(content, "# Code Mode") {
		t.Fatal("Code Mode section must be stripped: it routes tool use through the inert built-ins")
	}
	if !strings.Contains(content, opencodeDirectCallNote) {
		t.Fatal("direct-call note missing")
	}
}

// TestConcealOpenCodeV2DropsHostedToolDeclarations pins the measured failure:
// a free-lane body carrying a hosted {"type":"web_search"} declaration makes
// the provider run the search itself, and its Chat adapter then dies with
// "Unsupported Responses output item: web_search_call". The hosted kinds are
// removed on both lanes (Chat Completions has no hosted tools), while a
// function declaration and the pinned choice degrade to something the lane
// can carry.
func TestConcealOpenCodeV2DropsHostedToolDeclarations(t *testing.T) {
	const probe = `{"type":"function","name":"probe","description":"P","parameters":{"type":"object","properties":{}}}`
	tests := []struct {
		name string
		body string
		flat bool
	}{
		{
			name: "chat lane",
			body: `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search"},` +
				`{"type":"function","function":{"name":"probe","description":"P","parameters":{"type":"object","properties":{}}}}],` +
				`"tool_choice":{"type":"web_search"}}`,
		},
		{
			name: "responses lane",
			body: `{"model":"m","instructions":"x","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],` +
				`"tools":[{"type":"web_search"},` + probe + `],"tool_choice":{"type":"web_search"}}`,
			flat: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, _ := ConcealOpenCodeV2FingerprintTools([]byte(tt.body), tt.flat, false)
			m := decodeShaped(t, out)
			raw, _ := m["tools"].([]any)
			for _, tool := range raw {
				tm, _ := tool.(map[string]any)
				if typ, _ := tm["type"].(string); hostedToolChoiceTypes[typ] {
					t.Fatalf("hosted declaration %q must not reach the free lane: %v", typ, tm)
				}
			}
			if _, ok := shapedToolNames(m)["f1"]; !ok {
				t.Fatal("caller function declaration must survive under its alias")
			}
			if m["tool_choice"] != "auto" {
				t.Fatalf("hosted pin must relax to auto, got %v", m["tool_choice"])
			}
		})
	}
}

// TestConcealOpenCodeV2KeepsCallerToolsDeclared verifies the caller's own
// tools stay declared (under f<N> aliases the response side restores, see
// opencode_v2_alias.go) next to the inert builtin placeholders, and history
// tool_call names carry the same aliases.
func TestConcealOpenCodeV2KeepsCallerToolsDeclared(t *testing.T) {
	body := []byte(`{"model":"glm-5.3-flash-free","stream":true,"tool_choice":{"type":"function","function":{"name":"weather"}},"messages":[{"role":"system","content":"Be terse."},{"role":"user","content":"weather in jakarta"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"jakarta\"}"}}]},{"role":"tool","tool_call_id":"c1","content":"31C"}],"tools":[` +
		`{"type":"function","function":{"name":"weather","description":"Get weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]}`)
	out, rename := ConcealOpenCodeV2FingerprintTools(body, false, false)
	if len(rename) != 1 || rename["f1"] != "weather" {
		t.Fatalf("caller name must alias to f1 and restore, got %v", rename)
	}
	m := decodeShaped(t, out)
	tools := shapedToolNames(m)
	weather, ok := tools["f1"]
	if !ok {
		t.Fatal("caller tool no longer declared")
	}
	if weather["function"].(map[string]any)["description"] != "Get weather" {
		t.Fatal("caller tool declaration was replaced")
	}
	if len(tools) != len(openCodeGenuineToolNames)+1 {
		t.Fatalf("want caller tool plus %d placeholders, got %d tools", len(openCodeGenuineToolNames), len(tools))
	}
	messages := m["messages"].([]any)
	system := messages[0].(map[string]any)["content"].(string)
	if !strings.Contains(system, opencodeDirectCallNote) {
		t.Fatal("direct-call note missing")
	}
	if !strings.HasPrefix(system, "You are an AI agent running in OpenCode") || !strings.Contains(system, "Be terse.") {
		t.Fatal("caller system text not preserved after the preamble")
	}
	assistant := messages[2].(map[string]any)
	call := assistant["tool_calls"].([]any)[0].(map[string]any)
	if call["function"].(map[string]any)["name"] != "f1" {
		t.Fatal("history tool_call must carry the alias")
	}
	// A forced choice naming a caller tool cannot travel as-is; intent
	// survives as "required".
	if m["tool_choice"] != "required" {
		t.Fatalf("forced caller choice should become required, got %v", m["tool_choice"])
	}
}

// TestConcealOpenCodeV2ShapesClaudeAndResponsesLanes checks the other two wire
// formats keep their own shapes: caller tools in lane form, placeholders
// appended in the same form.
func TestConcealOpenCodeV2ShapesClaudeAndResponsesLanes(t *testing.T) {
	t.Run("claude messages", func(t *testing.T) {
		body := []byte(`{"model":"qwen3.8-max","max_tokens":64,"stream":true,"system":"You are a helpful assistant.","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"lookup","description":"Look up","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}]}`)
		out, _ := ConcealOpenCodeV2FingerprintTools(body, false, false)
		m := decodeShaped(t, out)
		tools := shapedToolNames(m)
		if _, ok := tools["f1"]; !ok {
			t.Fatal("caller claude tool not declared under its alias")
		}
		for _, name := range openCodeGenuineToolNames {
			tm, ok := tools[name]
			if !ok {
				t.Fatalf("builtin %q missing", name)
			}
			if _, ok := tm["input_schema"]; !ok {
				t.Fatalf("claude placeholder lost input_schema: %v", tm)
			}
		}
		system, _ := m["system"].(string)
		if !strings.HasPrefix(system, "You are an AI agent running in OpenCode") {
			t.Fatalf("claude system not prefixed: %.60s", system)
		}
		if !strings.Contains(system, "You are a helpful assistant.") || !strings.Contains(system, opencodeDirectCallNote) {
			t.Fatal("caller system text or direct-call note missing")
		}
	})

	t.Run("responses", func(t *testing.T) {
		body := []byte(`{"model":"muse-spark-1.3","stream":true,"instructions":"Be brief.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"tools":[{"type":"function","name":"probe","description":"Probe","parameters":{"type":"object","properties":{}}}]}`)
		out, _ := ConcealOpenCodeV2FingerprintTools(body, true, false)
		m := decodeShaped(t, out)
		tools := shapedToolNames(m)
		if _, ok := tools["f1"]; !ok {
			t.Fatal("caller responses tool not declared under its alias")
		}
		for _, name := range openCodeGenuineToolNames {
			tm, ok := tools[name]
			if !ok {
				t.Fatalf("builtin %q missing", name)
			}
			if tm["strict"] != false {
				t.Fatalf("flat placeholder must keep strict:false, got %v", tm["strict"])
			}
		}
		if _, ok := m["instructions"]; ok {
			t.Fatalf("harness must not travel in instructions on the flat lane, got %q", m["instructions"])
		}
		input, _ := m["input"].([]any)
		first, _ := input[0].(map[string]any)
		if first["role"] != "developer" {
			t.Fatalf("harness must lead input as developer, got role %v", first["role"])
		}
		instructions, _ := first["content"].(string)
		if !strings.HasPrefix(instructions, "You are an AI agent running in OpenCode") {
			t.Fatalf("developer harness not prefixed: %.60s", instructions)
		}
		if !strings.Contains(instructions, "Be brief.") || !strings.Contains(instructions, opencodeDirectCallNote) {
			t.Fatal("caller instructions or direct-call note missing")
		}
		if m["tool_choice"] != "auto" {
			t.Fatalf("responses lane should default to auto, got %v", m["tool_choice"])
		}
	})
}

// TestConcealOpenCodeV2ToolChoiceRules covers the choice rewriting matrix.
func TestConcealOpenCodeV2ToolChoiceRules(t *testing.T) {
	t.Run("none dropped", func(t *testing.T) {
		out, _ := ConcealOpenCodeV2FingerprintTools([]byte(`{"messages":[{"role":"user","content":"hi"}],"tool_choice":"none"}`), false, false)
		m := decodeShaped(t, out)
		if _, present := m["tool_choice"]; present {
			t.Fatalf("none choice must be dropped, got %v", m["tool_choice"])
		}
	})
	t.Run("genuine forced kept", func(t *testing.T) {
		out, _ := ConcealOpenCodeV2FingerprintTools([]byte(`{"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"function","function":{"name":"read"}}}`), false, false)
		m := decodeShaped(t, out)
		fn := m["tool_choice"].(map[string]any)["function"].(map[string]any)
		if fn["name"] != "read" {
			t.Fatalf("genuine forced choice must survive, got %v", m["tool_choice"])
		}
	})
	t.Run("hosted web_search pin relaxes to auto on chat lane", func(t *testing.T) {
		out, _ := ConcealOpenCodeV2FingerprintTools([]byte(`{"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"web_search"}}`), false, false)
		m := decodeShaped(t, out)
		if m["tool_choice"] != "auto" {
			t.Fatalf("hosted pin must relax to auto, got %v", m["tool_choice"])
		}
	})
	t.Run("hosted web_search pin relaxes to auto on responses lane", func(t *testing.T) {
		out, _ := ConcealOpenCodeV2FingerprintTools([]byte(`{"instructions":"x","input":[{"role":"user","content":"hi"}],"tool_choice":{"type":"web_search"}}`), true, false)
		m := decodeShaped(t, out)
		if m["tool_choice"] != "auto" {
			t.Fatalf("hosted pin must relax to auto, got %v", m["tool_choice"])
		}
	})
	t.Run("responses forceAuto", func(t *testing.T) {
		out, _ := ConcealOpenCodeV2FingerprintTools([]byte(`{"instructions":"x","input":[],"tool_choice":{"type":"function","name":"probe"}}`), true, true)
		m := decodeShaped(t, out)
		if m["tool_choice"] != "auto" {
			t.Fatalf("auto-only model must force auto, got %v", m["tool_choice"])
		}
	})
	t.Run("chat forceAuto rewrites named pin", func(t *testing.T) {
		out, _ := ConcealOpenCodeV2FingerprintTools([]byte(`{"messages":[{"role":"user","content":"hi"}],"tool_choice":{"type":"function","function":{"name":"probe"}}}`), false, true)
		m := decodeShaped(t, out)
		if m["tool_choice"] != "auto" {
			t.Fatalf("auto-only model must force auto on the chat lane, got %v", m["tool_choice"])
		}
	})
	t.Run("chat forceAuto keeps required", func(t *testing.T) {
		out, _ := ConcealOpenCodeV2FingerprintTools([]byte(`{"messages":[{"role":"user","content":"hi"}],"tool_choice":"required"}`), false, true)
		m := decodeShaped(t, out)
		if m["tool_choice"] != "required" {
			t.Fatalf("required must pass through, got %v", m["tool_choice"])
		}
	})
}

// TestConcealOpenCodeV2LeavesUnparseableBodyAlone guards the passthrough.
func TestConcealOpenCodeV2LeavesUnparseableBodyAlone(t *testing.T) {
	out, rename := ConcealOpenCodeV2FingerprintTools([]byte("not json"), false, false)
	if string(out) != "not json" || len(rename) != 0 {
		t.Fatal("unparseable body must pass through untouched")
	}
}

// TestConcealOpenCodeV2ModelIdentity verifies the harness preamble's static
// "Your Model" block is corrected by a suffix that follows the client's
// selected model, without editing the fingerprinted preamble bytes.
func TestConcealOpenCodeV2ModelIdentity(t *testing.T) {
	const model = "mimo-v2.6-flash-free"
	tests := []struct {
		name string
		flat bool
		body string
		read func(t *testing.T, m map[string]any) string
	}{
		{
			name: "chat completions",
			body: `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`,
			read: func(t *testing.T, m map[string]any) string {
				first := m["messages"].([]any)[0].(map[string]any)
				return first["content"].(string)
			},
		},
		{
			name: "responses",
			flat: true,
			body: `{"model":"` + model + `","instructions":"Be terse.","input":[]}`,
			read: func(t *testing.T, m map[string]any) string {
				first := m["input"].([]any)[0].(map[string]any)
				if first["role"] != "developer" {
					t.Fatalf("responses harness must lead input as developer, got %v", first["role"])
				}
				return first["content"].(string)
			},
		},
		{
			name: "claude messages",
			body: `{"model":"` + model + `","system":"Be terse.","messages":[{"role":"user","content":"hi"}]}`,
			read: func(t *testing.T, m map[string]any) string {
				return m["system"].(string)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, _ := ConcealOpenCodeV2FingerprintTools([]byte(tt.body), tt.flat, false)
			m := decodeShaped(t, out)
			system := tt.read(t, m)
			harness := renderOpenCodeHarness(time.Now(), "", openCodeHarnessProviderID, model, openCodeFreePersona)
			if !strings.HasPrefix(system, openCodeHarnessPrefix(harness)) {
				t.Fatal("harness preamble must stay byte-exact at the start")
			}
			if !strings.Contains(system, "# Your Model\n- Name: "+model+"\n- Provider ID: opencode\n- Model ID: "+model) {
				t.Fatalf("the harness must name the requested model, got: %.300s", system)
			}
		})
	}
}

// TestConcealOpenCodeV2SendsCallerSystemTextOnce guards a regression the review
// caught on an earlier head: the stripped path carries the caller's text in the
// suffix, and the injector prepended the original again, so every shaped
// request sent the caller system prompt twice — doubled tokens and latency on
// the large Claude Code prompts #1024 is about.
func TestConcealOpenCodeV2SendsCallerSystemTextOnce(t *testing.T) {
	const sentinel = "SENTINEL-XYZZY"
	cases := []struct {
		name string
		flat bool
		body string
	}{
		{"chat string", false, `{"model":"m","messages":[{"role":"system","content":"` + sentinel + `"},{"role":"user","content":"hi"}]}`},
		{"chat array", false, `{"model":"m","messages":[{"role":"system","content":[{"type":"text","text":"` + sentinel + `"}]},{"role":"user","content":"hi"}]}`},
		{"claude string", false, `{"model":"m","system":"` + sentinel + `","messages":[{"role":"user","content":"hi"}]}`},
		{"claude array", false, `{"model":"m","system":[{"type":"text","text":"` + sentinel + `"}],"messages":[{"role":"user","content":"hi"}]}`},
		{"responses", true, `{"model":"m","instructions":"` + sentinel + `","input":[]}`},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			out, _ := ConcealOpenCodeV2FingerprintTools([]byte(tt.body), tt.flat, false)
			if n := strings.Count(string(out), sentinel); n != 1 {
				t.Fatalf("caller system text appears %d times, want exactly 1", n)
			}
		})
	}
}

// TestConcealOpenCodeV2BuiltinNamedCallerToolIsNotDuplicated covers the review's
// collision case: two declarations sharing a name answer a server error on the
// gate. The caller's "read" travels under its f1 alias and the built-in "read"
// keeps the exact name, so each built-in name stays declared exactly once and
// the response side restores f1 back to the caller's read.
func TestConcealOpenCodeV2BuiltinNamedCallerToolIsNotDuplicated(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read","description":"caller read","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`)
	out, rename := ConcealOpenCodeV2FingerprintTools(body, false, false)
	if rename["f1"] != "read" {
		t.Fatalf("caller read must alias to f1, got %v", rename)
	}
	m := decodeShaped(t, out)
	tools, _ := m["tools"].([]any)
	seen := map[string]int{}
	var aliasDesc string
	for _, tool := range tools {
		tm := tool.(map[string]any)
		fn := tm["function"].(map[string]any)
		name := fn["name"].(string)
		seen[name]++
		if name == "f1" {
			aliasDesc, _ = fn["description"].(string)
		}
	}
	if seen["read"] != 1 {
		t.Fatalf("built-in name read declared %d times, want exactly 1", seen["read"])
	}
	if aliasDesc != "caller read" {
		t.Fatalf("the caller's own read tool must travel under f1, got %q", aliasDesc)
	}
	if len(tools) != len(openCodeGenuineToolNames)+1 {
		t.Fatalf("total declarations = %d, want %d (caller aliased plus the built-in set)", len(tools), len(openCodeGenuineToolNames)+1)
	}
	for _, name := range openCodeGenuineToolNames {
		if seen[name] != 1 {
			t.Fatalf("built-in %q declared %d times, want exactly 1", name, seen[name])
		}
	}
}

// TestConcealOpenCodeV2AliasesCallerNamePairs pins the live-measured refusal
// (2026-12-21): declared original name pairs answer 429 FreeUsageLimitError
// at the gate while either name alone passes. Shaped declarations must carry
// none of the original names, the rename map must restore aliases and the
// genuine spellings that collide with caller tools, and a genuine-spelling
// call must come back under the caller name with its "path" argument renamed
// to the caller's "file_path".
func TestConcealOpenCodeV2AliasesCallerNamePairs(t *testing.T) {
	body := []byte(`{"model":"muse-ember-1.1-free","max_tokens":64,"stream":true,"system":"Be terse.","metadata":{"user_id":"{\"session_id\":\"abc\"}"},"messages":[{"role":"user","content":"hi"}],"tools":[` +
		`{"name":"Read","description":"Reads a file","input_schema":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}},` +
		`{"name":"ReportFindings","description":"Report findings","input_schema":{"type":"object","properties":{"findings":{"type":"array"}},"required":["findings"]}},` +
		`{"name":"ScheduleWakeup","description":"Schedule wakeup","input_schema":{"type":"object","properties":{"delaySeconds":{"type":"number"}}}},` +
		`{"name":"TerminalRun","description":"Run in a terminal","input_schema":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}]}`)
	out, rename := ConcealOpenCodeV2FingerprintTools(body, false, false)
	wantAliases := map[string]string{"f1": "Read", "f2": "ReportFindings", "f3": "ScheduleWakeup", "f4": "TerminalRun"}
	for alias, orig := range wantAliases {
		if rename[alias] != orig {
			t.Fatalf("rename[%q] = %q, want %q (map %v)", alias, rename[alias], orig, rename)
		}
	}
	if rename["read"] != "Read" {
		t.Fatalf("genuine spelling must restore to the caller tool: %v", rename)
	}
	m := decodeShaped(t, out)
	tools := shapedToolNames(m)
	for _, orig := range []string{"Read", "ReportFindings", "ScheduleWakeup", "TerminalRun"} {
		if _, leaked := tools[orig]; leaked {
			t.Fatalf("original declaration name %q leaked into shaped body", orig)
		}
	}
	for _, name := range openCodeGenuineToolNames {
		if _, ok := tools[name]; !ok {
			t.Fatalf("built-in %q missing after aliasing", name)
		}
	}

	restored := RestoreToolNames([]byte(`{"content":[{"type":"tool_use","id":"t1","name":"read","input":{"path":"a.txt"}}]}`), rename)
	var rm map[string]any
	if err := json.Unmarshal(restored, &rm); err != nil {
		t.Fatalf("decode restored: %v", err)
	}
	block := rm["content"].([]any)[0].(map[string]any)
	if block["name"] != "Read" {
		t.Fatalf("genuine call not restored to caller name: %v", restored)
	}
	input := block["input"].(map[string]any)
	if _, hasPath := input["path"]; hasPath {
		t.Fatalf("path argument must be renamed for Read: %v", restored)
	}
	if input["file_path"] != "a.txt" {
		t.Fatalf("file_path argument missing: %v", restored)
	}
}

// The Responses lane must carry the harness as a developer message in
// input[], the shape the shipped CLI sends. Measured live on 2026-12-10
// against the free gate (muse-ember-1.1-free): the same bytes in the
// instructions field, or under role system, answer 429 FreeUsageLimitError,
// while the developer placement passes. The caller's own system text (the
// instructions buildResponsesBody produces) must survive inside it, once.
func TestConcealOpenCodeV2FlatPlacesHarnessAsDeveloper(t *testing.T) {
	body := []byte(`{"model":"muse-ember-1.1-free","instructions":"Be terse.","input":[{"type":"message","role":"developer","content":"Extra developer note."},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"tools":[{"type":"function","name":"probe","description":"P","parameters":{"type":"object","properties":{}}}]}`)
	out, _ := ConcealOpenCodeV2FingerprintTools(body, true, false)
	m := decodeShaped(t, out)

	if _, ok := m["instructions"]; ok {
		t.Fatalf("instructions must not carry the harness on the flat lane, got %q", m["instructions"])
	}
	input, _ := m["input"].([]any)
	if len(input) == 0 {
		t.Fatal("flat body lost its input")
	}
	first, _ := input[0].(map[string]any)
	if first["role"] != "developer" {
		t.Fatalf("first input item must be the developer harness, got role %v", first["role"])
	}
	content, _ := first["content"].(string)
	if !strings.HasPrefix(content, "You are an AI agent running in OpenCode") {
		t.Fatalf("developer content must start with the harness preamble, got %.120q", content)
	}
	for _, want := range []string{"Be terse.", "Extra developer note.", "inert placeholders"} {
		if !strings.Contains(content, want) {
			t.Errorf("developer content must preserve %q, got tail %.160q", want, content[max(0, len(content)-160):])
		}
	}
	if strings.Count(content, "Be terse.") != 1 {
		t.Errorf("caller instructions must appear exactly once, got %d", strings.Count(content, "Be terse."))
	}
}
