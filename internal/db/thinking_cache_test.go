package db

import (
	"context"
	"crypto/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/vault"
)

// TestThinkingCache covers the thinkingCache repo end to end: round-trip,
// encryption at rest through the vault DEK, TTL expiry + cap pruning, delete,
// and the reopen-and-read-back persistence proof (issue #3094 verify step 1).
func TestThinkingCache(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "think.sqlite")

	open := func() *Repo {
		c, err := OpenDatabase(path)
		if err != nil {
			t.Fatalf("OpenDatabase: %v", err)
		}
		if err := EnsureCoreSchema(c); err != nil {
			t.Fatalf("EnsureCoreSchema: %v", err)
		}
		return NewRepo(c)
	}

	repo := open()
	defer func() { _ = repo.db.Close() }()

	// Round-trip with no vault attached: the disabled-vault contract passes
	// payloads through unchanged rather than erroring.
	if err := repo.SaveThinking(ctx, "claude", "t1", "payload-one"); err != nil {
		t.Fatalf("SaveThinking: %v", err)
	}
	got, ok, err := repo.LoadThinking(ctx, "claude", "t1")
	if err != nil || !ok || got != "payload-one" {
		t.Fatalf("LoadThinking = %q, %v, %v; want payload-one, true, nil", got, ok, err)
	}
	// Kinds are scoped: the same id under another kind misses.
	if _, ok, _ := repo.LoadThinking(ctx, "codex", "t1"); ok {
		t.Fatalf("LoadThinking crossed kinds: codex/t1 must not resolve")
	}

	// With the vault attached the payload is AES-256-GCM sealed at rest, and
	// the round-trip decrypts.
	key := make([]byte, vault.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand: %v", err)
	}
	v, err := vault.New(key)
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	repo.SetVault(v)
	if err := repo.SaveThinking(ctx, "enc", "k1", "secret-thinking-payload"); err != nil {
		t.Fatalf("SaveThinking sealed: %v", err)
	}
	var payload string
	if err := repo.db.QueryRow(`SELECT payload FROM thinkingCache WHERE kind = 'enc' LIMIT 1`).Scan(&payload); err != nil {
		t.Fatalf("read raw payload: %v", err)
	}
	if strings.Contains(payload, "secret-thinking-payload") {
		t.Fatalf("thinking payload stored in plaintext at rest: %q", payload)
	}
	if got, ok, _ := repo.LoadThinking(ctx, "enc", "k1"); !ok || got != "secret-thinking-payload" {
		t.Fatalf("sealed round-trip = %q, %v; want secret-thinking-payload, true", got, ok)
	}

	// TTL: prune retires expired rows and keeps live ones.
	if n, err := repo.PruneThinking(ctx, time.Now().Add(8*24*time.Hour)); err != nil || n == 0 {
		t.Fatalf("PruneThinking(future) = %d, %v; want >0 expired rows pruned", n, err)
	}
	if _, ok, _ := repo.LoadThinking(ctx, "claude", "t1"); ok {
		t.Fatalf("expired row still readable after prune")
	}
	if err := repo.SaveThinking(ctx, "keep", "y1", "live"); err != nil {
		t.Fatalf("SaveThinking keep: %v", err)
	}
	if _, err := repo.PruneThinking(ctx, time.Now()); err != nil {
		t.Fatalf("PruneThinking(now): %v", err)
	}
	if got, ok, _ := repo.LoadThinking(ctx, "keep", "y1"); !ok || got != "live" {
		t.Fatalf("live row did not survive prune: %q, %v", got, ok)
	}
	// The TTL prune above retired the earlier sealed row; write a fresh one so
	// the reopen step proves a sealed row survives a close/open cycle.
	if err := repo.SaveThinking(ctx, "enc", "k1", "secret-thinking-payload"); err != nil {
		t.Fatalf("SaveThinking sealed: %v", err)
	}

	// Reopen-and-read-back persistence proof: a fresh Repo over the same file
	// (with the vault re-attached) still reads both plaintext and sealed rows.
	if err := repo.db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	repo2 := open()
	defer func() { _ = repo2.db.Close() }()
	repo2.SetVault(v)
	if got, ok, _ := repo2.LoadThinking(ctx, "keep", "y1"); !ok || got != "live" {
		t.Fatalf("reopen: plaintext row lost: %q, %v", got, ok)
	}
	if got, ok, _ := repo2.LoadThinking(ctx, "enc", "k1"); !ok || got != "secret-thinking-payload" {
		t.Fatalf("reopen: sealed row lost or undecryptable: %q, %v", got, ok)
	}

	// Caps: row cap and byte cap both trim oldest-first.
	for _, v := range []string{"aa", "bbbb", "cccccc"} {
		if err := repo2.SaveThinking(ctx, "cap", v, v); err != nil {
			t.Fatalf("SaveThinking cap: %v", err)
		}
	}
	// The table also holds keep/y1 and enc/k1 here; the row cap walks the
	// whole table, so the trim count follows the total row count.
	var total int
	if err := repo2.db.QueryRow(`SELECT COUNT(1) FROM thinkingCache`).Scan(&total); err != nil {
		t.Fatalf("count all: %v", err)
	}
	if n, err := repo2.TrimThinking(ctx, 2, 1<<30); err != nil || n != int64(total-2) {
		t.Fatalf("TrimThinking(row cap) = %d, %v; want %d rows trimmed", n, err, total-2)
	}
	// Byte cap 5B: no pair of 2/4/6-byte rows fits, so at most one row
	// survives and at least one goes, whichever order the walk finds them in.
	if _, err := repo2.TrimThinking(ctx, 1000, 5); err != nil {
		t.Fatalf("TrimThinking(byte cap 5B): %v", err)
	}
	var kept int
	if err := repo2.db.QueryRow(`SELECT COUNT(1) FROM thinkingCache WHERE kind = 'cap'`).Scan(&kept); err != nil {
		t.Fatalf("count: %v", err)
	}
	if kept > 1 {
		t.Fatalf("cap rows = %d; want at most 1 surviving the byte cap", kept)
	}

	// Delete drops the row for good.
	if err := repo2.DeleteThinking(ctx, "cap", "aa"); err != nil {
		t.Fatalf("DeleteThinking: %v", err)
	}
	if _, ok, _ := repo2.LoadThinking(ctx, "cap", "aa"); ok {
		t.Fatalf("deleted row still readable")
	}
}

// TestThinkingCachePlaintextWithPipe pins the fail-open contract for values
// that contain the sealed-payload separator: plaintext rows must round-trip
// verbatim instead of being mistaken for wrapped ciphertext.
func TestThinkingCachePlaintextWithPipe(t *testing.T) {
	ctx := context.Background()
	conn, err := OpenDatabase(filepath.Join(t.TempDir(), "think-pipe.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	repo := NewRepo(conn)

	const value = `{"binding":"anthropic\x00claude-sonnet-4","segments":[{"blocks":[{"type":"thinking","thinking":"a | b"}]}]}`
	if err := repo.SaveThinking(ctx, "claude", "pipe-plain", value); err != nil {
		t.Fatalf("SaveThinking: %v", err)
	}
	if got, ok, err := repo.LoadThinking(ctx, "claude", "pipe-plain"); err != nil || !ok || got != value {
		t.Fatalf("LoadThinking plaintext with pipe = %q, %v, %v; want the original value", got, ok, err)
	}

	// A plaintext row written before the vault was configured must stay
	// readable after the vault is attached.
	key := make([]byte, vault.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand: %v", err)
	}
	v, err := vault.New(key)
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	repo.SetVault(v)
	if got, ok, err := repo.LoadThinking(ctx, "claude", "pipe-plain"); err != nil || !ok || got != value {
		t.Fatalf("LoadThinking plaintext with pipe after vault attach = %q, %v, %v", got, ok, err)
	}
}
