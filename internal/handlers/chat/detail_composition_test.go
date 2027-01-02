package chat

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/samber/lo"
)

func TestRedactStoredDetailBytesMasksPIIAndCredential(t *testing.T) {
	t.Setenv("PII_RESPONSE_SANITIZATION", "true")
	t.Setenv("PII_RESPONSE_SANITIZATION_MODE", "redact")
	row := []byte(fmt.Sprintf(`{"connEmail":"fixture@example.com","response":{"content":%q}}`, pastedKey))
	stored, changed := redactStoredDetailBytes(row)
	var got struct {
		ConnEmail string
		Response  struct{ Content string }
	}
	if err := json.Unmarshal(stored, &got); err != nil {
		t.Fatal(err)
	}
	if !changed || got.ConnEmail != "[EMAIL_REDACTED]" || got.Response.Content != "[REDACTED]" {
		t.Error("expected both an email mask and a credential mask in the same row")
	}
}

func compositionBody(system, toolsJSON, bashOut, readOut string) []byte {
	return []byte(fmt.Sprintf(`{"tools":%s,"messages":[
		{"role":"system","content":%q},
		{"role":"user","content":"hi"},
		{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{}"}},{"id":"c2","type":"function","function":{"name":"read","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":%q},
		{"role":"tool","tool_call_id":"c2","content":%q}
	]}`, toolsJSON, system, bashOut, readOut))
}

func TestRequestCompositionCountsByRoleAndTool(t *testing.T) {
	bash := strings.Repeat("b", 400)
	read := strings.Repeat("r", 100)
	comp := requestComposition(compositionBody("sys", `[{"type":"function"}]`, bash, read))
	if comp == nil {
		t.Fatal("composition is nil for a chat body")
	}
	if got := comp["messages"]; got != 5 {
		t.Errorf("messages = %v, want 5", got)
	}
	roleBytes := comp["bytes"].(map[string]int)
	for role, want := range map[string]int{"system": 5, "user": 4, "assistant": 2, "tool": 504} {
		if got := roleBytes[role]; got != want {
			t.Errorf("bytes for %s = %d, want %d", role, got, want)
		}
	}
	toolBytes := comp["toolBytes"].(map[string]int)
	wantTools := map[string]int{"tool:37d2b12d5d9a": 402, "tool:3316348dbadf": 102}
	if !reflect.DeepEqual(toolBytes, wantTools) {
		t.Errorf("tool bytes = %v, want %v", toolBytes, wantTools)
	}
}

func TestRequestCompositionNeverStoresText(t *testing.T) {
	const secret = "SECRET-PROMPT-TEXT-123"
	comp := requestComposition(compositionBody(secret, `[{"description":"`+secret+`"}]`, secret, secret))
	raw, err := json.Marshal(comp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("composition leaked prompt text: %s", raw)
	}
}

func TestRequestCompositionCapsToolRows(t *testing.T) {
	var msgs []string
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("t%d", i)
		msgs = append(msgs,
			fmt.Sprintf(`{"role":"assistant","content":"","tool_calls":[{"id":%q,"type":"function","function":{"name":%q}}]}`, id, lo.Ternary(i == 19, "other", fmt.Sprintf("tool%02d", i))),
			fmt.Sprintf(`{"role":"tool","tool_call_id":%q,"content":%q}`, id, strings.Repeat("z", 10+i)))
	}
	body := []byte(`{"messages":[` + strings.Join(msgs, ",") + `]}`)
	tb := requestComposition(body)["toolBytes"].(map[string]int)
	if len(tb) != compositionToolCap+1 {
		t.Fatalf("tool rows = %d, want %d (cap plus other)", len(tb), compositionToolCap+1)
	}
	if tb["<other>"] != 124 || tb["tool:044b3b90f543"] != 20 || tb["tool:d9298a10d1b0"] != 31 {
		t.Errorf("tool bytes = %v, want literal other kept apart from 124 bytes folded into <other>", tb)
	}
}

func TestRequestCompositionRejectsNonChatBodies(t *testing.T) {
	for _, body := range []string{`not json`, `{"prompt":"x"}`, `[]`} {
		if got := requestComposition([]byte(body)); got != nil {
			t.Errorf("requestComposition(%q) = %v, want nil", body, got)
		}
	}
}

func TestRequestCompositionGroupsRepeatedToolNames(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"assistant","tool_calls":[{"id":"a","function":{"name":"bash"}},{"id":"b","function":{"name":"b\u0061sh"}},{"id":"c","function":{"name":"read"}}]},
		{"role":"tool","tool_call_id":"a","content":"one"},
		{"role":"tool","tool_call_id":"b","content":"two"},
		{"role":"tool","tool_call_id":"c","content":"three"}
	]}`)
	want := map[string]int{"tool:37d2b12d5d9a": 10, "tool:3316348dbadf": 7}
	if got := requestComposition(body)["toolBytes"]; !reflect.DeepEqual(got, want) {
		t.Errorf("tool bytes = %v, want %v", got, want)
	}
}

func TestRequestCompositionToolBucketCollisions(t *testing.T) {
	for _, tt := range []struct {
		name, calls, result string
		want                string
	}{
		{"literal other", `{"id":"c","function":{"name":"other"}}`, `"tool_call_id":"c",`, "tool:d9298a10d1b0"},
		{"literal unknown", `{"id":"c","function":{"name":"unknown"}}`, `"tool_call_id":"c",`, "tool:b23a6a8439c0"},
		{"reserved other", `{"id":"c","function":{"name":"<other>"}}`, `"tool_call_id":"c",`, "tool:dac1aa4b2411"},
		{"reserved unknown", `{"id":"c","function":{"name":"<unknown>"}}`, `"tool_call_id":"c",`, "tool:6cb6ae23f71c"},
		{"missing id", `{"function":{"name":"bash"}}`, "", "<unknown>"},
		{"unmatched id", `{"id":"c","function":{"name":"bash"}}`, `"tool_call_id":"missing",`, "<unknown>"},
		{"duplicate id", `{"id":"c","function":{"name":"first"}},{"id":"c","function":{"name":"second"}}`, `"tool_call_id":"c",`, "tool:a7937b64b8ca"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"messages":[{"role":"assistant","tool_calls":[` + tt.calls + `]},{"role":"tool",` + tt.result + `"content":"x"}]}`
			got := requestComposition([]byte(body))["toolBytes"]
			if !reflect.DeepEqual(got, map[string]int{tt.want: 3}) {
				t.Errorf("tool bytes = %v, want {%q:3}", got, tt.want)
			}
		})
	}
}
