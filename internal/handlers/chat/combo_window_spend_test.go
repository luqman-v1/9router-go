package chat

import (
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// The combo's window is what is LEFT of the node's quota, not the raw quota:
// a node that already spent its window must rank as exhausted rather than
// keeping traffic until the dispatch gate answers 403.
func TestComboWindowsSubtractNodeSpend(t *testing.T) {
	handler, repo := newProviderLimitHandler(t)
	seedLimitedProviderNode(t, repo, "node-spent", db.ProviderLimits{
		TokenQuota:        1000,
		ContractExpiresAt: time.Now().Add(6 * time.Hour).UTC().Format(time.RFC3339),
	})
	for range 10 {
		if err := repo.InsertUsageHistory(
			"node-spent", "spent-model", "conn-1", "sk-test", "/v1/chat/completions",
			100, 0, 0, "success", 100, "", "",
		); err != nil {
			t.Fatalf("InsertUsageHistory: %v", err)
		}
	}

	windows, err := handler.comboWindowsFor([]string{"node-spent/spent-model"})
	if err != nil {
		t.Fatalf("comboWindowsFor: %v", err)
	}
	w, ok := windows["node-spent/spent-model"]
	if !ok {
		t.Fatalf("comboWindowsFor returned no window for the seeded node: %+v", windows)
	}
	if w.Remaining != 0 {
		t.Fatalf("window Remaining = %d, want 0 after 1000 tokens of spend", w.Remaining)
	}
}
