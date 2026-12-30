package tokensaver

import (
	json "encoding/json/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFormatCompactedSummary_MultibyteRuneBoundary(t *testing.T) {
	short70 := strings.Repeat("你", 70) // 210 bytes, 70 runes (< 80+40 runes)
	got70 := formatCompactedSummary(short70)
	if want := "[output compacted: 210 bytes]"; got70 != want {
		t.Fatalf("70-rune CJK summary = %q, want %q", got70, want)
	}
	if !utf8.ValidString(got70) {
		t.Fatalf("70-rune summary is not valid UTF-8: %q", got70)
	}

	short90 := strings.Repeat("你", 90) // 270 bytes, 90 runes (< 80+40 runes)
	got90 := formatCompactedSummary(short90)
	if want := "[output compacted: 270 bytes]"; got90 != want {
		t.Fatalf("90-rune CJK summary = %q, want %q", got90, want)
	}

	long130 := strings.Repeat("你", 130) // 390 bytes, 130 runes (> 80+40 runes)
	got130 := formatCompactedSummary(long130)
	if !utf8.ValidString(got130) {
		t.Fatalf("130-rune summary is not valid UTF-8: %q", got130)
	}
	wantHead := strings.Repeat("你", 80)
	wantTail := strings.Repeat("你", 40)
	if !strings.HasPrefix(got130, wantHead+"\n") || !strings.HasSuffix(got130, "\n"+wantTail) {
		t.Fatalf("130-rune summary preview mismatch: %q", got130)
	}
	if !strings.Contains(got130, "[output compacted: 390 bytes, 1 lines omitted]") {
		t.Fatalf("130-rune summary missing compacted marker: %q", got130)
	}
}

func TestCompactContextByBudget_MultibyteToolOutputDoesNotPanic(t *testing.T) {
	payload := map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]any{
			{"role": "system", "content": "sys"},
			{"role": "user", "content": "first task"},
			{"role": "tool", "tool_call_id": "call_1", "content": strings.Repeat("你", 70)},
			{"role": "assistant", "content": "done"},
			{"role": "user", "content": "follow up"},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	out, res := CompactContextByBudget(body, CompactContextOptions{
		BudgetTokens:        10,
		PreserveRecentTurns: 2,
	})
	if !res.Compacted || res.CompactedOutputs != 1 {
		t.Fatalf("res = %+v, want Compacted=true CompactedOutputs=1", res)
	}
	if !utf8.Valid(out) {
		t.Fatalf("compacted JSON output is invalid UTF-8")
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("unmarshal compacted output: %v", err)
	}
}
