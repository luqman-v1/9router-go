package translator

import (
	"context"
	"crypto/rand"
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/vault"
)

// findEnvelopeValue derives a string that passes the upstream gAAAA transport
// check, so the test exercises the real arithmetic instead of a hardcoded
// sample. Fails the test if the checker rejects every candidate — that means
// the arithmetic regressed.
func findEnvelopeValue(t *testing.T) string {
	t.Helper()
	for n := 57; n < 4096; n++ {
		candidate := codexEnvelopePrefix + strings.Repeat("A", n)
		if codexNativeEnvelope(candidate) {
			return candidate
		}
	}
	t.Fatal("no string passed codexNativeEnvelope — the gAAAA transport check rejects everything")
	return ""
}

// TestCodexThinkingStore covers the minimal Codex capture slice (issue #3094):
// envelope-valid reasoning is stored as an owner record scoped to the owner,
// grok-shaped ids and non-envelope values are dropped, and a foreign owner
// cannot claim an already-known value.
func TestCodexThinkingStore(t *testing.T) {
	ctx := context.Background()
	conn, err := db.OpenDatabase(filepath.Join(t.TempDir(), "codex.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	repo := db.NewRepo(conn)
	vkey := make([]byte, vault.KeySize)
	if _, err := rand.Read(vkey); err != nil {
		t.Fatalf("rand: %v", err)
	}
	v, err := vault.New(vkey)
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	repo.SetVault(v)

	t.Cleanup(func() { SetClaudeThinkingPersistence(nil) })
	ClearClaudeThinkingStore()
	SetClaudeThinkingPersistence(repo)

	valid1 := findEnvelopeValue(t)
	valid2 := codexEnvelopePrefix + strings.Repeat("B", len(valid1)-len(codexEnvelopePrefix))
	if valid2 == valid1 {
		_ = codexNativeEnvelope(valid2) // same length, different chars — still must pass
	}
	if !codexNativeEnvelope(valid2) {
		t.Fatalf("derived second envelope failed the transport check")
	}

	scope := CodexReasoningScope{
		Provider: "codex", ConnectionID: "conn-1", Model: "gpt-5-codex",
		Session: "sess-1", Native: true,
	}
	output := []any{
		// grok-shaped id: must be excluded even though the envelope is valid.
		map[string]any{"type": "reasoning", "id": "rs_0123abcd-1234-5678-9abc-def012345678", "encrypted_content": valid1},
		// ordinary reasoning item: kept.
		map[string]any{"type": "reasoning", "id": "rs_7", "encrypted_content": valid2},
		// unknown value without the gAAAA envelope: dropped.
		map[string]any{"type": "reasoning", "id": "rs_8", "encrypted_content": "not-an-envelope"},
		// non-reasoning output: ignored.
		map[string]any{"type": "message", "role": "assistant", "content": []any{}},
	}
	if !CaptureCodexReasoning(output, scope) {
		t.Fatalf("CaptureCodexReasoning stored nothing")
	}

	owner := CodexReasoningOwner(scope)
	if owner == "" {
		t.Fatalf("owner digest is empty for a fully specified scope")
	}
	if _, ok, _ := repo.LoadThinking(ctx, "responses-owner", thinkingDigest(valid2)); !ok {
		t.Fatalf("envelope-valid reasoning was not stored as an owner record")
	}
	if _, ok, _ := repo.LoadThinking(ctx, "responses-owner", thinkingDigest(valid1)); ok {
		t.Fatalf("grok-shaped reasoning item must be excluded")
	}
	if _, ok, _ := repo.LoadThinking(ctx, "responses-owner", thinkingDigest("not-an-envelope")); ok {
		t.Fatalf("non-envelope value must be excluded")
	}

	// A different owner must not be able to re-capture (claim) a known value:
	// capture under a foreign scope stores nothing new.
	foreign := scope
	foreign.Session = "sess-other"
	if CaptureCodexReasoning(output, foreign) {
		t.Fatalf("foreign owner captured reasoning it does not own")
	}
	raw, ok, err := repo.LoadThinking(ctx, "responses-owner", thinkingDigest(valid2))
	if err != nil || !ok {
		t.Fatalf("known record vanished: %v", err)
	}
	if !strings.Contains(raw, CodexReasoningOwner(scope)) {
		t.Fatalf("owner record was overwritten by the foreign scope: %s", raw)
	}
}
