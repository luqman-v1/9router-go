package db

import (
	"context"
	"strings"
	"testing"
)

// TestUpdateProviderConnectionSealsRotatedCredential is the gap issue #2807
// closes: the dashboard edit handler merges a rotated apiKey into the data
// payload and writes the whole row through UpdateProviderConnection, which
// stored it verbatim. The new plaintext sat in `data` at rest while the sealed
// columns kept the OLD credential, and the next hydrate re-injected the old
// key over the rotation.
func TestUpdateProviderConnectionSealsRotatedCredential(t *testing.T) {
	repo, _ := migrationEnv(t)
	oldKey := "sk-" + "old-" + "aaaaaaaaaaaaaaaaaaaa"
	newKey := "sk-" + "new-" + "bbbbbbbbbbbbbbbbbbbb"
	data := func(key string) string {
		return `{"apiKey":"` + key + `","baseUrl":"https://example.invalid/v1"}`
	}
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-edit", "openai", "apikey", "edit", nil, data(oldKey)); err != nil {
		t.Fatalf("create: %v", err)
	}
	wrappedBefore, ctBefore, ok, err := repo.GetConnectionSealed("conn-edit", SlotSecret)
	if err != nil || !ok {
		t.Fatalf("creation did not seal: ok=%v err=%v", ok, err)
	}

	if err := repo.UpdateProviderConnection("conn-edit", "edit", nil, true, data(newKey)); err != nil {
		t.Fatalf("edit: %v", err)
	}

	stored := rawConnectionData(t, repo, "conn-edit")
	if strings.Contains(stored, newKey) {
		t.Errorf("edited data holds the new plaintext credential at rest: %s", stored)
	}
	if strings.Contains(stored, oldKey) {
		t.Errorf("edited data holds the old plaintext credential at rest: %s", stored)
	}
	if !strings.Contains(stored, "example.invalid") {
		t.Errorf("edit dropped non-secret config: %s", stored)
	}
	wrappedAfter, ctAfter, _, _ := repo.GetConnectionSealed("conn-edit", SlotSecret)
	if wrappedAfter == wrappedBefore && ctAfter == ctBefore {
		t.Error("SlotSecret did not change; the rotation was never sealed")
	}
	conn, err := repo.GetProviderConnectionByID("conn-edit")
	if err != nil || conn == nil {
		t.Fatalf("read back: %v", err)
	}
	if !strings.Contains(conn.Data, newKey) {
		t.Errorf("openConnectionData returned the old key, not the new one: %s", conn.Data)
	}
	if strings.Contains(conn.Data, oldKey) {
		t.Errorf("hydrated data still carries the old credential: %s", conn.Data)
	}
}
