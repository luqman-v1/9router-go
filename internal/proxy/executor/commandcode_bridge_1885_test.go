package executor

import (
	json "encoding/json/v2"
	"testing"
)

func commandcodeToolResultBlock(t *testing.T, params map[string]any, msgIdx int) map[string]any {
	t.Helper()
	msgs, _ := params["messages"].([]any)
	if msgIdx >= len(msgs) {
		t.Fatalf("message %d missing: %#v", msgIdx, params["messages"])
	}
	msg, _ := msgs[msgIdx].(map[string]any)
	blocks, _ := msg["content"].([]any)
	if len(blocks) == 0 {
		t.Fatalf("message %d has no content blocks: %#v", msgIdx, msg)
	}
	block, _ := blocks[0].(map[string]any)
	return block
}

// The standard OpenAI SDK and Claude Code omit the tool name on the role:"tool"
// turn; the assistant turn's tool_calls id carries it. Upstream
// decolua/9router@b114fa9f (CLI v1.88.5) collects that pass first and falls back
// to the literal "unknown" — an empty toolName crashes the provider.
func TestCommandcodeToolNameFromAssistantToolCalls(t *testing.T) {
	params := commandcodeParamsForTest(t, `{"model":"z-ai/glm-5.3-flash","messages":[
		{"role":"user","content":"weather?"},
		{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Nairobi\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"24C sunny"}
	]}`)
	block := commandcodeToolResultBlock(t, params, 2)
	if got := block["toolName"]; got != "get_weather" {
		t.Errorf("toolName = %v, want get_weather resolved from the assistant tool_calls", got)
	}
	output, _ := block["output"].(map[string]any)
	if got := output["type"]; got != "text" {
		t.Errorf("output type = %v, want text", got)
	}
}

func TestCommandcodeToolNameUnknownFallback(t *testing.T) {
	params := commandcodeParamsForTest(t, `{"model":"z-ai/glm-5.3-flash","messages":[
		{"role":"user","content":"go"},
		{"role":"tool","tool_call_id":"call_missing","content":"done"}
	]}`)
	block := commandcodeToolResultBlock(t, params, 1)
	if got := block["toolName"]; got != "unknown" {
		t.Errorf("toolName = %v, want unknown", got)
	}
}

// A failed tool execution is carried as {type:"error-text"} on the CLI v1.88.5
// wire (upstream decolua/9router@b114fa9f); both spellings a client writes are
// honoured: the is_error flag and the status:"error" marker.
func TestCommandcodeFailedToolResultIsErrorText(t *testing.T) {
	for _, tt := range []struct {
		name     string
		toolTurn string
		want     string
	}{
		{
			name:     "is_error bool",
			toolTurn: `{"role":"tool","tool_call_id":"call_1","name":"ls","is_error":true,"content":"EACCES"}`,
			want:     "error-text",
		},
		{
			name:     "is_error string",
			toolTurn: `{"role":"tool","tool_call_id":"call_1","name":"ls","is_error":"true","content":"EACCES"}`,
			want:     "error-text",
		},
		{
			name:     "status error",
			toolTurn: `{"role":"tool","tool_call_id":"call_1","name":"ls","status":"error","content":"EACCES"}`,
			want:     "error-text",
		},
		{
			name:     "clean turn stays text",
			toolTurn: `{"role":"tool","tool_call_id":"call_1","name":"ls","is_error":false,"status":"success","content":"a.txt"}`,
			want:     "text",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			params := commandcodeParamsForTest(t, `{"model":"z-ai/glm-5.3-flash","messages":[`+tt.toolTurn+`]}`)
			block := commandcodeToolResultBlock(t, params, 0)
			output, _ := block["output"].(map[string]any)
			if got := output["type"]; got != tt.want {
				t.Errorf("output type = %v, want %v", got, tt.want)
			}
		})
	}
}

// Unparseable tool arguments are rescued as {raw: s} and a scalar-parseable
// string as {value: parsed} (upstream decolua/9router@b114fa9f, CLI v1.88.5):
// clearing them to {} loses the agent's payload.
func TestCommandcodeToolArgumentsRescue(t *testing.T) {
	for _, tt := range []struct {
		name string
		args string
		want string // marshalled want, compared as parsed JSON
	}{
		{name: "unparseable string rescued raw", args: `"not json {"`, want: `{"raw":"not json {"}`},
		{name: "scalar string rescued as value", args: `"42"`, want: `{"value":42}`},
		{name: "object passes through", args: `"{\"city\":\"Nairobi\"}"`, want: `{"city":"Nairobi"}`},
		{name: "array passes through", args: `"[1,2]"`, want: `[1,2]`},
		{name: "blank string stays empty object", args: `"   "`, want: `{}`},
		{name: "null stays empty object", args: `null`, want: `{}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			params := commandcodeParamsForTest(t, `{"model":"z-ai/glm-5.3-flash","messages":[
				{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"ls","arguments":`+tt.args+`}}]}
			]}`)
			// The assistant's first content block is the tool-call.
			msgs, _ := params["messages"].([]any)
			msg, _ := msgs[0].(map[string]any)
			blocks, _ := msg["content"].([]any)
			if len(blocks) == 0 {
				t.Fatalf("assistant message has no content blocks: %#v", msg)
			}
			call, _ := blocks[0].(map[string]any)
			got, err := json.Marshal(call["input"])
			if err != nil {
				t.Fatalf("marshal input: %v", err)
			}
			if normalizeJSON(t, got) != normalizeJSON(t, []byte(tt.want)) {
				t.Errorf("input = %s, want %s", got, tt.want)
			}
		})
	}
}

// The OpenAI Responses shape writes the arguments at the top level as "input";
// function.arguments is read first, and the top-level input is the fallback
// (upstream decolua/9router@b114fa9f).
func TestCommandcodeToolCallInputFallback(t *testing.T) {
	params := commandcodeParamsForTest(t, `{"model":"z-ai/glm-5.3-flash","messages":[
		{"role":"assistant","tool_calls":[{"id":"call_1","name":"ls","input":"{\"path\":\".\"}"}]}
	]}`)
	msgs, _ := params["messages"].([]any)
	msg, _ := msgs[0].(map[string]any)
	blocks, _ := msg["content"].([]any)
	call, _ := blocks[0].(map[string]any)
	got, _ := json.Marshal(call["input"])
	if normalizeJSON(t, got) != normalizeJSON(t, []byte(`{"path":"."}`)) {
		t.Errorf("input = %s, want {\"path\":\".\"} from the top-level input fallback", got)
	}
	if call["toolName"] != "ls" {
		t.Errorf("toolName = %v, want ls from the top-level name fallback", call["toolName"])
	}
}

// The envelope carries memory/taste/skills as null and permissionMode "standard"
// on the CLI v1.88.5 wire (upstream decolua/9router@b114fa9f).
func TestCommandcodeEnvelopeFields(t *testing.T) {
	res, err := buildCommandcodeBody([]byte(`{"model":"z-ai/glm-5.3-flash","messages":[{"role":"user","content":"hi"}]}`), "z-ai/glm-5.3-flash")
	if err != nil {
		t.Fatalf("buildCommandcodeBody: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(res, &payload); err != nil {
		t.Fatalf("parse payload: %v", err)
	}
	for k, want := range map[string]any{"memory": nil, "taste": nil, "skills": nil, "permissionMode": "standard"} {
		v, ok := payload[k]
		if !ok {
			t.Errorf("envelope field %q missing: %#v", k, payload)
			continue
		}
		if v != want {
			t.Errorf("envelope field %q = %#v, want %#v", k, v, want)
		}
	}
}

// Reasoning effort is read from the OpenAI reasoning_effort, the Claude
// output_config.effort, and the nested reasoning.effort, in that precedence,
// and is clamped to the level set the provider accepts (upstream
// decolua/9router@b114fa9f).
func TestCommandcodeEffort(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want any
	}{
		{
			name: "reasoning_effort passes through",
			body: `{"reasoning_effort":"high"}`,
			want: "high",
		},
		{
			name: "output_config effort is the second spelling",
			body: `{"output_config":{"effort":"medium"}}`,
			want: "medium",
		},
		{
			name: "nested reasoning effort is the third spelling",
			body: `{"reasoning":{"effort":"low"}}`,
			want: "low",
		},
		{
			name: "reasoning_effort wins over the other spellings",
			body: `{"reasoning_effort":"high","output_config":{"effort":"low"},"reasoning":{"effort":"off"}}`,
			want: "high",
		},
		{
			name: "auto folds to high",
			body: `{"reasoning_effort":"auto"}`,
			want: "high",
		},
		{
			name: "minimal folds to low",
			body: `{"reasoning_effort":"minimal"}`,
			want: "low",
		},
		{
			name: "a level outside the set is dropped",
			body: `{"reasoning_effort":"banana"}`,
			want: nil,
		},
		{
			name: "a non-string effort is dropped",
			body: `{"reasoning_effort":7}`,
			want: nil,
		},
		{
			name: "an absent effort leaves the field out",
			body: `{"temperature":0.5}`,
			want: nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			level, ok := commandcodeEffort(map[string]any(parseObj(t, tt.body)))
			if !ok {
				if tt.want != nil {
					t.Errorf("commandcodeEffort(%s) = absent, want %v", tt.body, tt.want)
				}
				return
			}
			if level != tt.want {
				t.Errorf("commandcodeEffort(%s) = %q, want %v", tt.body, level, tt.want)
			}
		})
	}
}

// The clamped effort reaches the provider payload through output_config (the
// Claude spelling), which the old whitelist ignored.
func TestBuildCommandcodeBodyEffortFromOutputConfig(t *testing.T) {
	params := commandcodeParamsForTest(t, `{"model":"z-ai/glm-5.3-flash","messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"auto"}}`)
	if got := params["reasoning_effort"]; got != "high" {
		t.Errorf("params.reasoning_effort = %v, want high (auto folded)", got)
	}
}

func parseObj(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	return m
}

func normalizeJSON(t *testing.T, b []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("normalize %s: %v", b, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	return string(out)
}

// Cache reads and writes arrive on the CLI v1.88.5 wire nested under
// inputTokenDetails (upstream decolua/9router@b114fa9f, usage.js commandcode
// extractor). The flat pre-1.88.5 spelling stays readable, and the nested
// spelling wins when both are present.
func TestCommandcodeUsageInputTokenDetails(t *testing.T) {
	for _, tt := range []struct {
		name       string
		usage      map[string]any
		wantCached int
		wantWrite  int
	}{
		{
			name:       "nested cache read",
			usage:      map[string]any{"inputTokens": 100.0, "inputTokenDetails": map[string]any{"cacheReadTokens": 90.0}},
			wantCached: 90,
		},
		{
			name:      "nested cache write",
			usage:     map[string]any{"inputTokens": 100.0, "inputTokenDetails": map[string]any{"cacheWriteTokens": 40.0}},
			wantWrite: 40,
		},
		{
			name: "nested read and write",
			usage: map[string]any{
				"inputTokens":       100.0,
				"inputTokenDetails": map[string]any{"cacheReadTokens": 90.0, "cacheWriteTokens": 40.0},
			},
			wantCached: 90,
			wantWrite:  40,
		},
		{
			name:       "legacy flat spelling stays readable",
			usage:      map[string]any{"inputTokens": 100.0, "cachedInputTokens": 64.0},
			wantCached: 64,
		},
		{
			name: "nested wins over flat",
			usage: map[string]any{
				"inputTokens":       100.0,
				"cachedInputTokens": 64.0,
				"inputTokenDetails": map[string]any{"cacheReadTokens": 90.0},
			},
			wantCached: 90,
		},
		{
			// json/v2 decodes a JSON integer as int, not float64: the
			// reader must accept both spellings.
			name:       "integer-typed counts",
			usage:      map[string]any{"inputTokens": 100, "inputTokenDetails": map[string]any{"cacheReadTokens": 90, "cacheWriteTokens": 40}},
			wantCached: 90,
			wantWrite:  40,
		},
		{
			name:  "no cache fields",
			usage: map[string]any{"inputTokens": 100.0},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := commandcodeUsage(&CommandcodeStreamState{
				ToolIndexByID: map[string]int{},
				Usage:         tt.usage,
			})
			if got := u.GetCachedTokens(); got != tt.wantCached {
				t.Errorf("cached tokens = %d, want %d", got, tt.wantCached)
			}
			if got := u.CacheCreationInputTokens; got != tt.wantWrite {
				t.Errorf("cache-creation tokens = %d, want %d", got, tt.wantWrite)
			}
			if tt.wantCached > 0 && u.PromptTokensDetails == nil {
				t.Error("prompt_tokens_details missing on a cached turn")
			}
		})
	}
}

// The finish chunk carries the nested spelling through to the client-visible
// usage: prompt_tokens_details.cached_tokens and cache_creation_input_tokens.
func TestCommandcodeFinishCarriesInputTokenDetailsUsage(t *testing.T) {
	state := &CommandcodeStreamState{ToolIndexByID: map[string]int{}}
	out := ProcessCommandcodeEvent(map[string]any{
		"type": "finish", "finishReason": "stop",
		"totalUsage": map[string]any{
			"inputTokens":       3033.0,
			"outputTokens":      20.0,
			"inputTokenDetails": map[string]any{"cacheReadTokens": 2944.0, "cacheWriteTokens": 128.0},
		},
	}, "finish", state)
	if len(out) == 0 {
		t.Fatal("no chunk")
	}
	var chunk struct {
		Usage struct {
			PromptTokens             int `json:"prompt_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			PromptTokensDetails      struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(out[0]), &chunk); err != nil {
		t.Fatal(err)
	}
	if chunk.Usage.PromptTokensDetails.CachedTokens != 2944 {
		t.Errorf("cached_tokens = %d, want 2944", chunk.Usage.PromptTokensDetails.CachedTokens)
	}
	if chunk.Usage.CacheCreationInputTokens != 128 {
		t.Errorf("cache_creation_input_tokens = %d, want 128", chunk.Usage.CacheCreationInputTokens)
	}
}
