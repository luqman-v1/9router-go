package translator

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

func decodeKiro(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("unmarshal kiro envelope: %v", err)
	}
	return m
}

func TestOpenAIToKiro_BuildsConversationState(t *testing.T) {
	body := []byte(`{"model":"kr/claude-sonnet-4.5","messages":[{"role":"user","content":"hi"}],"max_tokens":1024,"stream":false}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "claude-sonnet-4.5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	m := decodeKiro(t, out)
	if _, ok := m["systemPrompt"]; ok {
		t.Error("top-level systemPrompt must not be present (gateway 400s on it)")
	}
	cs, ok := m["conversationState"].(map[string]any)
	if !ok {
		t.Fatalf("missing conversationState, got keys %v", m)
	}
	if cs["chatTriggerType"] != "MANUAL" {
		t.Errorf("chatTriggerType = %v, want MANUAL", cs["chatTriggerType"])
	}
	if _, ok := cs["conversationId"].(string); !ok {
		t.Error("missing conversationId")
	}
	cur, ok := cs["currentMessage"].(map[string]any)
	if !ok {
		t.Fatal("missing currentMessage")
	}
	uim, ok := cur["userInputMessage"].(map[string]any)
	if !ok {
		t.Fatal("missing currentMessage.userInputMessage")
	}
	if uim["modelId"] != "claude-sonnet-4.5" {
		t.Errorf("modelId = %v, want claude-sonnet-4.5", uim["modelId"])
	}
	if uim["origin"] != "AI_EDITOR" {
		t.Errorf("origin = %v, want AI_EDITOR", uim["origin"])
	}
	content, _ := uim["content"].(string)
	if !strings.Contains(content, "hi") {
		t.Errorf("current content should carry the user text, got %q", content)
	}
	// system/time prefix must be inside the user turn, not top-level.
	if !strings.Contains(content, "[Context: Current time is") {
		t.Errorf("expected time context inside user turn, got %q", content)
	}
	ic, ok := m["inferenceConfig"].(map[string]any)
	if !ok {
		t.Fatal("missing inferenceConfig")
	}
	mt, _ := ic["maxTokens"].(float64)
	if mt != kiroDefaultMaxTokens {
		t.Errorf("maxTokens = %v, want %d", ic["maxTokens"], kiroDefaultMaxTokens)
	}
}

func TestOpenAIToKiro_SystemBecomesInstructionsInUserTurn(t *testing.T) {
	body := []byte(`{"messages":[{"role":"system","content":"You are terse."},{"role":"user","content":"hello"}]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "claude-sonnet-4.5"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := decodeKiro(t, out)
	cs := m["conversationState"].(map[string]any)
	uim := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	content, _ := uim["content"].(string)
	if !strings.Contains(content, "<instructions>") || !strings.Contains(content, "You are terse.") {
		t.Errorf("system prompt must be wrapped in <instructions> inside the user turn, got %q", content)
	}
}

func TestOpenAIToKiro_MultiTurnHistoryAlternates(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"system","content":"sys"},
		{"role":"user","content":"first"},
		{"role":"assistant","content":"answer1"},
		{"role":"user","content":"second"}
	]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := decodeKiro(t, out)
	cs := m["conversationState"].(map[string]any)
	hist, _ := cs["history"].([]any)
	if len(hist) == 0 {
		t.Fatal("expected history turns")
	}
	// The trailing user turn is the current message; history holds earlier turns.
	cur := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	if c, _ := cur["content"].(string); !strings.Contains(c, "second") {
		t.Errorf("current turn should be the last user message, got %q", c)
	}
	// No two adjacent user turns (Kiro requires alternation).
	prevUser := false
	for _, h := range hist {
		turn := h.(map[string]any)
		_, isUser := turn["userInputMessage"]
		if isUser && prevUser {
			t.Error("history has consecutive user turns")
		}
		prevUser = isUser
		if isUser {
			uim := turn["userInputMessage"].(map[string]any)
			if uim["modelId"] != "m" {
				t.Errorf("history user turn modelId = %v, want m", uim["modelId"])
			}
		}
	}
}

func TestOpenAIToKiro_ToolCallsAndResults(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"user","content":"weather?"},
		{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"NYC\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"sunny"}
	]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := decodeKiro(t, out)
	cs := m["conversationState"].(map[string]any)
	hist, _ := cs["history"].([]any)
	found := false
	for _, h := range hist {
		arm, ok := h.(map[string]any)["assistantResponseMessage"].(map[string]any)
		if !ok {
			continue
		}
		uses, _ := arm["toolUses"].([]any)
		if len(uses) == 0 {
			continue
		}
		found = true
		u := uses[0].(map[string]any)
		if u["name"] != "get_weather" || u["toolUseId"] != "call_1" {
			t.Errorf("unexpected toolUse: %v", u)
		}
		input := u["input"].(map[string]any)
		if input["city"] != "NYC" {
			t.Errorf("tool input not parsed from arguments JSON: %v", input)
		}
	}
	if !found {
		t.Error("expected an assistant turn carrying toolUses in history")
	}
	// Current (tool result) user turn carries userInputMessageContext.toolResults.
	cur := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	ctx, _ := cur["userInputMessageContext"].(map[string]any)
	results, _ := ctx["toolResults"].([]any)
	if len(results) != 1 {
		t.Fatalf("expected 1 tool result in current turn, got %v", ctx)
	}
	if results[0].(map[string]any)["toolUseId"] != "call_1" {
		t.Errorf("unexpected tool result: %v", results[0])
	}
}

func TestOpenAIToKiro_ImageBecomesKiroBlock(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[
		{"type":"text","text":"what is this?"},
		{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}
	]}]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := decodeKiro(t, out)
	cs := m["conversationState"].(map[string]any)
	uim := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	imgs, _ := uim["images"].([]any)
	if len(imgs) != 1 {
		t.Fatalf("expected 1 image, got %v", uim["images"])
	}
	img := imgs[0].(map[string]any)
	if img["format"] != "png" {
		t.Errorf("format = %v, want png", img["format"])
	}
	src := img["source"].(map[string]any)
	if src["bytes"] != "AAAA" {
		t.Errorf("source.bytes = %v, want AAAA", src["bytes"])
	}
}

func TestOpenAIToKiro_ProfileArnOnlyWhenProvided(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m", ProfileArn: "arn:aws:codewhisperer:us-east-1:1:profile/p"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if decodeKiro(t, out)["profileArn"] != "arn:aws:codewhisperer:us-east-1:1:profile/p" {
		t.Error("profileArn should be forwarded when provided")
	}

	out2, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := decodeKiro(t, out2)["profileArn"]; ok {
		t.Error("profileArn must be omitted when the caller passes none; the default is resolved by the executor")
	}
}

// A transcript ending on an assistant turn must not lose the tool_result turn
// sitting mid-conversation. Kiro 400s with TOOL_USE_RESULT_MISMATCH when a
// tool_use is not answered by the turn immediately after it.
func TestOpenAIToKiro_TrailingAssistantKeepsToolPairing(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"user","content":"weather?"},
		{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"sunny"},
		{"role":"assistant","content":"all done"}
	]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cs := decodeKiro(t, out)["conversationState"].(map[string]any)

	type turn struct{ uses, results []string }
	var turns []turn
	collect := func(uim, arm map[string]any) turn {
		var tt turn
		if arm != nil {
			uses, _ := arm["toolUses"].([]any)
			for _, u := range uses {
				tt.uses = append(tt.uses, u.(map[string]any)["toolUseId"].(string))
			}
		}
		if uim != nil {
			ctx, _ := uim["userInputMessageContext"].(map[string]any)
			res, _ := ctx["toolResults"].([]any)
			for _, r := range res {
				tt.results = append(tt.results, r.(map[string]any)["toolUseId"].(string))
			}
		}
		return tt
	}
	hist, _ := cs["history"].([]any)
	for _, h := range hist {
		hm := h.(map[string]any)
		uim, _ := hm["userInputMessage"].(map[string]any)
		arm, _ := hm["assistantResponseMessage"].(map[string]any)
		turns = append(turns, collect(uim, arm))
	}
	cur, _ := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	turns = append(turns, collect(cur, nil))

	for i, tt := range turns {
		if len(tt.uses) == 0 {
			continue
		}
		next := map[string]bool{}
		if i+1 < len(turns) {
			for _, id := range turns[i+1].results {
				next[id] = true
			}
		}
		for _, id := range tt.uses {
			if !next[id] {
				t.Errorf("turn %d tool_use %q has no tool_result in the next turn", i, id)
			}
		}
	}
}

// An unanswered tool_use (the call never returned) would otherwise reach Kiro
// as TOOL_USE_RESULT_MISMATCH. It must be answered with an error result.
func TestOpenAIToKiro_UnansweredToolCallGetsErrorResult(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"user","content":"weather?"},
		{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},
		{"role":"user","content":"never mind"}
	]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cs := decodeKiro(t, out)["conversationState"].(map[string]any)
	hist, _ := cs["history"].([]any)
	cur, _ := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	turns := append([]any{}, hist...)
	turns = append(turns, map[string]any{"userInputMessage": cur})

	for i, h := range turns {
		arm, ok := h.(map[string]any)["assistantResponseMessage"].(map[string]any)
		if !ok {
			continue
		}
		uses, _ := arm["toolUses"].([]any)
		if len(uses) == 0 {
			continue
		}
		if i+1 >= len(turns) {
			t.Fatalf("assistant turn with toolUses is the last turn")
		}
		next, _ := turns[i+1].(map[string]any)["userInputMessage"].(map[string]any)
		ctx, _ := next["userInputMessageContext"].(map[string]any)
		res, _ := ctx["toolResults"].([]any)
		if len(res) != len(uses) {
			t.Fatalf("turn %d: %d toolUses but %d results", i, len(uses), len(res))
		}
		if r := res[0].(map[string]any); r["toolUseId"] != "call_1" || r["status"] != "error" {
			t.Errorf("expected error result for call_1, got %v", r)
		}
	}
}

// A toolResult with no matching toolUse, and a toolUse followed by another
// assistant turn, both break Kiro's contract. The repair has to drop the first
// and fill in the second.
func TestRepairKiroToolPairing(t *testing.T) {
	asst := func(content string, uses ...string) map[string]any {
		arm := map[string]any{"content": content}
		if len(uses) > 0 {
			var arr []any
			for _, id := range uses {
				arr = append(arr, map[string]any{"toolUseId": id, "name": "T", "input": map[string]any{}})
			}
			arm["toolUses"] = arr
		}
		return map[string]any{"assistantResponseMessage": arm}
	}
	user := func(content string, results ...string) map[string]any {
		uim := map[string]any{"content": content, "modelId": "m"}
		if len(results) > 0 {
			var arr []any
			for _, id := range results {
				arr = append(arr, map[string]any{"toolUseId": id, "status": "success"})
			}
			uim["userInputMessageContext"] = map[string]any{"toolResults": arr}
		}
		return map[string]any{"userInputMessage": uim}
	}
	resultIDs := func(turn map[string]any) []string {
		ctx, _ := turn["userInputMessage"].(map[string]any)["userInputMessageContext"].(map[string]any)
		arr, _ := ctx["toolResults"].([]any)
		var out []string
		for _, r := range arr {
			out = append(out, r.(map[string]any)["toolUseId"].(string))
		}
		return out
	}

	turns := []map[string]any{
		user("hi"),
		asst("", "a1", "a2"),
		asst("assistant again"), // no user turn in between
		user("thanks", "ghost"), // result that answers nothing
		asst("", "b1"),
		user("ok", "b1", "stray"),
	}
	got := repairKiroToolPairing(turns)

	if len(got) != len(turns)+1 {
		t.Fatalf("expected one inserted user turn, got %d turns", len(got))
	}
	if r := resultIDs(got[2]); len(r) != 2 || r[0] == "" || r[1] == "" {
		t.Fatalf("assistant turn a1/a2 should be followed by two placeholder results, got %v", r)
	}
	if got[2]["userInputMessage"].(map[string]any)["content"] != kiroToolResultsPlaceholder {
		t.Errorf("synthetic turn should carry %q", kiroToolResultsPlaceholder)
	}
	if r := resultIDs(got[4]); len(r) != 0 {
		t.Errorf("a toolResult answering nothing must be dropped, got %v", r)
	}
	if r := resultIDs(got[6]); len(r) != 1 || r[0] != "b1" {
		t.Errorf("stray result must be dropped and b1 kept, got %v", r)
	}
	// The original turns must be untouched where they were already valid.
	if c := got[0]["userInputMessage"].(map[string]any)["content"]; c != "hi" {
		t.Errorf("user content altered: %v", c)
	}
}

func TestOpenAIToKiro_EmptyUserTurnGetsPlaceholder(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":""}]}`)
	out, err := OpenAIToKiro(body, KiroTranslateOptions{Model: "m"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := decodeKiro(t, out)
	cs := m["conversationState"].(map[string]any)
	uim := cs["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	c, _ := uim["content"].(string)
	if !strings.Contains(c, kiroEmptyUserPlaceholder) {
		t.Errorf("empty user turn should get %q placeholder, got %q", kiroEmptyUserPlaceholder, c)
	}
}
