package chat

import (
	"bytes"
	"testing"
)

// A history cut can drop the assistant tool_use turn while the following user
// message still carries its tool_result block. The OpenAI message-count check
// used to treat that as "unchanged", so the orphaned Anthropic block was sent
// upstream and the request was refused.
func TestRepairToolPairingDropsOrphanedToolResultBlockInsideSurvivingMessage(t *testing.T) {
	body := []byte(`{"model":"claude","messages":[
		{"role":"user","content":"hi"},
		{"role":"user","content":[
			{"type":"tool_result","tool_use_id":"toolu_1","content":"tool output"},
			{"type":"text","text":"and the answer is 42"}
		]}
	]}`)

	got := repairToolPairing(body)
	if bytes.Contains(got, []byte("tool_result")) {
		t.Fatalf("orphaned tool_result survived repair: %s", got)
	}
	if !bytes.Contains(got, []byte("answer is 42")) {
		t.Fatalf("the sibling text block was dropped with the orphan: %s", got)
	}
}
