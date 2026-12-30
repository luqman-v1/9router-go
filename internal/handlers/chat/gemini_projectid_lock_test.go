package chat

import (
	"context"
	json "encoding/json/v2"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/proxy/oauth"
)

// storeAntigravityProjectID rewrites the whole Data blob from a fresh read of
// the row. It must run that read-modify-write under the same per-connection
// refresh lock the token refreshers hold: a refresh whose read precedes the
// project-id write but whose write follows it used to be clobbered, leaving
// the account on a rotated-away token.
func TestStoreAntigravityProjectIDSerialisesWithRefresh(t *testing.T) {
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	const connID = "conn-pid-race"
	insertOAuthConn(t, database, connID, 1, `{"accessToken":"stale-at-secret","refreshToken":"rt-secret"}`)

	repo := db.NewRepo(database)
	h := NewChatHandler(repo)
	ctx := context.Background()

	// The refresh writer, emulating refreshOAuthLocked: it holds the
	// per-connection refresh lock, reads the row, merges its rotated token and
	// persists. It parks between the read and the persist so the clobber
	// window stays open.
	writerRead := make(chan struct{})
	writerGate := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		_ = oauth.WithRefreshLock(connID, func() error {
			conn, err := repo.GetProviderConnectionByID(connID)
			if err != nil || conn == nil {
				return err
			}
			close(writerRead)
			<-writerGate
			var merged map[string]any
			_ = json.Unmarshal([]byte(conn.Data), &merged)
			merged["accessToken"] = "rotated-at-secret"
			raw, _ := json.Marshal(merged)
			return repo.UpdateConnectionData(ctx, connID, string(raw))
		})
	}()
	<-writerRead

	entered := make(chan struct{})
	gate := make(chan struct{})
	previous := storeProjectIDAfterGet
	storeProjectIDAfterGet = func() {
		close(entered)
		<-gate
	}
	t.Cleanup(func() { storeProjectIDAfterGet = previous })

	h.storeAntigravityProjectID(connID, "proj-from-lane")

	// Fixed code queues on the refresh lock and cannot reach the read while
	// the writer holds it; the unfixed unlocked path lands here promptly.
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
	}
	close(writerGate)
	<-writerDone
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("project-id read-modify-write never ran")
	}
	close(gate)

	// Both writes must survive: the project id and the rotated token.
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw := mustConnData(t, database, connID)
		var blob map[string]any
		if err := json.Unmarshal(raw, &blob); err != nil {
			t.Fatalf("unmarshal connection data: %v", err)
		}
		token, _ := blob["accessToken"].(string)
		if blob["projectId"] == "proj-from-lane" && token == "rotated-at-secret" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("connection data = %s, want projectId=proj-from-lane with accessToken=rotated-at-secret", raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
