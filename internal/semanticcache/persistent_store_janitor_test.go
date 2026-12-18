package semanticcache

import (
	"database/sql"
	"testing"
	"time"
)

// The janitor must be opt-in per boot: ChatHandler is also constructed for
// short-lived dashboard sub-handlers, and one janitor goroutine per
// construction accumulated until the integration suite spent its whole
// budget parked on their tickers (main's own CI run 50276851238 hung there).
func TestNewPersistentStoreDoesNotStartJanitorUntilAsked(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	store := NewPersistentStore(db, 10, time.Hour)
	if store.janitorStarted() {
		t.Fatal("construction started the janitor; transient handlers leak one goroutine each")
	}
	store.StartJanitor()
	if !store.janitorStarted() {
		t.Fatal("StartJanitor did not start the janitor")
	}
	store.StartJanitor() // idempotent: a second boot path must not add one
	if n := store.janitorCount(); n != 1 {
		t.Fatalf("janitor count = %d, want 1", n)
	}
}
