package chat

import (
	"context"
	"encoding/json"
	"testing"
)

// A cleared holder must be invisible to peek and take — the relay phase must
// not reach a decode that was dropped — and a later install must work
// normally, because the response path re-stashes a fresh decode after a
// rewrite.
func TestClearChatBodyDecode(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	ctx := withChatBodyDecode(context.Background(), body)
	if peekChatBodyDecode(ctx, body) == nil {
		t.Fatal("holder missing right after install")
	}

	ctx = clearChatBodyDecode(ctx)
	if m := peekChatBodyDecode(ctx, body); m != nil {
		t.Fatalf("peek after clear = %v, want nil", m)
	}
	if _, ok := takeChatBodyDecode(ctx, body); ok {
		t.Fatal("take after clear handed out a decode, want none")
	}

	rewritten := []byte(`{"model":"upstream/m","messages":[{"role":"user","content":"hi"}]}`)
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	ctx2 := withChatBodyDecodeMap(ctx, rewritten, m)
	if peekChatBodyDecode(ctx2, rewritten) == nil {
		t.Fatal("fresh install after clear not visible")
	}
}
