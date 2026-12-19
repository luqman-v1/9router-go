package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// Trust-inbox quota-pressure producer tests (issue #2664). The axis-selection
// logic is tested against a stub recorder; the end-to-end path drives the real
// budgetCheck gate over a real repository, so a wiring regression fails here
// rather than only in the browser.

// stubPressureRecorder captures what the gate hands the inbox.
type stubPressureRecorder struct {
	calls []struct {
		subject string
		used    int64
		cap     int64
		kind    string
	}
}

func (s *stubPressureRecorder) RecordQuotaPressure(_ context.Context, subject string, used, cap int64, kind string) {
	s.calls = append(s.calls, struct {
		subject string
		used    int64
		cap     int64
		kind    string
	}{subject, used, cap, kind})
}

// SpendForKeySince satisfies budget.Reader; the stub never measures spend.
func (s *stubPressureRecorder) SpendForKeySince(context.Context, string, string) (budget.Spend, error) {
	return budget.Spend{}, nil
}

func TestRecordQuotaTrustEventsPicksDominantAxis(t *testing.T) {
	key := &models.APIKey{ID: "key-1", Key: "sk-dominant"}
	rec := &stubPressureRecorder{}

	t.Run("the armed axis closer to its ceiling becomes the event", func(t *testing.T) {
		rec.calls = nil
		d := budget.Decision{
			Spend:  budget.Spend{Micros: 50, Tokens: 90},
			Limits: budget.Limits{LimitMicros: 100, LimitTokens: 100},
		}
		recordQuotaTrustEvents(rec, key, d)
		if len(rec.calls) != 1 {
			t.Fatalf("recorded %d calls, want exactly one (dominant axis only)", len(rec.calls))
		}
		got := rec.calls[0]
		if got.subject != "key-1" || got.used != 90 || got.cap != 100 || got.kind != "tokens" {
			t.Errorf("call = %+v, want subject key-1 tokens 90/100", got)
		}
	})

	t.Run("no armed axis records nothing", func(t *testing.T) {
		rec.calls = nil
		recordQuotaTrustEvents(rec, key, budget.Decision{})
		if len(rec.calls) != 0 {
			t.Errorf("recorded %d calls for an unarmed budget, want 0", len(rec.calls))
		}
	})

	t.Run("an unnamed key records nothing", func(t *testing.T) {
		rec.calls = nil
		recordQuotaTrustEvents(rec, &models.APIKey{Key: "sk-x"},
			budget.Decision{Spend: budget.Spend{Tokens: 90}, Limits: budget.Limits{LimitTokens: 100}})
		if len(rec.calls) != 0 {
			t.Errorf("recorded %d calls without an api key id, want 0", len(rec.calls))
		}
	})
}

// trustInboxTestRepo opens a real schema over a throwaway SQLite file.
func trustInboxTestRepo(t *testing.T) *db.Repo {
	t.Helper()
	conn, err := db.OpenDatabase(filepath.Join(t.TempDir(), "trust-inbox.sqlite"))
	if err != nil {
		t.Fatalf("OpenDatabase: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := db.EnsureCoreSchema(conn); err != nil {
		t.Fatalf("EnsureCoreSchema: %v", err)
	}
	return db.NewRepo(conn)
}

func TestBudgetCheckMirrorsQuotaPressure(t *testing.T) {
	repo := trustInboxTestRepo(t)
	ctx := context.Background()
	key := &models.APIKey{ID: "key-pressure", Key: "sk-pressure...0001"}
	limits := Limits{Budget: budget.Limits{LimitTokens: 100, Period: budget.PeriodTotal}}

	rl := NewRateLimiter(time.Minute)
	rl.SetBudgetReader(repo)
	r := httptest.NewRequest(http.MethodGet, "/v1/chat/completions", nil)
	r = withRateLimiter(r, rl)

	spend := func(t *testing.T, tokens int) {
		t.Helper()
		if err := repo.WriteUsageBundle(db.UsageBundleWrite{
			Provider: "stub", Model: "stub-model", APIKey: key.Key,
			PromptTokens: tokens, Status: "200",
		}); err != nil {
			t.Fatalf("write usage: %v", err)
		}
	}

	// Fresh key: below threshold, the guarded clear finds nothing, and the
	// inbox stays empty — the default the bell counts on.
	if budgetCheck(httptest.NewRecorder(), r, key, limits) {
		t.Fatal("fresh key was refused")
	}
	if n, _ := repo.TrustUnreadCount(ctx); n != 0 {
		t.Fatalf("fresh key recorded %d events, want 0", n)
	}

	// 90% of the token cap: one warn event.
	spend(t, 90)
	if budgetCheck(httptest.NewRecorder(), r, key, limits) {
		t.Fatal("90% spend was refused from a soft budget")
	}
	events, err := repo.ListTrustEvents(ctx, true, 100)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(events) != 1 || events[0].Level != db.TrustEventLevelWarn {
		t.Fatalf("events = %+v, want exactly one warn", events)
	}
	if events[0].Title != "key-pressure at 90% of its tokens cap (90/100)" {
		t.Errorf("warn title = %q", events[0].Title)
	}

	// The same pressure again: the unread event dedupes, no new row.
	if budgetCheck(httptest.NewRecorder(), r, key, limits) {
		t.Fatal("second 90% check was refused")
	}
	if n, _ := repo.TrustUnreadCount(ctx); n != 1 {
		t.Fatalf("repeated 90%% check left %d unread, want the deduped 1", n)
	}

	// At the cap: critical joins the warn (a new level), the request itself
	// stays served because this budget is soft.
	spend(t, 10)
	if budgetCheck(httptest.NewRecorder(), r, key, limits) {
		t.Fatal("cap spend was refused from a soft budget")
	}
	events, _ = repo.ListTrustEvents(ctx, true, 100)
	if len(events) != 2 {
		t.Fatalf("after cap, %d unread events, want warn+critical", len(events))
	}
	var critical bool
	for _, ev := range events {
		if ev.Level == db.TrustEventLevelCritical &&
			ev.Title == "key-pressure hit its tokens cap (100/100)" {
			critical = true
		}
	}
	if !critical {
		t.Errorf("no critical cap event in %+v", events)
	}
}
