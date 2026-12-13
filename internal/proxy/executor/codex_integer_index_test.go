package executor

import (
	json "encoding/json/v2"
	"testing"
)

// A Responses frame's output_index is a small integer, and the upstream is
// free to send it as 1 rather than 1.0 — identical bytes to a client, two
// different Go types under encoding/json/v2. The float64-only read dropped
// the integer spelling, so the tool index never resolved and the tool call
// went out without its OpenAI index.
func TestCodexToolIndexForOutputAcceptsIntegerShapedIndex(t *testing.T) {
	state := &CodexStreamState{
		ItemIDToIdx:      map[string]int{},
		OutputIndexToIdx: map[int]int{1: 0},
	}
	for _, frame := range []string{
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call-1","name":"do"}}`,
		`{"type":"response.output_item.added","output_index":1.0,"item":{"type":"function_call","call_id":"call-1","name":"do"}}`,
	} {
		var event map[string]any
		if err := json.Unmarshal([]byte(frame), &event); err != nil {
			t.Fatalf("unmarshal %s: %v", frame, err)
		}
		idx, ok := state.toolIndexForOutput(event)
		if !ok || idx != 0 {
			t.Errorf("toolIndexForOutput(%s) = (%d, %v), want (0, true)", frame, idx, ok)
		}
	}
}
