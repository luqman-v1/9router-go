package oauth

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

func TestSelectConnectionsNeedingRefresh(t *testing.T) {
	now := time.Now()
	mk := func(id, authType, data string) *models.ProviderConnection {
		return &models.ProviderConnection{ID: id, Provider: "kiro", AuthType: authType, Data: data}
	}

	tests := []struct {
		name string
		conn *models.ProviderConnection
		want bool
	}{
		{
			name: "expiring oauth connection is due",
			conn: mk("c1", "oauth", `{"refreshToken":"rt","expiresAt":"`+now.Add(10*time.Minute).UTC().Format(time.RFC3339)+`"}`),
			want: true,
		},
		{
			name: "fresh oauth connection is not due",
			conn: mk("c2", "oauth", `{"refreshToken":"rt","expiresAt":"`+now.Add(2*time.Hour).UTC().Format(time.RFC3339)+`"}`),
			want: false,
		},
		{
			name: "apikey connection is not due",
			conn: mk("c3", "apikey", `{"apiKey":"sk","expiresAt":"`+now.Add(time.Minute).UTC().Format(time.RFC3339)+`"}`),
			want: false,
		},
		{
			name: "missing refresh token is not due",
			conn: mk("c4", "oauth", `{"expiresAt":"`+now.Add(time.Minute).UTC().Format(time.RFC3339)+`"}`),
			want: false,
		},
		{
			name: "missing expiry is not due",
			conn: mk("c5", "oauth", `{"refreshToken":"rt"}`),
			want: false,
		},
		{
			name: "parked connection is not retried on every tick",
			conn: mk("c6", "oauth", `{"refreshToken":"rt","expiresAt":"`+now.Add(time.Minute).UTC().Format(time.RFC3339)+`","oauthLockedUntil":"`+now.Add(20*time.Minute).UTC().Format(time.RFC3339)+`"}`),
			want: false,
		},
		{
			name: "expired park lets the connection back in",
			conn: mk("c7", "oauth", `{"refreshToken":"rt","expiresAt":"`+now.Add(time.Minute).UTC().Format(time.RFC3339)+`","oauthLockedUntil":"`+now.Add(-time.Minute).UTC().Format(time.RFC3339)+`"}`),
			want: true,
		},
		{
			name: "malformed park is not due-blocking",
			conn: mk("c8", "oauth", `{"refreshToken":"rt","expiresAt":"`+now.Add(time.Minute).UTC().Format(time.RFC3339)+`","oauthLockedUntil":"soon"}`),
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SelectConnectionsNeedingRefresh([]*models.ProviderConnection{tt.conn}, now)
			if (len(got) > 0) != tt.want {
				t.Errorf("due = %v, want %v", len(got) > 0, tt.want)
			}
		})
	}
}

func TestRefreshKiroRegistered(t *testing.T) {
	if Get("kiro") == nil {
		t.Fatal("kiro refresher not registered")
	}
}

func TestRefreshKiroRejectsInvalidRegion(t *testing.T) {
	_, err := refreshKiro(context.Background(), &Params{
		RefreshToken:         "rt",
		ProviderSpecificData: map[string]string{"clientId": "cid", "clientSecret": "cs", "region": "evil;region"},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid region") {
		t.Errorf("expected invalid region error, got %v", err)
	}
}

func setupBackgroundRepo(t *testing.T) *db.Repo {
	t.Helper()
	database, err := db.OpenDatabase(filepath.Join(t.TempDir(), "bg_oauth.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase failed: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	const schema = `
	CREATE TABLE IF NOT EXISTS providerConnections (
		id TEXT PRIMARY KEY,
		provider TEXT NOT NULL,
		authType TEXT NOT NULL,
		name TEXT,
		email TEXT,
		priority INTEGER,
		isActive INTEGER DEFAULT 1,
		data TEXT NOT NULL DEFAULT '{}',
		createdAt TEXT NOT NULL DEFAULT (datetime('now')),
		updatedAt TEXT NOT NULL DEFAULT (datetime('now'))
	);`
	if _, err := database.Exec(schema); err != nil {
		t.Fatalf("exec schema failed: %v", err)
	}
	if err := db.EnsureAdditiveColumns(database); err != nil {
		t.Fatalf("EnsureAdditiveColumns failed: %v", err)
	}
	return db.NewRepo(database)
}

func TestRefreshBackgroundConnection_SkipsAlreadyRefreshedRow(t *testing.T) {
	ResetRefreshSlots()
	ResetRefreshCache()
	const prov = "bg-lock-skip-test"
	var calls atomic.Int32
	Register(prov, func(ctx context.Context, p *Params) (*TokenResult, error) {
		calls.Add(1)
		return nil, &providers.OAuthRefreshError{Status: http.StatusUnauthorized, Body: "invalid_grant"}
	})
	t.Cleanup(func() {
		Unregister(prov)
		ResetRefreshSlots()
		ResetRefreshCache()
	})

	repo := setupBackgroundRepo(t)
	freshPayload, _ := json.Marshal(map[string]any{
		"accessToken":  "fresh-at",
		"refreshToken": "fresh-rt",
		"expiresAt":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
	})
	prio := 1
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-bg-skip", prov, "oauth", "Fresh", &prio, string(freshPayload)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	refreshBackgroundConnection(context.Background(), repo, ConnectionNeedingRefresh{
		ID:           "conn-bg-skip",
		Provider:     prov,
		RefreshToken: "stale-rt",
		AccessToken:  "stale-at",
	})

	if got := calls.Load(); got != 0 {
		t.Fatalf("refresher called %d times on already-fresh row, want 0", got)
	}
	conn, err := repo.GetProviderConnectionByID("conn-bg-skip")
	if err != nil {
		t.Fatalf("read connection: %v", err)
	}
	if _, locked := db.ConnectionOAuthLockUntil(conn.Data); locked {
		t.Fatal("healthy refreshed connection was wrongly parked for OAuth failure")
	}
}

func TestRefreshBackgroundConnection_SerializesWithRefreshLock(t *testing.T) {
	ResetRefreshSlots()
	ResetRefreshCache()
	const prov = "bg-lock-race-test"
	var calls atomic.Int32
	Register(prov, func(ctx context.Context, p *Params) (*TokenResult, error) {
		calls.Add(1)
		return nil, &providers.OAuthRefreshError{Status: http.StatusUnauthorized, Body: "invalid_grant"}
	})
	t.Cleanup(func() {
		Unregister(prov)
		ResetRefreshSlots()
		ResetRefreshCache()
	})

	repo := setupBackgroundRepo(t)
	expiringPayload, _ := json.Marshal(map[string]any{
		"accessToken":  "initial-at",
		"refreshToken": "initial-rt",
		"expiresAt":    time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
	})
	prio := 1
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-bg-race", prov, "oauth", "Race", &prio, string(expiringPayload)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	inLock := make(chan struct{})
	releaseLock := make(chan struct{})
	var lockWG sync.WaitGroup
	lockWG.Add(1)
	go func() {
		defer lockWG.Done()
		_ = WithRefreshLock("conn-bg-race", func() error {
			close(inLock)
			<-releaseLock
			rotated, _ := json.Marshal(map[string]any{
				"accessToken":  "chat-at",
				"refreshToken": "chat-rt",
				"expiresAt":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			})
			return repo.UpdateConnectionData(context.Background(), "conn-bg-race", string(rotated))
		})
	}()

	<-inLock
	bgDone := make(chan struct{})
	go func() {
		defer close(bgDone)
		refreshBackgroundConnection(context.Background(), repo, ConnectionNeedingRefresh{
			ID:           "conn-bg-race",
			Provider:     prov,
			RefreshToken: "initial-rt",
			AccessToken:  "initial-at",
		})
	}()

	// Keep the lock held long enough for an unlocked caller to enter Refresh.
	time.Sleep(40 * time.Millisecond)
	close(releaseLock)
	lockWG.Wait()
	<-bgDone

	if got := calls.Load(); got != 0 {
		t.Fatalf("background refresh ran %d times despite concurrent lock owner refreshing row, want 0", got)
	}
	conn, err := repo.GetProviderConnectionByID("conn-bg-race")
	if err != nil {
		t.Fatalf("read connection: %v", err)
	}
	if _, locked := db.ConnectionOAuthLockUntil(conn.Data); locked {
		t.Fatal("connection wrongly parked after lock owner rotated grant")
	}
	if !strings.Contains(conn.Data, "chat-rt") {
		t.Fatal("concurrent rotated refresh token was not preserved")
	}
}

// GHSA-gchx-v9mh-5rg8: a refresh already in flight when the operator
// reconnects must not overwrite the newer grant (success path) nor park the
// reconnected account (dead-grant path). The mock refresher plays the
// reconnect by rewriting the row mid-exchange.
func TestRefreshBackgroundConnection_SnapshotGuard(t *testing.T) {
	for _, mode := range []string{"reconnect-success", "reconnect-dead", "rotate"} {
		t.Run(mode, func(t *testing.T) {
			ResetRefreshSlots()
			ResetRefreshCache()
			const prov = "bg-snapshot-guard-test"
			repo := setupBackgroundRepo(t)
			id := "conn-bg-snapshot-" + mode
			prio := 1
			seed := `{"accessToken":"old","refreshToken":"initial","expiresAt":"2000-01-01T00:00:00Z","oauthFailureCount":3,"testStatus":"error"}`
			if err := repo.CreateProviderConnectionFull(context.Background(), id, prov, "oauth", id, &prio, seed); err != nil {
				t.Fatalf("seed connection: %v", err)
			}
			Register(prov, func(ctx context.Context, p *Params) (*TokenResult, error) {
				if mode != "rotate" {
					if err := repo.UpdateConnectionData(ctx, id, `{"accessToken":"reconnected","refreshToken":"new-grant"}`); err != nil {
						t.Errorf("reconnect write: %v", err)
					}
				}
				if mode == "reconnect-dead" {
					return nil, &providers.OAuthRefreshError{Status: http.StatusUnauthorized, Body: "invalid_grant"}
				}
				return &TokenResult{AccessToken: "rotated", RefreshToken: "next", ExpiresIn: 3600}, nil
			})
			t.Cleanup(func() {
				Unregister(prov)
				ResetRefreshSlots()
				ResetRefreshCache()
			})

			refreshBackgroundConnection(context.Background(), repo, ConnectionNeedingRefresh{ID: id, Provider: prov})

			conn, err := repo.GetProviderConnectionByID(id)
			if err != nil || conn == nil {
				t.Fatalf("read connection: %v", err)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(conn.Data), &got); err != nil {
				t.Fatalf("decode data: %v", err)
			}
			switch mode {
			case "rotate":
				if got["refreshToken"] != "next" || got["oauthFailureCount"] != float64(0) || got["oauthLockedUntil"] != nil {
					t.Fatalf("rotation or quarantine clear lost: %v", got)
				}
			default:
				if got["accessToken"] != "reconnected" || got["refreshToken"] != "new-grant" {
					t.Fatalf("stale refresh overwrote reconnected grant: %v", got)
				}
				if db.ConnectionRequiresReauth(conn.Data) {
					t.Fatal("stale dead-grant parked the reconnected account")
				}
				if _, locked := db.ConnectionOAuthLockUntil(conn.Data); locked {
					t.Fatal("stale refresh locked the reconnected account")
				}
			}
		})
	}
}
