package chat

import (
	"testing"

	"9router/proxy/internal/models"
)

// Model access groups (#2717) reach the gate through the same read every other
// allowlist rides (effectiveAllowedModels -> GetAllowedModelsContext), so the
// one-loader invariant holds without a second decision site. These tests pin
// the behaviours the feature promises: members grant, editing the group
// re-scopes every key without rewriting its allowlist rows, and a group that
// resolves to nothing denies (fail-closed) rather than collapsing to
// "allow all".

func TestModelAccess_GroupGateEndToEnd(t *testing.T) {
	_, repo, cleanup := setupFailClosedTestDB(t)
	defer cleanup()
	h := NewChatHandler(repo)

	if err := repo.SetModelAccessGroup("beta", []string{"gpt-4o", "anthropic/*"}); err != nil {
		t.Fatalf("SetModelAccessGroup: %v", err)
	}
	if err := repo.SetAllowedModels("k1", []string{"group:beta"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}

	// Group members grant; a model outside the group stays out. The bare id
	// claude-3 resolves to anthropic/claude-3 (matching the glob member), so
	// the outside probe is an id no provider claims and no member matches.
	if err := h.checkModelAccess(&models.APIKey{ID: "k1"}, "gpt-4o"); err != nil {
		t.Errorf("group member gpt-4o denied: %v", err)
	}
	if err := h.checkModelAccess(&models.APIKey{ID: "k1"}, "anthropic/claude-3"); err != nil {
		t.Errorf("glob member anthropic/* denied: %v", err)
	}
	if err := h.checkModelAccess(&models.APIKey{ID: "k1"}, "totally-unknown-model"); !IsModelNotAllowed(err) {
		t.Errorf("model outside the group: want ErrModelNotAllowed, got %v", err)
	}

	// The core promise: editing the group reaches every key holding it
	// without touching any allowlist row.
	if err := repo.SetModelAccessGroup("beta", []string{"claude-*"}); err != nil {
		t.Fatalf("SetModelAccessGroup (edit): %v", err)
	}
	if err := h.checkModelAccess(&models.APIKey{ID: "k1"}, "gpt-4o"); !IsModelNotAllowed(err) {
		t.Errorf("gpt-4o after the group edit: want denied, got %v", err)
	}
	if err := h.checkModelAccess(&models.APIKey{ID: "k1"}, "claude-3"); err != nil {
		t.Errorf("claude-3 after the group edit: %v", err)
	}

	// A group that resolves to nothing (deleted) denies — the raw rows were
	// non-empty, so the read must never collapse to allow-all.
	if err := repo.DeleteModelAccessGroup("beta"); err != nil {
		t.Fatalf("DeleteModelAccessGroup: %v", err)
	}
	if err := h.checkModelAccess(&models.APIKey{ID: "k1"}, "gpt-4o"); !IsModelNotAllowed(err) {
		t.Errorf("gpt-4o with the group deleted: want denied (fail-closed), got %v", err)
	}
}

func TestModelAccess_SentinelBeatsGroupGrant(t *testing.T) {
	_, repo, cleanup := setupFailClosedTestDB(t)
	defer cleanup()
	h := NewChatHandler(repo)

	if err := repo.SetModelAccessGroup("beta", []string{"gpt-4o"}); err != nil {
		t.Fatalf("SetModelAccessGroup: %v", err)
	}
	if err := repo.SetAllowedModels("k1", []string{SentinelDenyAll, "group:beta"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}

	// The deny-all sentinel wins over every grant beside it, group members
	// included — group expansion must not dilute it.
	if err := h.checkModelAccess(&models.APIKey{ID: "k1"}, "gpt-4o"); !IsModelNotAllowed(err) {
		t.Errorf("gpt-4o under the sentinel: want denied, got %v", err)
	}
}
