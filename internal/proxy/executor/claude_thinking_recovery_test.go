package executor

import (
	"bytes"
	"encoding/json"
	"testing"

	"9router/proxy/internal/translator"
)

// recoveryFixture stores a signed turn so the 400 recovery path has an owner
// to forget, and returns an Anthropic-shaped body carrying that signature
// plus the upstream rejection detail.
func recoveryFixture(t *testing.T, signature string) ([]byte, []byte) {
	t.Helper()
	content := []any{
		map[string]any{"type": "thinking", "thinking": "plan", "signature": signature},
		map[string]any{"type": "tool_use", "id": "toolu_rec_1", "name": "bash", "input": map[string]any{}},
	}
	if !translator.StoreClaudeThinking(content, "recoverytest", "claude-x", "connA") {
		t.Fatal("store failed")
	}
	raw, err := json.Marshal(map[string]any{
		"model": "claude-x",
		"messages": []any{
			map[string]any{"role": "assistant", "content": content},
		},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	detail := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"Messages: invalid signature in thinking block"}}`)
	return raw, detail
}

// TestThinkingRecoveryPolicy drives the recovery seam (issue #3093): the
// claudeThinkingRecovery ladder is policy-gated — the default keeps today's
// 400 retry, Recovery none disables it.
func TestThinkingRecoveryPolicy(t *testing.T) {
	t.Cleanup(translator.ClearClaudeThinkingStore)

	t.Run("default keeps the 400 recovery ladder", func(t *testing.T) {
		raw, detail := recoveryFixture(t, "sig-keep")
		out, ok := claudeThinkingRecovery(raw, 400, detail)
		if !ok {
			t.Fatal("default policy must keep the rejected-thinking recovery")
		}
		if bytes.Contains(out, []byte("sig-keep")) {
			t.Error("recovery must drop the rejected signature before the resend")
		}
	})

	t.Run("recovery none disables the retry", func(t *testing.T) {
		raw, detail := recoveryFixture(t, "sig-drop")
		t.Setenv("9ROUTER_REPLAY_RECOVERY", "none")
		if out, ok := claudeThinkingRecovery(raw, 400, detail); ok {
			t.Fatalf("Recovery none must disable the 400 retry, got %s", out)
		}
	})
}
