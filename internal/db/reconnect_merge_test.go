package db

import (
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/vault"
)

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

type sealedSnapshot [6]string

func TestMergeReconnectOAuthData_Quarantine(t *testing.T) {
	testReconnectQuarantine(t, reconnectEnv(t))
}

func testReconnectQuarantine(t *testing.T, repo *Repo) {
	for _, status := range []string{providers.StatusReauthRequired, "operator-status"} {
		t.Run(status, func(t *testing.T) {
			id := "reconnect-quarantine-" + status
			const email = "user@example.com"
			data := `{"email":"user@example.com","accessToken":"old","refreshToken":"grant","testStatus":"` + status + `","oauthLockedUntil":"2099-01-01T00:00:00Z","oauthFailureCount":2,"accountLockedUntil":"2099-01-01T00:00:00Z","rateLimitedUntil":"2099-01-01T00:00:00Z","modelLock_example":"locked"}`
			if err := repo.CreateProviderConnectionFull(t.Context(), id, "gemini-cli", "oauth", id, nil, data); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := repo.DeleteProviderConnection(id); err != nil {
					t.Error(err)
				}
			})
			if err := repo.MergeReconnectOAuthData(t.Context(), id, "gemini-cli", "oauth", email, map[string]any{"accessToken": "new"}); err != nil {
				t.Fatal(err)
			}
			got, ok := decodeObject(rawReconnectData(t, repo, id))
			if !ok || got["oauthLockedUntil"] != nil || got["oauthFailureCount"] != float64(0) || got["testStatus"] == providers.StatusReauthRequired {
				t.Error("OAuth quarantine survived reconnect")
			}
			if status != providers.StatusReauthRequired && got["testStatus"] != status || got["modelLock_example"] != "locked" || got["accountLockedUntil"] == nil || got["rateLimitedUntil"] == nil {
				t.Error("reconnect changed unrelated status or locks")
			}
		})
	}
}

func TestOAuthDataCAS(t *testing.T) {
	testOAuthDataCAS(t, reconnectEnv(t))
}

func testOAuthDataCAS(t *testing.T, repo *Repo) {
	t.Helper()
	const id = "acp-email-less-refresh-cas"
	ctx := t.Context()
	if err := repo.CreateProviderConnectionFull(ctx, id, "agy-acp", "oauth", "ACP", nil, `{"accessToken":"old","refreshToken":"old-refresh","permissionMode":"plan"}`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repo.DeleteProviderConnection(id); err != nil {
			t.Error(err)
		}
	})
	before, err := repo.GetProviderConnectionByID(id)
	if err != nil || before == nil {
		t.Fatal(err)
	}
	const rotated = `{"accessToken":"rotated","refreshToken":"new-refresh","permissionMode":"plan"}`
	if err := repo.UpdateOAuthDataIfUnchanged(ctx, before, rotated); err != nil {
		t.Fatal(err)
	}
	raw, seals, err := repo.rawConnectionSnapshot(ctx, id)
	if err != nil || strings.Contains(raw, "rotated") || strings.Contains(raw, "new-refresh") || seals[2] == "" || seals[4] == "" {
		t.Fatalf("rotation not sealed: %v", err)
	}
	if err := repo.UpdateOAuthDataIfUnchanged(ctx, before, before.Data); err == nil {
		t.Fatal("accepted stale sealed material with unchanged JSON")
	}
	current, err := repo.GetProviderConnectionByID(id)
	if err != nil || current == nil || !strings.Contains(current.Data, "new-refresh") {
		t.Fatalf("lost rotated grant: %v", err)
	}
	if err := repo.UpdateConnectionData(ctx, id, `{"sourceConnection":"A"}`); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateOAuthDataIfUnchanged(ctx, current, rotated); err == nil {
		t.Fatal("accepted stale inline write after binding changed")
	}
	after, finalSeals, err := repo.rawConnectionSnapshot(ctx, id)
	if err != nil || !strings.Contains(after, "sourceConnection") || finalSeals != seals {
		t.Fatalf("guard changed JSON or sealed material: %v", err)
	}
}

func TestRecordConnectionOAuthFailureIfUnchanged(t *testing.T) {
	testRecordConnectionOAuthFailureIfUnchanged(t, reconnectEnv(t))
}

func testRecordConnectionOAuthFailureIfUnchanged(t *testing.T, repo *Repo) {
	t.Helper()
	ctx := t.Context()
	const id = "acp-dead-grant-cas"
	if err := repo.CreateProviderConnectionFull(ctx, id, "antigravity", "oauth", "AG", nil, `{"accessToken":"at-old","refreshToken":"rt-old"}`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repo.DeleteProviderConnection(id); err != nil {
			t.Error(err)
		}
	})
	before, err := repo.GetProviderConnectionByID(id)
	if err != nil || before == nil {
		t.Fatal(err)
	}
	deadErr := &providers.OAuthRefreshError{Status: 400, Body: `{"error":"invalid_grant"}`}
	if _, failures, err := repo.RecordConnectionOAuthFailureIfUnchanged(ctx, before, 400, deadErr); err != nil || failures != 1 {
		t.Fatalf("park unchanged row failed: failures=%d err=%v", failures, err)
	}
	raw, seals, err := repo.rawConnectionSnapshot(ctx, id)
	if err != nil || strings.Contains(raw, "at-old") || strings.Contains(raw, "rt-old") || seals[2] == "" || seals[4] == "" {
		t.Fatalf("parked row lost sealing: %v", err)
	}
	parked, err := repo.GetProviderConnectionByID(id)
	if err != nil || parked == nil || !ConnectionRequiresReauth(parked.Data) {
		t.Fatalf("unchanged row not parked: %v", err)
	}
	const rebound = `{"accessToken":"at-new","refreshToken":"rt-new"}`
	if err := repo.UpdateConnectionData(ctx, id, rebound); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.RecordConnectionOAuthFailureIfUnchanged(ctx, parked, 400, deadErr); err == nil {
		t.Fatal("stale dead-grant error parked rebound row")
	}
	after, err := repo.GetProviderConnectionByID(id)
	if err != nil || after == nil || ConnectionRequiresReauth(after.Data) || !strings.Contains(after.Data, "rt-new") {
		t.Fatalf("rebound row was parked or overwritten: err=%v data=%q", err, after.Data)
	}
	// Toggling isActive mid-exchange must reject both CAS rotation and dead-grant parking.
	if err := repo.UpdateProviderConnection(id, "AG", nil, false, after.Data); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateOAuthDataIfUnchanged(ctx, after, `{"accessToken":"at-stale","refreshToken":"rt-stale"}`); err == nil {
		t.Fatal("stale rotation succeeded after isActive toggled")
	}
	if _, _, err := repo.RecordConnectionOAuthFailureIfUnchanged(ctx, after, 400, deadErr); err == nil {
		t.Fatal("stale dead-grant park succeeded after isActive toggled")
	}
	disabled, err := repo.GetProviderConnectionByID(id)
	if err != nil || disabled == nil || disabled.IsActive != 0 || ConnectionRequiresReauth(disabled.Data) || !strings.Contains(disabled.Data, "rt-new") {
		t.Fatalf("disabled row was modified by stale CAS write: err=%v active=%d data=%q", err, disabled.IsActive, disabled.Data)
	}
}
