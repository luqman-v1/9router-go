package db

import (
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/vault"
)

// reconnectEnv is a Repo over a throwaway file database with a vault attached,
// the same shape migrationEnv builds. The vault is on because the reconnect
// merge's sealed-column guard is its whole point.
func reconnectEnv(t *testing.T) *Repo {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, cleanup := setupTestDBAt(t, path)
	t.Cleanup(cleanup)
	v, err := vault.New([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("build vault: %v", err)
	}
	repo := NewRepo(database)
	repo.SetVault(v)
	return repo
}

// seedReconnectRow stores one OAuth row whose payload carries the operator-owned
// fields a reconnect must not touch (proxyPoolId, testStatus) plus a saved
// refresh token, and returns the row id. It creates first, then renews, so the
// credentials go through the real seal path exactly as a fresh import does.
func seedReconnectRow(t *testing.T, repo *Repo, connID, email string) {
	t.Helper()
	priority := 50
	data := `{"accessToken":"at-old","apiKey":"sk-old","refreshToken":"rt-old",` +
		`"email":"` + email + `","testStatus":"ok","providerSpecificData":{"proxyPoolId":"pool-1"}}`
	if err := repo.CreateProviderConnectionFull(t.Context(), connID, "gemini-cli", "oauth", "Person", &priority, data); err != nil {
		t.Fatalf("seed %s: %v", connID, err)
	}
}

func rawReconnectData(t *testing.T, repo *Repo, connID string) string {
	t.Helper()
	var data string
	if err := repo.RawDB().QueryRow(`SELECT data FROM providerConnections WHERE id = ?`, connID).Scan(&data); err != nil {
		t.Fatalf("read raw data %s: %v", connID, err)
	}
	return data
}

// TestMergeReconnectOAuthData_RotatesAndPreserves pins the write-time merge:
// the refreshed credentials must seal into the sealed columns (never plaintext
// at rest), the single-row reader must hydrate them back, an omitted refresh
// token must be preserved, and operator-owned fields must survive the write.
func TestMergeReconnectOAuthData_RotatesAndPreserves(t *testing.T) {
	repo := reconnectEnv(t)
	const connID = "conn-reconnect-merge"
	seedReconnectRow(t, repo, connID, "person@example.com")

	err := repo.MergeReconnectOAuthData(t.Context(), connID, "gemini-cli", "oauth",
		"person@example.com", map[string]any{
			"accessToken": "at-rotated",
			"apiKey":      "sk-rotated",
			// refreshToken intentionally absent: the stored one is kept.
		})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	raw := rawReconnectData(t, repo, connID)
	if strings.Contains(raw, "at-rotated") || strings.Contains(raw, "sk-rotated") {
		t.Fatalf("rotated credential sits plaintext in data at rest: %s", raw)
	}
	if strings.Contains(raw, "rt-old") {
		t.Fatalf("stored refresh token sits plaintext in data at rest: %s", raw)
	}
	raw = rawReconnectData(t, repo, connID)
	if !strings.Contains(raw, "pool-1") || !strings.Contains(raw, "testStatus") {
		t.Errorf("operator-owned fields lost across the merge: %s", raw)
	}

	got, err := repo.GetProviderConnectionByID(connID)
	if err != nil || got == nil {
		t.Fatalf("reload: %v", err)
	}
	if !strings.Contains(got.Data, "at-rotated") {
		t.Errorf("single-row reader did not hydrate the rotated access token: %s", got.Data)
	}
	if !strings.Contains(got.Data, "rt-old") {
		t.Errorf("omitted refresh token was not preserved: %s", got.Data)
	}
}

// TestMergeReconnectOAuthData_OperatorEditDuringFlowSurvives is the review's
// stale-snapshot blocker: an edit that lands between authorize and the
// token exchange must win over the payload the reconnect request started with.
func TestMergeReconnectOAuthData_OperatorEditDuringFlowSurvives(t *testing.T) {
	repo := reconnectEnv(t)
	const connID = "conn-reconnect-edit"
	seedReconnectRow(t, repo, connID, "person@example.com")

	// The operator's console edit lands while the popup is open: a new proxy
	// pool and a fresh testStatus, both through the real overwrite path.
	edited := `{"accessToken":"at-old","apiKey":"sk-old","refreshToken":"rt-old",` +
		`"email":"person@example.com","testStatus":"probing","providerSpecificData":{"proxyPoolId":"pool-7"}}`
	if err := repo.ReplaceProviderConnectionPayload(t.Context(), connID, "Person", edited); err != nil {
		t.Fatalf("operator edit: %v", err)
	}

	err := repo.MergeReconnectOAuthData(t.Context(), connID, "gemini-cli", "oauth",
		"person@example.com", map[string]any{"accessToken": "at-rotated"})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	raw := rawReconnectData(t, repo, connID)
	if !strings.Contains(raw, "pool-7") || !strings.Contains(raw, "probing") {
		t.Fatalf("the operator's mid-flow edit was clobbered: %s", raw)
	}
	got, _ := repo.GetProviderConnectionByID(connID)
	if !strings.Contains(got.Data, "at-rotated") {
		t.Errorf("the rotated access token was not stored: %s", got.Data)
	}
}

// TestMergeReconnectOAuthData_RejectsIdentityDriftWithoutWrite pins the guard:
// when the stored account no longer matches the identity the flow was
// authorized against, zero rows change — the JSON and the sealed columns are
// byte-for-byte untouched and no credential is written.
func TestMergeReconnectOAuthData_RejectsIdentityDriftWithoutWrite(t *testing.T) {
	repo := reconnectEnv(t)
	const connID = "conn-reconnect-drift"
	seedReconnectRow(t, repo, connID, "person@example.com")

	before := rawReconnectData(t, repo, connID)
	var beforePair sealedSnapshot
	if err := repo.RawDB().QueryRow(`SELECT `+sealedColumns+` FROM providerConnections WHERE id = ?`, connID).
		Scan(&beforePair[0], &beforePair[1], &beforePair[2], &beforePair[3], &beforePair[4], &beforePair[5]); err != nil {
		t.Fatalf("read sealed pair: %v", err)
	}

	err := repo.MergeReconnectOAuthData(t.Context(), connID, "gemini-cli", "oauth",
		"someone-else@example.com", map[string]any{"accessToken": "at-should-not-land"})
	if err == nil {
		t.Fatal("expected identity-drift rejection, got nil")
	}

	after := rawReconnectData(t, repo, connID)
	if after != before {
		t.Errorf("JSON changed despite a rejected merge:\n before=%s\n after =%s", before, after)
	}
	if strings.Contains(after, "at-should-not-land") {
		t.Errorf("unsecret credential landed despite a rejected merge: %s", after)
	}
	var afterPair sealedSnapshot
	if err := repo.RawDB().QueryRow(`SELECT `+sealedColumns+` FROM providerConnections WHERE id = ?`, connID).
		Scan(&afterPair[0], &afterPair[1], &afterPair[2], &afterPair[3], &afterPair[4], &afterPair[5]); err != nil {
		t.Fatalf("re-read sealed pair: %v", err)
	}
	if afterPair != beforePair {
		t.Errorf("sealed columns changed despite a rejected merge:\n before=%v\n after =%v", beforePair, afterPair)
	}
}

// TestMergeReconnectOAuthData_Vaultless install still renews in place: a
// deployment with no master key stores exactly as much as it did before, and
// the identity guard still rejects a foreign account.
func TestMergeReconnectOAuthData_Vaultless(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.sqlite")
	database, cleanup := setupTestDBAt(t, path)
	t.Cleanup(cleanup)
	repo := NewRepo(database)

	const connID = "conn-reconnect-plain"
	priority := 10
	data := `{"accessToken":"at-old","apiKey":"sk-old","email":"person@example.com","keep":"yes"}`
	if err := repo.CreateProviderConnectionFull(t.Context(), connID, "gemini-cli", "oauth", "Person", &priority, data); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := repo.MergeReconnectOAuthData(t.Context(), connID, "gemini-cli", "oauth",
		"person@example.com", map[string]any{"accessToken": "at-rotated", "apiKey": "sk-rotated"}); err != nil {
		t.Fatalf("merge: %v", err)
	}
	raw := rawReconnectData(t, repo, connID)
	for _, want := range []string{"at-rotated", "sk-rotated", "\"keep\":\"yes\""} {
		if !strings.Contains(raw, want) {
			t.Errorf("vault-less merge lost %q: %s", want, raw)
		}
	}
	if err := repo.MergeReconnectOAuthData(t.Context(), connID, "gemini-cli", "oauth",
		"someone-else@example.com", map[string]any{"accessToken": "nope"}); err == nil {
		t.Error("vault-less merge accepted a foreign account")
	}
}

// sealedSnapshot holds one row's three sealed column pairs.
type sealedSnapshot [6]string
