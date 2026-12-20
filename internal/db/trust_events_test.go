package db

import (
	"context"
	"os"
	"testing"
)

// Trust-inbox repo tests (issue #2664). The dedupe, level thresholds and
// clear/re-arm semantics are the ported Pro contract; the behavioral red for
// the HTTP surface lives in internal/handlers/dashboard (route-level) and the
// producer wiring reds in the middleware and dashboard packages.

func TestRecordTrustEventDedupesWhileUnread(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	subject := "key-1"

	id, err := r.RecordTrustEvent(ctx, TrustEvent{
		Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &subject, Title: "first",
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}

	t.Run("same kind+subject+level dedupes into the live unread event", func(t *testing.T) {
		again, err := r.RecordTrustEvent(ctx, TrustEvent{
			Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &subject, Title: "second",
		})
		if err != nil {
			t.Fatalf("re-record: %v", err)
		}
		if again != id {
			t.Errorf("re-record = id %d, want the unread event's %d", again, id)
		}
		if n, _ := r.TrustUnreadCount(ctx); n != 1 {
			t.Errorf("unread = %d, want 1 (dedupe must not add rows)", n)
		}
	})

	t.Run("a different level or subject records a separate event", func(t *testing.T) {
		critical := subject
		idCrit, err := r.RecordTrustEvent(ctx, TrustEvent{
			Kind: TrustEventKindQuota, Level: TrustEventLevelCritical, Subject: &critical, Title: "crit",
		})
		if err != nil {
			t.Fatalf("critical record: %v", err)
		}
		if idCrit == id {
			t.Errorf("critical event deduped against the warn one (id %d)", idCrit)
		}
		other := "key-2"
		idOther, err := r.RecordTrustEvent(ctx, TrustEvent{
			Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &other, Title: "other",
		})
		if err != nil {
			t.Fatalf("other subject record: %v", err)
		}
		if idOther == id {
			t.Errorf("another subject's event deduped against key-1's (id %d)", idOther)
		}
	})

	t.Run("marking read re-arms the condition", func(t *testing.T) {
		if ok, err := r.MarkTrustEventRead(ctx, id); err != nil || !ok {
			t.Fatalf("mark read = %v, %v; want true, nil", ok, err)
		}
		rearmed, err := r.RecordTrustEvent(ctx, TrustEvent{
			Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &subject, Title: "third",
		})
		if err != nil {
			t.Fatalf("re-arm record: %v", err)
		}
		if rearmed == id {
			t.Errorf("event after read re-used the read row's id %d", rearmed)
		}
	})

	t.Run("kind and title are required", func(t *testing.T) {
		if _, err := r.RecordTrustEvent(ctx, TrustEvent{Kind: "", Title: "x"}); err == nil {
			t.Error("missing kind accepted")
		}
		if _, err := r.RecordTrustEvent(ctx, TrustEvent{Kind: "quota", Title: ""}); err == nil {
			t.Error("missing title accepted")
		}
	})
}

func TestQuotaPressureLevels(t *testing.T) {
	tests := []struct {
		name     string
		used     int64
		cap      int64
		wantData string
	}{
		{"below warn threshold", 79, 100, ""},
		{"exactly 80% warns", 80, 100, TrustEventLevelWarn},
		{"90% warns", 90, 100, TrustEventLevelWarn},
		{"at the cap is critical", 100, 100, TrustEventLevelCritical},
		{"past the cap is critical", 120, 100, TrustEventLevelCritical},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := quotaPressureLevel(tt.used, tt.cap); got != tt.wantData {
				t.Errorf("quotaPressureLevel(%d, %d) = %q, want %q", tt.used, tt.cap, got, tt.wantData)
			}
		})
	}
}

func TestRecordQuotaPressureWarnsClearsAndRearms(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	subject := "key-quota"

	// Below the threshold with no event: nothing recorded, nothing cleared.
	r.RecordQuotaPressure(ctx, subject, 10, 100, "tokens")
	if n, _ := r.TrustUnreadCount(ctx); n != 0 {
		t.Fatalf("below-threshold first call recorded %d events, want 0", n)
	}

	// 90%: warn, with the used/cap pair in the title.
	r.RecordQuotaPressure(ctx, subject, 90, 100, "tokens")
	events, err := r.ListTrustEvents(ctx, true, 100)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(events) != 1 || events[0].Level != TrustEventLevelWarn {
		t.Fatalf("events = %+v, want one warn event", events)
	}
	if events[0].Title != "key-quota at 90% of its tokens cap (90/100)" {
		t.Errorf("warn title = %q", events[0].Title)
	}
	if events[0].Subject == nil || *events[0].Subject != subject {
		t.Errorf("subject = %v, want %q", events[0].Subject, subject)
	}

	// At the cap: critical is a separate level, so it joins the unread warn.
	r.RecordQuotaPressure(ctx, subject, 100, 100, "tokens")
	events, _ = r.ListTrustEvents(ctx, true, 100)
	if len(events) != 2 {
		t.Fatalf("after cap event list has %d unread, want warn+critical", len(events))
	}

	// Usage drops back below the threshold: both clear (re-arm), and the
	// next pressure reading records fresh events again.
	r.RecordQuotaPressure(ctx, subject, 10, 100, "tokens")
	if n, _ := r.TrustUnreadCount(ctx); n != 0 {
		t.Fatalf("below-threshold clear left %d unread, want 0", n)
	}
	before, _ := r.ListTrustEvents(ctx, false, 100)
	r.RecordQuotaPressure(ctx, subject, 90, 100, "tokens")
	events, _ = r.ListTrustEvents(ctx, true, 100)
	if len(events) != 1 {
		t.Fatalf("re-armed record left %d unread, want 1", len(events))
	}
	for _, ev := range before {
		if ev.ID == events[0].ID {
			t.Errorf("re-armed event re-used cleared row id %d", ev.ID)
		}
	}
}

func TestRecordRepeatedFailedSignins(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	ip := "203.0.113.77"

	r.RecordRepeatedFailedSignins(ctx, ip, 4)
	if n, _ := r.TrustUnreadCount(ctx); n != 0 {
		t.Fatalf("4 fails recorded %d events, want none below the threshold", n)
	}

	r.RecordRepeatedFailedSignins(ctx, ip, 5)
	events, err := r.ListTrustEvents(ctx, true, 100)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("5 fails recorded %d events, want 1", len(events))
	}
	ev := events[0]
	if ev.Kind != TrustEventKindSecurity || ev.Level != TrustEventLevelCritical {
		t.Errorf("event kind/level = %s/%s, want security/critical", ev.Kind, ev.Level)
	}
	if ev.Title != "Repeated failed sign-ins from "+ip {
		t.Errorf("title = %q", ev.Title)
	}

	// More failures while the event is unread dedupe into it.
	r.RecordRepeatedFailedSignins(ctx, ip, 6)
	if n, _ := r.TrustUnreadCount(ctx); n != 1 {
		t.Errorf("repeat at 6 fails left %d unread, want the deduped 1", n)
	}
}

func TestListTrustEventsFiltersAndOrders(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()
	read := "read-me"
	if _, err := r.RecordTrustEvent(ctx, TrustEvent{Kind: TrustEventKindJob, Title: "older unread"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	unreadID, err := r.RecordTrustEvent(ctx, TrustEvent{Kind: TrustEventKindJob, Title: "newest unread"})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	readID, err := r.RecordTrustEvent(ctx, TrustEvent{Kind: TrustEventKindJob, Subject: &read, Title: "soon read"})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := r.MarkTrustEventRead(ctx, readID); err != nil {
		t.Fatalf("mark read: %v", err)
	}

	all, err := r.ListTrustEvents(ctx, false, 100)
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("list all = %d rows, want 3", len(all))
	}
	// Newest first. createdAt is second-precision, so same-second inserts tie
	// and break by id DESC; both orderings agree that the ids must appear
	// strictly descending here (ids grow with insertion time).
	if all[0].ID != readID || all[1].ID != unreadID || all[2].ID == readID || all[2].ID == unreadID {
		t.Errorf("order = [%d %d %d], want newest-first (%d, %d, ...)", all[0].ID, all[1].ID, all[2].ID, readID, unreadID)
	}

	unread, err := r.ListTrustEvents(ctx, true, 100)
	if err != nil {
		t.Fatalf("list unread: %v", err)
	}
	if len(unread) != 2 {
		t.Fatalf("list unread = %d rows, want 2", len(unread))
	}
	for _, ev := range unread {
		if ev.Read {
			t.Errorf("unreadOnly list returned read event %d", ev.ID)
		}
	}

	limited, err := r.ListTrustEvents(ctx, false, 1)
	if err != nil {
		t.Fatalf("list limited: %v", err)
	}
	if len(limited) != 1 {
		t.Errorf("limit=1 returned %d rows, want 1", len(limited))
	}
}

// TestRecordTrustEventPGReturnsInsertedID is the #2808 regression: pgx does
// not answer LastInsertId, so on PostgreSQL RecordTrustEvent committed the
// row and then failed, and the dashboard intake mapped the phantom error to a
// 500. The id must come back through the row itself, the way
// prompt_templates.go reads its insert id back — the dedupe SELECT above the
// INSERT found no unread event for the triple, so the inserted row is the
// newest unread one for it.
func TestRecordTrustEventPGReturnsInsertedID(t *testing.T) {
	pgDSN := os.Getenv("TEST_PG_DSN")
	if pgDSN == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG insert-id regression")
	}
	conn, err := OpenDatabase(pgDSN)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := EnsureCoreSchema(conn); err != nil {
		t.Fatalf("schema: %v", err)
	}
	r := NewRepo(conn)
	ctx := context.Background()
	subject := "pg-2808"

	id, err := r.RecordTrustEvent(ctx, TrustEvent{
		Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &subject, Title: "first",
	})
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if id == 0 {
		t.Fatal("record returned id 0, want the inserted row's id")
	}
	again, err := r.RecordTrustEvent(ctx, TrustEvent{
		Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &subject, Title: "dedupe",
	})
	if err != nil {
		t.Fatalf("re-record: %v", err)
	}
	if again != id {
		t.Errorf("re-record = id %d, want the unread event's %d", again, id)
	}
	// Leave the shared container as this test found it.
	if _, err := conn.Exec(`DELETE FROM trustEvents WHERE kind = ? AND COALESCE(subject, '') = ?`, TrustEventKindQuota, subject); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
}

// TestTrustEventsPGDifferential is the §4.H.4 differential: the same
// record/list/mark/clear cycle runs on SQLite and PostgreSQL 16 and both
// engines must agree on every field, including the 0/1-vs-BOOLEAN read
// column. Skipped without TEST_PG_DSN; CI's pg-smoke job sets it.
func TestTrustEventsPGDifferential(t *testing.T) {
	pgDSN := os.Getenv("TEST_PG_DSN")
	if pgDSN == "" {
		t.Skip("TEST_PG_DSN not set; skipping PG differential")
	}
	run := func(t *testing.T, dsn string) []TrustEvent {
		conn, err := OpenDatabase(dsn)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := EnsureCoreSchema(conn); err != nil {
			t.Fatalf("schema: %v", err)
		}
		r := NewRepo(conn)
		ctx := context.Background()
		subject := "diff-key"
		sptr := func(s string) *string { return &s }
		id, err := r.RecordTrustEvent(ctx, TrustEvent{
			Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &subject,
			Title: "diff warn", Detail: sptr("detail"),
		})
		if err != nil {
			t.Fatalf("record: %v", err)
		}
		if _, err := r.RecordTrustEvent(ctx, TrustEvent{
			Kind: TrustEventKindQuota, Level: TrustEventLevelWarn, Subject: &subject, Title: "dedupe",
		}); err != nil {
			t.Fatalf("dedupe record: %v", err)
		}
		if n, _ := r.TrustUnreadCount(ctx); n != 1 {
			t.Fatalf("unread = %d, want 1", n)
		}
		if ok, err := r.MarkTrustEventRead(ctx, id); err != nil || !ok {
			t.Fatalf("mark read = %v, %v", ok, err)
		}
		r.RecordQuotaPressure(ctx, subject, 90, 100, "tokens")
		events, err := r.ListTrustEvents(ctx, true, 100)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		return events
	}

	sqliteEvents := run(t, "")
	pgEvents := run(t, pgDSN)
	if len(sqliteEvents) != 1 || len(pgEvents) != 1 {
		t.Fatalf("event counts diverge: sqlite=%d pg=%d, want 1/1", len(sqliteEvents), len(pgEvents))
	}
	s, p := sqliteEvents[0], pgEvents[0]
	if s.Kind != p.Kind || s.Level != p.Level || s.Title != p.Title ||
		s.Subject == nil || p.Subject == nil || *s.Subject != *p.Subject ||
		s.Detail == nil || p.Detail == nil || *s.Detail != *p.Detail ||
		s.Read != p.Read || s.CreatedAt == "" || p.CreatedAt == "" {
		t.Errorf("engines disagree:\nsqlite: %+v\npg:     %+v", s, p)
	}
}
