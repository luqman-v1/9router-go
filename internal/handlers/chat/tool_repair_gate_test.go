package chat

import (
	jsonv2 "encoding/json/v2"
	"reflect"
	"strings"
	"testing"

	json "9router/proxy/internal/fastjson"
)

// benchRepairBody builds a realistic twelve-turn OpenAI chat request whose tool
// calls carry their ids, the way a conforming client sends them.
func benchRepairBody(turns int) []byte {
	var b strings.Builder
	b.WriteString(`{"model":"gpt-5.3-codex","stream":true,"max_tokens":2048,`)
	b.WriteString(`"temperature":0.7,"metadata":{"trace_id":"abc-123","tags":["prod","bench"]},`)
	b.WriteString(`"tools":[{"type":"function","function":{"name":"search","description":"Search","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}}],`)
	b.WriteString(`"messages":[`)
	for i := range turns {
		role := "user"
		content := "Explain the difference between two concurrency models in about forty words please"
		if i%2 == 1 {
			role = "assistant"
			content = "calling a tool"
		}
		if i > 0 {
			b.WriteString(",")
		}
		if i%2 == 1 {
			b.WriteString(`{"role":"` + role + `","content":"` + content + `","tool_calls":[{"id":"call_` + string(rune('a'+i%20)) + `","type":"function","function":{"name":"search","arguments":"{\"q\":\"socketFile\"}"}}]}`)
		} else {
			b.WriteString(`{"role":"` + role + `","content":"` + content + `"}`)
		}
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

// BenchmarkRepairOldWay is the path that ran before the gate: decode the whole
// body into a map, walk it, re-marshal. It measured 15,649 B/op and 259 allocs.
func BenchmarkRepairOldWay(b *testing.B) {
	body := benchRepairBody(12)
	b.ReportAllocs()
	for b.Loop() {
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			b.Fatal(err)
		}
		if _, ok := m["messages"]; ok {
			repairToolCallIDsInMap(m)
			if _, err := json.Marshal(m); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkRepairGatedCleanBody is the common case: every tool call carries its
// id, so the gate answers "no repair" and the body passes through untouched. It
// measured 2,041 B/op and 18 allocs — −87% bytes, −93% allocations, −73% time.
func BenchmarkRepairGatedCleanBody(b *testing.B) {
	body := benchRepairBody(12)
	b.ReportAllocs()
	for b.Loop() {
		_ = repairToolCallIDsInJSON(body)
	}
}

// BenchmarkRepairGatedBrokenBody is the case a repair IS needed: the gate's
// decode is spent and the round-trip follows, so it costs more than the old path
// (17,697 B/op and 276 allocs against 15,649 and 259). Stated plainly rather than
// hidden, because a non-conforming client still pays it on every request.
func BenchmarkRepairGatedBrokenBody(b *testing.B) {
	body := []byte(strings.Replace(string(benchRepairBody(12)), `"id":"call_b"`, `"id":""`, 1))
	if !toolCallIDsNeedRepair(body) {
		b.Fatal("fixture is not actually broken")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = repairToolCallIDsInJSON(body)
	}
}

// repairTheOldWay is the two-step the JSON repair performed before the gate:
// decode the whole body into a map, walk it, re-marshal. The equivalence tests
// below compare the gated path against it.
func repairTheOldWay(body []byte) []byte {
	var m map[string]any
	if err := jsonv2.Unmarshal(body, &m); err != nil {
		return body
	}
	if _, ok := m["messages"]; ok {
		repairToolCallIDsInMap(m)
		if out, err := json.Marshal(m); err == nil {
			return out
		}
	}
	return body
}

// TestToolCallIDsNeedRepairAnswersBothWays pins the detector, because a "no"
// that skips a real repair is the failure that matters.
func TestToolCallIDsNeedRepairAnswersBothWays(t *testing.T) {
	emptyAssistantID := `{"messages":[{"role":"assistant","content":"x","tool_calls":[{"id":"","type":"function","function":{"name":"bash"}}]}]}`
	missingToolCallID := `{"messages":[{"role":"tool","content":"out"}]}`
	allPresent := `{"messages":[{"role":"assistant","tool_calls":[{"id":"call_1"}]},{"role":"tool","tool_call_id":"call_1"}]}`
	noToolCalls := `{"messages":[{"role":"user","content":"hi"}]}`
	noMessages := `{"model":"gpt-5","stream":true}`
	assistantNoToolCalls := `{"messages":[{"role":"assistant","content":"plain"}]}`
	toolWithID := `{"messages":[{"role":"tool","tool_call_id":"call_9"}]}`

	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"empty assistant id", emptyAssistantID, true},
		{"missing tool_call_id", missingToolCallID, true},
		{"all present", allPresent, false},
		{"no tool calls anywhere", noToolCalls, false},
		{"no messages key", noMessages, false},
		{"assistant without tool_calls", assistantNoToolCalls, false},
		{"tool message carrying its id", toolWithID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := toolCallIDsNeedRepair([]byte(tc.body)); got != tc.want {
				t.Fatalf("toolCallIDsNeedRepair = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRepairToolCallIDsInJSONMatchesTheOldWay is the equivalence proof: for
// every shape the repair can see, the gated path's result is semantically the
// same body the un-gated two-step produced. "Semantically" is the contract —
// the caller re-parses and re-serializes this body either way.
func TestRepairToolCallIDsInJSONMatchesTheOldWay(t *testing.T) {
	bodies := []string{
		`{"messages":[{"role":"assistant","tool_calls":[{"id":"call_123"}]},{"role":"tool","content":"out"}]}`,
		`{"messages":[{"role":"assistant","tool_calls":[{"id":""}]},{"role":"tool","content":"out"}]}`,
		`{"messages":[{"role":"tool","content":"out"}]}`,
		`{"messages":[{"role":"tool","tool_call_id":"call_9"}]}`,
		`{"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[]}`,
		`{"model":"m"}`,
		`not json`,
		`{"messages":"not an array"}`,
		`{"messages":[{"role":"assistant","tool_calls":[{"id":"a"},{"id":""}]},{"role":"tool"},{"role":"tool","tool_call_id":"a"}]}`,
	}
	for _, body := range bodies {
		got := repairToolCallIDsInJSON([]byte(body))
		want := repairTheOldWay([]byte(body))
		var gotMap, wantMap map[string]any
		gotErr := jsonv2.Unmarshal(got, &gotMap)
		wantErr := jsonv2.Unmarshal(want, &wantMap)
		if gotErr != nil || wantErr != nil {
			// A body neither path can decode comes back from both exactly as it
			// arrived — that is the contract, so assert it rather than requiring
			// JSON.
			if string(got) != string(want) {
				t.Errorf("undecodable body diverged for %s:\n got %s\nwant %s", body, got, want)
			}
			continue
		}
		if !reflect.DeepEqual(gotMap, wantMap) {
			t.Errorf("bodies differ for input %s:\n got %s\nwant %s", body, got, want)
		}
	}
}

// TestRepairToolCallIDsInJSONPassesACleanBodyThrough pins the win: a body that
// needs no repair comes back as the same bytes, not a re-serialization of them.
func TestRepairToolCallIDsInJSONPassesACleanBodyThrough(t *testing.T) {
	clean := []byte(`{"messages":[{"role":"assistant","tool_calls":[{"id":"call_1"}]},{"role":"tool","tool_call_id":"call_1"}]}`)
	got := repairToolCallIDsInJSON(clean)
	if string(got) != string(clean) {
		t.Fatalf("a clean body was rewritten:\n got %s\nwant %s", got, clean)
	}
	if &got[0] != &clean[0] {
		t.Errorf("a clean body was copied rather than passed through")
	}
}

// TestRepairToolCallIDsInJSONStillRepairs is the control: a body that needs the
// repair still gets it, with the ids the map walk assigns.
func TestRepairToolCallIDsInJSONStillRepairs(t *testing.T) {
	broken := []byte(`{"messages":[{"role":"assistant","tool_calls":[{"id":""}]},{"role":"tool","content":"out"}]}`)
	got := repairToolCallIDsInJSON(broken)
	var parsed struct {
		Messages []struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := jsonv2.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("repaired body is not JSON: %v (%s)", err, got)
	}
	if parsed.Messages[1].ToolCallID == "" {
		t.Fatalf("the tool message still has no tool_call_id: %s", got)
	}
	// The assigned id must be the one the map walk generates for an empty
	// assistant id: call_0_0.
	if parsed.Messages[1].ToolCallID != "call_0_0" {
		t.Errorf("tool_call_id = %q, want call_0_0 (the map walk's id for the first empty tool call)", parsed.Messages[1].ToolCallID)
	}
}
