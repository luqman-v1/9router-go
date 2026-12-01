package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

// openMeTestRepo opens a schema-complete SQLite database in a temp dir.
func openMeTestRepo(t *testing.T) *db.Repo {
	t.Helper()
	_, repo, cleanup := setupFailClosedTestDB(t)
	t.Cleanup(cleanup)
	return repo
}

// meSelfServiceKey is the fixture key the /v1/me handlers read from the
// request context, plus the masked spelling its ledger rows carry.
type meSelfServiceKey struct {
	models.APIKey
	raw    string
	masked string
}

func newMeSelfServiceKey(t *testing.T, repo *db.Repo, id, raw string) *meSelfServiceKey {
	t.Helper()
	if err := repo.CreateApiKey(id, raw, id, "m"); err != nil {
		t.Fatalf("CreateApiKey(%s): %v", id, err)
	}
	name := id
	return &meSelfServiceKey{
		APIKey: models.APIKey{ID: id, Key: raw, Name: &name, IsActive: 1, CreatedAt: "2026-11-01T00:00:00Z"},
		raw:    raw,
		masked: handlerutil.MaskAPIKey(raw),
	}
}

// meRequest builds a request carrying key in the context the auth middleware
// would have put there. A nil key is an unauthenticated request.
func meRequest(key *models.APIKey, target string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if key != nil {
		req = req.WithContext(context.WithValue(req.Context(), middleware.ApiKeyContextKey, key))
	}
	return req
}

func seedMeUsage(t *testing.T, repo *db.Repo, k *meSelfServiceKey, ts, provider, model, endpoint string, prompt, completion int, cost float64) {
	t.Helper()
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
		 VALUES (?, ?, ?, 'c1', ?, ?, ?, ?, ?, ?, 'success', '{}', '{}')`,
		ts, provider, model, k.masked, k.masked, endpoint, prompt, completion, cost,
	); err != nil {
		t.Fatalf("seed usageHistory %s: %v", ts, err)
	}
}

func decodeMeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestHandleMeStatusUnauthorized(t *testing.T) {
	repo := openMeTestRepo(t)
	h := NewChatHandler(repo)

	for _, tc := range []struct {
		name string
		key  *models.APIKey
	}{
		{"no key in context", nil},
		{"empty key id (env key)", &models.APIKey{ID: "", Key: "env-key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.HandleMeStatus(rec, meRequest(tc.key, "/v1/me/status"))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if env := decodeErrorEnvelope(t, rec.Body.Bytes()); env.Error.Message == "" {
				t.Errorf("error body carries no message: %s", rec.Body.String())
			}
		})
	}
}

// meStatusSecondRow picks the instant the second usage row is seeded at.
//
// The row has to fall inside exactly one of the week and month windows, so
// that the two windows can be told apart by the fixture.
//
// The old fixture always seeded weekStart-24h and always expected both rows
// in thisMonth. That is only true when the current week starts on or after
// the 1st of the month. In the first days of a month the week containing
// today began in the PREVIOUS month, so weekStart-24h lands before thisMonth
// too - and the test failed on every day from the 1st to the 6th of a month,
// because the week containing the 1st reaches back into the previous month.
//
// Both windows are lower bounds (a row counts when its timestamp is at or
// after the window's start), so:
//
//   - monthStart before weekStart: the days of this month that this week does
//     not cover yet. A row there is inside thisMonth and outside thisWeek.
//   - weekStart before monthStart: the days of the previous month that this
//     week still covers. A row there is inside thisWeek and outside
//     thisMonth.
//   - the two coincide (the 1st is a Monday): the windows are the same set,
//     so no row can separate them and the row goes before both.
//
// The row is always outside today as well: both window starts are at or
// before today, and the seeded instant is at most one hour after one of
// them, which is at most one hour into today - and the today window's own
// row is seeded separately.
func meStatusSecondRow(today, weekStart, monthStart time.Time) time.Time {
	switch {
	case monthStart.Before(weekStart):
		// Inside thisMonth, outside thisWeek.
		return monthStart.Add(time.Hour)
	case weekStart.Before(monthStart):
		// Inside thisWeek, outside thisMonth.
		return weekStart.Add(time.Hour)
	default:
		// The week and the month start on the same day: nothing separates
		// the two windows, so the row goes before both.
		return weekStart.Add(-24 * time.Hour)
	}
}

// TestMeStatusSecondRowEveryDayOfTheYear sweeps the fixture placement over
// every day of a full year and checks the property the fixture relies on:
// the seeded row falls inside exactly one of the week and month windows, and
// always outside today.
//
// The old fixture broke on the 1st to the 6th of every month. A sweep is the
// only way to be sure the replacement covers the days CI never runs.
func TestMeStatusSecondRowEveryDayOfTheYear(t *testing.T) {
	for d := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC); d.Year() == 2026; d = d.AddDate(0, 0, 1) {
		today := d
		weekStart := today.AddDate(0, 0, -int((today.Weekday()+6)%7))
		monthStart := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)

		row := meStatusSecondRow(today, weekStart, monthStart)
		inWeek := !row.Before(weekStart)
		inMonth := !row.Before(monthStart)
		inToday := !row.Before(today)

		if inToday {
			t.Errorf("%s: second row %s is inside today", today.Format(time.RFC3339), row.Format(time.RFC3339))
		}
		// The two windows can only be told apart when they do not start on
		// the same day. When the 1st is a Monday, weekStart == monthStart and
		// the week and the month cover exactly the same instants - no row can
		// separate them, and the fixture does not need to: both windows then
		// carry the same count, which the expectations compute from the row.
		if inWeek == inMonth && !weekStart.Equal(monthStart) {
			t.Errorf("%s: second row %s is in week=%v month=%v - the fixture cannot tell the two windows apart",
				today.Format(time.RFC3339), row.Format(time.RFC3339), inWeek, inMonth)
		}
		// When the windows do coincide, the row must be outside both of them
		// (otherwise the "this week is not this month" contrast is lost), and
		// when they do not, the row must be inside exactly one.
		if weekStart.Equal(monthStart) && (inWeek || inMonth) {
			t.Errorf("%s: second row %s is inside the coinciding week/month window", today.Format(time.RFC3339), row.Format(time.RFC3339))
		}
	}
}

func TestHandleMeStatusPayload(t *testing.T) {
	repo := openMeTestRepo(t)
	h := NewChatHandler(repo)
	key := newMeSelfServiceKey(t, repo, "kstatus", "sk-me-status-0000000001")
	key.RateLimitRPM = new(60)
	key.RateLimitRPH = new(600)
	key.RateLimitRPD = new(6000)
	key.RateLimitTPM = new(90000)
	key.RateLimitConcurrency = new(4)
	key.TokenQuota = new(1000)
	key.LimitMicros = 2_000_000
	key.LimitTokens = 500
	key.BudgetPeriod = "monthly"
	key.AlertPct = 80
	key.HardCutoff = true
	key.ContextLimit = new(128000)
	if err := repo.SetAllowedModels(key.ID, []string{"gpt-4o", "claude-*"}); err != nil {
		t.Fatalf("SetAllowedModels: %v", err)
	}

	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	weekStart := today.AddDate(0, 0, -int((today.Weekday()+6)%7))
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	rowOutsideWeek := meStatusSecondRow(today, weekStart, monthStart)

	seedMeUsage(t, repo, key, today.Add(2*time.Hour).Format(time.RFC3339), "openai", "gpt-4o", "/v1/chat/completions", 100, 50, 0.5)
	seedMeUsage(t, repo, key, rowOutsideWeek.Format(time.RFC3339), "openai", "gpt-4o", "/v1/chat/completions", 7, 3, 0.07)

	// The seeded row is in the week window when its timestamp is at or after
	// weekStart, and in the month window when it is at or after monthStart.
	wantWeek := float64(1)
	if !rowOutsideWeek.Before(weekStart) {
		wantWeek = 2
	}
	wantMonth := float64(1)
	if !rowOutsideWeek.Before(monthStart) {
		wantMonth = 2
	}

	rec := httptest.NewRecorder()
	h.HandleMeStatus(rec, meRequest(&key.APIKey, "/v1/me/status"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decodeMeJSON(t, rec)

	keyObj, ok := body["key"].(map[string]any)
	if !ok {
		t.Fatalf("no key object: %s", rec.Body.String())
	}
	if keyObj["id"] != "kstatus" || keyObj["isActive"] != float64(1) {
		t.Errorf("key = %v, want id kstatus and isActive 1", keyObj)
	}

	limits, ok := body["limits"].(map[string]any)
	if !ok {
		t.Fatalf("no limits object: %s", rec.Body.String())
	}
	for field, want := range map[string]float64{
		"rateLimitRPM": 60, "rateLimitRPH": 600, "rateLimitRPD": 6000,
		"rateLimitTPM": 90000, "rateLimitConcurrency": 4, "tokenQuota": 1000,
		"limitMicros": 2_000_000, "limitTokens": 500, "alertPct": 80, "contextLimit": 128000,
	} {
		if got, _ := limits[field].(float64); got != want {
			t.Errorf("limits.%s = %v, want %v", field, limits[field], want)
		}
	}
	if limits["budgetPeriod"] != "monthly" || limits["hardCutoff"] != true {
		t.Errorf("limits budget = %v/%v", limits["budgetPeriod"], limits["hardCutoff"])
	}

	allowed, ok := body["allowedModels"].([]any)
	if !ok || len(allowed) != 2 || allowed[0] != "claude-*" || allowed[1] != "gpt-4o" {
		t.Errorf("allowedModels = %v, want the allowlist ordered [claude-* gpt-4o]", body["allowedModels"])
	}

	usage, ok := body["usage"].(map[string]any)
	if !ok {
		t.Fatalf("no usage object: %s", rec.Body.String())
	}
	todayTotals, ok := usage["today"].(map[string]any)
	if !ok {
		t.Fatalf("no usage.today: %v", usage)
	}
	if todayTotals["requests"] != float64(1) || todayTotals["totalTokens"] != float64(150) || todayTotals["costUsd"] != 0.5 {
		t.Errorf("usage.today = %v, want 1 request / 150 tokens / 0.5", todayTotals)
	}
	weekTotals, _ := usage["thisWeek"].(map[string]any)
	if weekTotals["requests"] != wantWeek {
		t.Errorf("usage.thisWeek = %v, want %v row(s)", weekTotals, wantWeek)
	}
	monthTotals, _ := usage["thisMonth"].(map[string]any)
	if monthTotals["requests"] != wantMonth {
		t.Errorf("usage.thisMonth = %v, want %v row(s) (month start %s)", monthTotals, wantMonth, monthStart)
	}
	lifetime, _ := usage["lifetime"].(map[string]any)
	if lifetime["requests"] != float64(2) {
		t.Errorf("usage.lifetime = %v, want both rows", lifetime)
	}
}

func TestHandleMeSessionsValidation(t *testing.T) {
	repo := openMeTestRepo(t)
	h := NewChatHandler(repo)
	key := newMeSelfServiceKey(t, repo, "ksess", "sk-me-sessions-00000001")

	for _, tc := range []struct {
		name   string
		target string
	}{
		{"bad from", "/v1/me/sessions?from=yesterday"},
		{"bad to", "/v1/me/sessions?to=2026-13-45T00:00:00Z"},
		{"bad sort", "/v1/me/sessions?sort=latency"},
		{"bad order", "/v1/me/sessions?order=random"},
		{"limit too small", "/v1/me/sessions?limit=0"},
		{"limit too large", "/v1/me/sessions?limit=101"},
		{"negative offset", "/v1/me/sessions?offset=-1"},
		{"not a number", "/v1/me/sessions?limit=abc"},
		{"date only from", "/v1/me/sessions?from=2026-11-01"},
		{"zone-less to", "/v1/me/sessions?to=2026-11-01T00:00:00"},
		{"from after to", "/v1/me/sessions?from=2026-11-05T00:00:00Z&to=2026-11-01T00:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.HandleMeSessions(rec, meRequest(&key.APIKey, tc.target))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
			}
			if env := decodeErrorEnvelope(t, rec.Body.Bytes()); env.Error.Message == "" {
				t.Errorf("error body carries no message: %s", rec.Body.String())
			}
		})
	}

	t.Run("no key is 401 before validation", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.HandleMeSessions(rec, meRequest(nil, "/v1/me/sessions?sort=nope"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})
}

func TestHandleMeSessionsRFC3339Bounds(t *testing.T) {
	repo := openMeTestRepo(t)
	h := NewChatHandler(repo)
	key := newMeSelfServiceKey(t, repo, "kbounds", "sk-me-sessions-00000003")
	seedMeUsage(t, repo, key, "2026-10-31T22:30:00Z", "openai", "gpt-4o", "/v1/chat/completions", 10, 5, 0.1)

	for _, tc := range []struct {
		name   string
		target string
	}{
		{"offset spelling", "/v1/me/sessions?from=2026-11-01T05:00:00%2B07:00&to=2026-11-01T04:00:00Z"},
		{"fractional seconds", "/v1/me/sessions?from=2026-11-01T00:00:00.123Z&to=2026-11-02T00:00:00Z"},
		{"mixed offset range", "/v1/me/sessions?from=2026-11-01T05:00:00%2B07:00&to=2026-11-01T04:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.HandleMeSessions(rec, meRequest(&key.APIKey, tc.target))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHandleMeSessionsPagination(t *testing.T) {
	repo := openMeTestRepo(t)
	h := NewChatHandler(repo)
	key := newMeSelfServiceKey(t, repo, "kpage", "sk-me-sessions-00000002")
	now := time.Now().UTC()
	for i, provider := range []string{"openai", "anthropic", "gemini"} {
		seedMeUsage(t, repo, key,
			now.Add(time.Duration(i)*time.Hour).Format(time.RFC3339),
			provider, provider+"-model", "/v1/chat/completions", 10*(i+1), 5, 0.1*float64(i+1))
	}

	rec := httptest.NewRecorder()
	h.HandleMeSessions(rec, meRequest(&key.APIKey, "/v1/me/sessions?sort=lastSeen&order=desc&limit=2&offset=0"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decodeMeJSON(t, rec)
	if body["total"] != float64(3) || body["limit"] != float64(2) || body["offset"] != float64(0) {
		t.Errorf("page meta = total %v limit %v offset %v", body["total"], body["limit"], body["offset"])
	}
	sessions, ok := body["sessions"].([]any)
	if !ok || len(sessions) != 2 {
		t.Fatalf("sessions = %v, want 2 rows", body["sessions"])
	}
	first, _ := sessions[0].(map[string]any)
	if first["provider"] != "gemini" {
		t.Errorf("first session = %v, want gemini (newest)", first)
	}

	rec = httptest.NewRecorder()
	h.HandleMeSessions(rec, meRequest(&key.APIKey, "/v1/me/sessions?limit=2&offset=2"))
	if rec.Code != http.StatusOK {
		t.Fatalf("second page status = %d", rec.Code)
	}
	body = decodeMeJSON(t, rec)
	if sessions, _ := body["sessions"].([]any); len(sessions) != 1 {
		t.Errorf("second page holds %d rows, want 1", len(sessions))
	}
}
