package chat

import (
	"context"
	"testing"
)

// TestComboConversationSticksToItsAccount is the fix for a mid-conversation
// account switch being refused. free-pi binds a conversation to the account that
// opened it, so with round-robin + sticky 1 the second turn used to land on the
// next account and upstream answered "This conversation belongs to another
// free-pi account."
//
// The seat is now pinned per conversation: every turn of one conversation reuses
// the seat that opened it, while a NEW conversation still spreads to the next
// seat.
func TestComboConversationSticksToItsAccount(t *testing.T) {
	h := &ChatHandler{}
	seats := []string{"free-pi/model-a", "free-pi/model-b", "free-pi/model-c"}

	// Three turns of ONE conversation must all land on the same seat.
	first := h.applyComboStrategyForConversation(context.Background(), "round-robin", seats, "rr-conv", 1, true, "conv-alpha", seats)
	for i := 0; i < 3; i++ {
		again := h.applyComboStrategyForConversation(context.Background(), "round-robin", seats, "rr-conv", 1, true, "conv-alpha", seats)
		if again[0] != first[0] {
			t.Fatalf("turn %d moved to %q; the conversation started on %q", i+2, again[0], first[0])
		}
	}

	// A different conversation may use a different seat — that is the parallelism.
	other := h.applyComboStrategyForConversation(context.Background(), "round-robin", seats, "rr-conv", 1, true, "conv-beta", seats)
	if other[0] == "" {
		t.Fatal("no seat for the second conversation")
	}

	// A non-bound provider keeps the old per-request rotation.
	open := []string{"deepseek/model-a", "deepseek/model-b"}
	a := h.applyComboStrategyForConversation(context.Background(), "round-robin", open, "rr-open", 1, true, "conv-x", open)
	b := h.applyComboStrategyForConversation(context.Background(), "round-robin", open, "rr-open", 1, true, "conv-x", open)
	if a[0] == b[0] {
		t.Error("a conversation-bound provider's pin leaked onto an ordinary provider")
	}
}

// TestConversationFingerprintStableForClaudeCodeTurns pins the deep-research
// failure: turn N's first user message carries fresh tool results and
// system-reminder blocks, so hashing raw content re-keys the conversation
// every turn and the seat pin never engages. The metadata session id (or,
// absent it, the client's typed text) must anchor the fingerprint instead.
func TestConversationFingerprintStableForClaudeCodeTurns(t *testing.T) {
	turn1 := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"research sql injection defenses"},{"type":"tool_result","tool_use_id":"t1","content":"first result"}]}` +
		`],"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"a\",\"session_id\":\"sess-1\"}"}}`)
	turn2 := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>new reminder</system-reminder>"},{"type":"text","text":"research sql injection defenses"},{"type":"tool_result","tool_use_id":"t2","content":"second, different result"}]}` +
		`],"metadata":{"user_id":"claude:sess-1"}}`)
	if a, b := conversationFingerprint(turn1), conversationFingerprint(turn2); a == "" || a != b {
		t.Errorf("Claude metadata sessions re-keyed across turns: %q vs %q", a, b)
	}

	// Without metadata, typed text anchors; tool results must not matter.
	noMeta1 := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"compare postgres vs mysql"},{"type":"tool_result","tool_use_id":"t1","content":"r1"}]}]}`)
	noMeta2 := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"r2 changed"},{"type":"text","text":"compare postgres vs mysql"}]}]}`)
	if a, b := conversationFingerprint(noMeta1), conversationFingerprint(noMeta2); a == "" || a != b {
		t.Errorf("typed-text fingerprint moved with tool results: %q vs %q", a, b)
	}

	// A different typed prompt is a different conversation.
	other := []byte(`{"model":"m","messages":[{"role":"user","content":"summarize this repo"}]}`)
	if conversationFingerprint(noMeta1) == conversationFingerprint(other) {
		t.Error("distinct prompts collided into one fingerprint")
	}

	// String content and image-only turns keep working.
	if got := conversationFingerprint([]byte(`{"messages":[{"role":"user","content":"hello"}]}`)); got == "" {
		t.Error("string user content produced no fingerprint")
	}
	if got := conversationFingerprint([]byte(`{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`)); got == "" {
		t.Error("image-only turn produced no fingerprint")
	}
	if got := conversationFingerprint([]byte(`{"messages":[]}`)); got != "" {
		t.Errorf("empty body invented identity %q", got)
	}
}
