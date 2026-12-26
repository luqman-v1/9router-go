package translator

import "testing"

// TestReplayScope drives the replay-scope seam (issue #3093): the binding key
// behind StoreClaudeThinking/RestoreClaudeThinking must honor the resolved
// ReplayPolicy.Scope — session shares a signed turn across connections,
// connection (the default) keeps today's per-connection binding.
func TestReplayScope(t *testing.T) {
	t.Cleanup(ClearClaudeThinkingStore)

	store := func(toolUseID, signature, connection string) {
		t.Helper()
		content := []any{
			map[string]any{"type": "thinking", "thinking": "plan", "signature": signature},
			map[string]any{"type": "tool_use", "id": toolUseID, "name": "bash", "input": map[string]any{}},
		}
		if !StoreClaudeThinking(content, "replaytest", "claude-x", connection) {
			t.Fatalf("store failed for connection %s", connection)
		}
	}

	t.Run("default scope stays per connection", func(t *testing.T) {
		ClearClaudeThinkingStore()
		store("toolu_scope_a", "sig-a", "connA")
		if segs := RestoreClaudeThinking([]string{"toolu_scope_a"}, "replaytest", "claude-x", "connB"); segs != nil {
			t.Fatalf("connection scope must not replay across connections, got %+v", segs)
		}
		if segs := RestoreClaudeThinking([]string{"toolu_scope_a"}, "replaytest", "claude-x", "connA"); segs == nil {
			t.Fatal("connection scope lost its own stored turn")
		}
	})

	t.Run("session scope replays across connections", func(t *testing.T) {
		ClearClaudeThinkingStore()
		t.Setenv("9ROUTER_REPLAY_SCOPE", "replaytest=session")
		store("toolu_scope_b", "sig-b", "connA")
		segs := RestoreClaudeThinking([]string{"toolu_scope_b"}, "replaytest", "claude-x", "connB")
		if segs == nil {
			t.Fatal("session scope must let connection B replay connection A's signed turn")
		}
		if len(segs) != 1 || len(segs[0].Blocks) != 1 {
			t.Fatalf("unexpected restored segments: %+v", segs)
		}
		if got := segs[0].Blocks[0]["signature"]; got != "sig-b" {
			t.Fatalf("restored signature = %v, want sig-b", got)
		}
	})
}
