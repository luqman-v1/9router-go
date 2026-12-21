package db

import (
	"context"
	"testing"
	"time"

	"9router/proxy/internal/vault"
)

// rewrapEnv is a Repo with a live vault over a throwaway database.
func rewrapEnv(t *testing.T) (*Repo, *vault.Vault) {
	t.Helper()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	v, err := vault.New([]byte("abcdef0123456789abcdef0123456789"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := NewRepo(database)
	repo.SetVault(v)
	return repo, v
}

// seedSealedConn stores one connection with all three slots sealed under the
// repo's current master key, returning the original (wrapped, ciphertext)
// pairs per slot.
func seedSealedConn(t *testing.T, repo *Repo, id string) map[string][2]string {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := repo.RawDB().Exec(
		`INSERT INTO providerConnections (id, provider, authType, data, createdAt, updatedAt)
		 VALUES (?, 'openai', 'apikey', '{}', ?, ?)`, id, now, now); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	v := repo.Vault()
	slots := []struct{ slot, plain string }{
		{SlotSecret, `{"apiKey":"sk-secret-1"}`},
		{SlotToken, `{"accessToken":"tok-1"}`},
		{SlotRefresh, `{"refreshToken":"ref-1"}`},
	}
	orig := make(map[string][2]string, len(slots))
	for _, s := range slots {
		wrapped, ciphertext, err := v.Seal(s.plain)
		if err != nil {
			t.Fatalf("seal %s: %v", s.slot, err)
		}
		if err := repo.SetConnectionSealed(ctx, id, s.slot, wrapped, ciphertext); err != nil {
			t.Fatalf("write sealed %s: %v", s.slot, err)
		}
		orig[s.slot] = [2]string{wrapped, ciphertext}
	}
	return orig
}

// installCiphertextWriteGuards adds one trigger per sealed ciphertext column
// that records every UPDATE whose SET clause even lists that column. The old
// rewrap wrote the ciphertext back unchanged, so a value-diff guard would stay
// silent — the trigger fires on the statement shape instead.
func installCiphertextWriteGuards(t *testing.T, repo *Repo) func() int {
	t.Helper()
	if _, err := repo.RawDB().Exec(`CREATE TABLE rewrapCiphertextWrites (slot TEXT)`); err != nil {
		t.Fatalf("guard table: %v", err)
	}
	for _, slot := range SealedSlots {
		col := slotColumns[slot][1]
		if _, err := repo.RawDB().Exec(
			`CREATE TRIGGER rewrap_guard_` + slot + ` BEFORE UPDATE OF ` + col + ` ON providerConnections
			 BEGIN INSERT INTO rewrapCiphertextWrites VALUES ('` + slot + `'); END`); err != nil {
			t.Fatalf("guard trigger %s: %v", slot, err)
		}
	}
	return func() int {
		var n int
		if err := repo.RawDB().QueryRow(`SELECT count(*) FROM rewrapCiphertextWrites`).Scan(&n); err != nil {
			t.Fatalf("read guard table: %v", err)
		}
		return n
	}
}

// A rewrap never changes the ciphertext, so its write must not list a
// ciphertext column at all: writing the pair back races a concurrent re-seal
// (sealOnWrite from a token refresh) and would replace the fresh
// (wrappedDEK, ciphertext) pair with the rewrap's stale snapshot, silently
// destroying the newer credential (#2953).
func TestRewrapConnectionDEKsNeverWritesCiphertext(t *testing.T) {
	repo, v := rewrapEnv(t)
	const connID = "conn-rewrap"
	orig := seedSealedConn(t, repo, connID)
	guardCount := installCiphertextWriteGuards(t, repo)

	newKey := []byte("0123456789abcdef0123456789abcdef")
	if err := v.Rotate(newKey); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	rewrapped, failures, err := repo.RewrapConnectionDEKs(context.Background(), v, newKey)
	if err != nil {
		t.Fatalf("RewrapConnectionDEKs: %v", err)
	}
	if len(failures) != 0 || rewrapped != len(SealedSlots) {
		t.Fatalf("rewrapped=%d failures=%v, want %d rewrapped and none", rewrapped, failures, len(SealedSlots))
	}
	if n := guardCount(); n != 0 {
		t.Fatalf("rewrap wrote a ciphertext column %d time(s); a rewrap must never touch ciphertext (#2953)", n)
	}
	for _, slot := range SealedSlots {
		wrapped, ciphertext, ok, err := repo.GetConnectionSealed(connID, slot)
		if err != nil || !ok {
			t.Fatalf("read sealed %s: ok=%v err=%v", slot, ok, err)
		}
		if ciphertext != orig[slot][1] {
			t.Errorf("slot %s ciphertext changed during rewrap", slot)
		}
		if wrapped == orig[slot][0] {
			t.Errorf("slot %s wrapped DEK was not rewrapped", slot)
		}
		if plain, err := repo.Vault().Open(wrapped, ciphertext); err != nil {
			t.Errorf("slot %s no longer opens under the new master key: %v", slot, err)
		} else if plain != "" && plain == orig[slot][1] {
			t.Errorf("slot %s opened to raw ciphertext; unwrap failed silently", slot)
		}
	}
}
