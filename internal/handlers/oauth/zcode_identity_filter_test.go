package oauth

import (
	"context"
	"path/filepath"
	"testing"

	"9router/proxy/internal/db"
)

// zcodeExistingIdentity reads the ACTIVE zcode rows: a row the operator
// disabled must not supply the identity (deviceId, sessionSeed) a new sign-in
// preserves, and the boolean flag must round-trip through the bound bool the
// query binds. The comparison used to be the SQLite `isActive = 1` literal.
func TestZcodeExistingIdentitySkipsDisabledRows(t *testing.T) {
	conn, err := db.OpenDatabase(filepath.Join(t.TempDir(), "zcode.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	repo := db.NewRepo(conn)

	seed := func(id string, active bool) {
		t.Helper()
		payload := `{"email":"person@example.com","providerSpecificData":{"deviceId":"` + id + `","sessionSeed":"seed-` + id + `"}}`
		priority := 1
		if err := repo.CreateProviderConnectionFull(context.Background(), id, "zcode", "oauth", "row "+id, &priority, payload); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
		if !active {
			if _, err := repo.RawDB().Exec(`UPDATE providerConnections SET isActive = ? WHERE id = ?`, false, id); err != nil {
				t.Fatalf("disable %s: %v", id, err)
			}
		}
	}
	seed("zc-active", true)
	seed("zc-disabled", false)

	id, psd := zcodeExistingIdentity(context.Background(), repo.RawDB(), "person@example.com")
	if id != "zc-active" {
		t.Errorf("identity id = %q, want the active row", id)
	}
	if psd["deviceId"] != "zc-active" {
		t.Errorf("identity psd = %v, want the active row's deviceId", psd)
	}
}
