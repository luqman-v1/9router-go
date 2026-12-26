package translator

import (
	"context"
	"path/filepath"
	"testing"

	"9router/proxy/internal/db"
)

// TestClaudeThinkingStorePersistence pins the issue #3094 replay contract:
// a signed thinking turn stored before a restart must still resolve after the
// process comes back. The memory map is the hot cache; the encrypted SQLite
// thinkingCache table is the disk tier (write-through, load-through).
func TestClaudeThinkingStorePersistence(t *testing.T) {
	ctx := context.Background()
	conn, err := db.OpenDatabase(filepath.Join(t.TempDir(), "think.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	repo := db.NewRepo(conn)

	t.Cleanup(func() {
		ClearClaudeThinkingStore()
		SetClaudeThinkingPersistence(nil)
	})

	content := []any{
		map[string]any{"type": "thinking", "thinking": "look before leaping", "signature": "sig-abc"},
		map[string]any{"type": "tool_use", "id": "toolu_1", "name": "search", "input": map[string]any{}},
	}
	ClearClaudeThinkingStore()
	SetClaudeThinkingPersistence(repo)
	if !StoreClaudeThinking(content, "anthropic", "claude-sonnet-4", "conn-1") {
		t.Fatalf("StoreClaudeThinking refused a signed turn")
	}

	// Write-through landed on disk under the claude kind.
	if _, ok, err := repo.LoadThinking(ctx, "claude", "toolu_1"); err != nil || !ok {
		t.Fatalf("write-through missed the disk tier: ok=%v err=%v", ok, err)
	}

	// Simulated restart: memory dropped, hydrated back from disk.
	SetClaudeThinkingPersistence(repo)
	if segs := RestoreClaudeThinking([]string{"toolu_1"}, "anthropic", "claude-sonnet-4", "conn-1"); segs == nil {
		t.Fatalf("replay did not resolve after a simulated restart — persistence is broken")
	}
	if segs := RestoreClaudeThinking([]string{"toolu_1"}, "anthropic", "claude-sonnet-4", "conn-other"); segs != nil {
		t.Fatalf("replay resolved across a different connection binding")
	}

	// Forget reaches the disk tier, so a rejected block cannot resurrect
	// itself across a restart.
	ForgetClaudeThinking([]string{"toolu_1"})
	if _, ok, _ := repo.LoadThinking(ctx, "claude", "toolu_1"); ok {
		t.Fatalf("ForgetClaudeThinking did not delete the persisted row")
	}
	SetClaudeThinkingPersistence(repo)
	if segs := RestoreClaudeThinking([]string{"toolu_1"}, "anthropic", "claude-sonnet-4", "conn-1"); segs != nil {
		t.Fatalf("forgotten replay survived a restart")
	}
}
