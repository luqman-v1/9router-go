package chat

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

func TestScoreExpiryFirstQuotas_NearerResetWins(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	soon := now.Add(48 * time.Hour)
	later := now.Add(144 * time.Hour)

	// Equal leftover: the account whose weekly cap resets sooner is the one
	// about to throw quota away, so it must score higher.
	near := ScoreExpiryFirstQuotas([]QuotaWindow{{
		Name:                "weekly",
		RemainingPercentage: floatPtr(50),
		ResetAt:             &soon,
	}}, now)
	far := ScoreExpiryFirstQuotas([]QuotaWindow{{
		Name:                "weekly",
		RemainingPercentage: floatPtr(50),
		ResetAt:             &later,
	}}, now)

	if near == nil || far == nil {
		t.Fatalf("expected both scores, got near=%v far=%v", near, far)
	}
	if *near <= *far {
		t.Fatalf("expected nearer reset to outrank: near=%f far=%f", *near, *far)
	}
	if want := 0.5 / 48.0; math.Abs(*near-want) > 1e-9 {
		t.Fatalf("expected score %f, got %f", want, *near)
	}
}

func TestScoreExpiryFirstQuotas_SessionResetIgnoredWhenLongerResetExists(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	session := now.Add(3 * time.Hour)
	weekly := now.Add(120 * time.Hour)

	// #18541: a session refills many times before the weekly cap resets, so the
	// weekly reset is the deadline; the session only caps what is usable now.
	score := ScoreExpiryFirstQuotas([]QuotaWindow{
		{Name: "session", RemainingPercentage: floatPtr(100), ResetAt: &session},
		{Name: "weekly", RemainingPercentage: floatPtr(60), ResetAt: &weekly},
	}, now)

	if score == nil {
		t.Fatal("expected a score")
	}
	if want := 0.6 / 120.0; math.Abs(*score-want) > 1e-9 {
		t.Fatalf("expected weekly deadline score %f, got %f", want, *score)
	}
}

func TestScoreExpiryFirstQuotas_SessionResetUsedWhenOnlyWindow(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	session := now.Add(5 * time.Hour)

	score := ScoreExpiryFirstQuotas([]QuotaWindow{{
		Name:                "session (5h)",
		RemainingPercentage: floatPtr(80),
		ResetAt:             &session,
	}}, now)

	if score == nil {
		t.Fatal("expected a score")
	}
	if want := 0.8 / 5.0; math.Abs(*score-want) > 1e-9 {
		t.Fatalf("expected session deadline score %f, got %f", want, *score)
	}
}

func TestScoreExpiryFirstQuotas_MinHoursFloor(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	imminent := now.Add(90 * time.Second)

	// A reset seconds away must not divide by ~0 and make the account look
	// infinitely urgent.
	score := ScoreExpiryFirstQuotas([]QuotaWindow{{
		Name:                "weekly",
		RemainingPercentage: floatPtr(50),
		ResetAt:             &imminent,
	}}, now)

	if score == nil {
		t.Fatal("expected a score")
	}
	if want := 0.5 / expiryFirstMinHours; math.Abs(*score-want) > 1e-9 {
		t.Fatalf("expected floored score %f, got %f", want, *score)
	}
}

func TestScoreExpiryFirstQuotas_ExhaustedWindowScoresZero(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reset := now.Add(72 * time.Hour)

	score := ScoreExpiryFirstQuotas([]QuotaWindow{
		{Name: "weekly", RemainingPercentage: floatPtr(70), ResetAt: &reset},
		{Name: "session", RemainingPercentage: floatPtr(0), ResetAt: &reset},
	}, now)

	if score == nil || *score != 0.0 {
		t.Fatalf("expected 0.0 for an exhausted window, got %v", score)
	}
}

func TestScoreExpiryFirstQuotas_NoWindowsReturnsNil(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	if score := ScoreExpiryFirstQuotas(nil, now); score != nil {
		t.Fatalf("expected nil for no windows, got %v", *score)
	}
	// An unlimited window reports nothing to burn.
	if score := ScoreExpiryFirstQuotas([]QuotaWindow{{Name: "unlimited", Unlimited: true}}, now); score != nil {
		t.Fatalf("expected nil for an unlimited-only window, got %v", *score)
	}
}

func TestScoreExpiryFirstQuotas_NoResetFallsBackToLeftover(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	score := ScoreExpiryFirstQuotas([]QuotaWindow{{
		Name:                "monthly",
		RemainingPercentage: floatPtr(25),
	}}, now)

	if score == nil {
		t.Fatal("expected a score")
	}
	if want := 0.25; math.Abs(*score-want) > 1e-9 {
		t.Fatalf("expected leftover score %f, got %f", want, *score)
	}
}

func TestScoreExpiryFirstQuotas_DerivesFractionFromCounts(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reset := now.Add(24 * time.Hour)

	score := ScoreExpiryFirstQuotas([]QuotaWindow{{
		Name:    "weekly",
		Used:    floatPtr(25),
		Total:   floatPtr(100),
		ResetAt: &reset,
	}}, now)

	if score == nil {
		t.Fatal("expected a score")
	}
	if want := 0.75 / 24.0; math.Abs(*score-want) > 1e-9 {
		t.Fatalf("expected score %f, got %f", want, *score)
	}
}

func TestOrderByExpiryFirstScores_Ordering(t *testing.T) {
	models := []string{"modelA", "modelB", "modelC", "modelD"}
	scores := map[string]*float64{
		"modelA": floatPtr(2.0),
		"modelB": nil, // no quota data -> neutral 0.5
		"modelC": floatPtr(0.0),
		"modelD": floatPtr(5.0),
	}

	got := OrderByExpiryFirstScores(models, scores)
	want := []string{"modelD", "modelA", "modelB", "modelC"}
	for i, m := range want {
		if got[i] != m {
			t.Fatalf("at index %d: expected %s, got %s (full order %v)", i, m, got[i], got)
		}
	}
}

func TestApplyExpiryFirstRouting_SoonestResetFirst(t *testing.T) {
	ClearExpiryFirstCache()
	ClearTokenmaxxingCache()
	database, cleanup := setupChatTestDB(t)
	defer cleanup()

	// Relative to now: a fixed calendar date silently stops ordering anything
	// once it passes (both windows become "past reset" and drop out).
	now := time.Now().UTC()
	oaReset := now.Add(192 * time.Hour).Format(time.RFC3339)
	dsReset := now.Add(48 * time.Hour).Format(time.RFC3339)

	if _, err := database.Exec(`
		DELETE FROM providerConnections;
		INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt)
		VALUES
		('conn-oa', 'openai', 'apikey', 'OA far reset', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z'),
		('conn-ds', 'deepseek', 'apikey', 'DS near reset', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')
	`, `{"quotas":{"weekly":{"remainingPercentage":50,"resetAt":"`+oaReset+`"}}}`,
		`{"quotas":{"weekly":{"remainingPercentage":50,"resetAt":"`+dsReset+`"}}}`); err != nil {
		t.Fatalf("seed connections: %v", err)
	}

	handler := NewChatHandler(db.NewRepo(database))
	ordered := handler.applyExpiryFirstRouting(context.Background(), []string{"openai/gpt-4o", "deepseek/deepseek-chat"})

	if len(ordered) != 2 {
		t.Fatalf("expected 2 models, got %d", len(ordered))
	}
	if ordered[0] != "deepseek/deepseek-chat" {
		t.Errorf("expected the sooner-resetting provider first, got %s", ordered[0])
	}
}

func TestComboExpiryFirst_DrivesWiringEndToEnd(t *testing.T) {
	ClearExpiryFirstCache()
	sqlDB, cleanup := setupChatTestDB(t)
	defer cleanup()
	if _, err := sqlDB.Exec(`DELETE FROM providerConnections`); err != nil {
		t.Fatalf("delete pre-seeded connections: %v", err)
	}
	repo := db.NewRepo(sqlDB)

	var firstHit string
	oaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if firstHit == "" {
			firstHit = "openai"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-oa","choices":[{"message":{"role":"assistant","content":"from openai"}}]}`))
	}))
	defer oaServer.Close()

	dsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if firstHit == "" {
			firstHit = "deepseek"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"chatcmpl-ds","choices":[{"message":{"role":"assistant","content":"from deepseek"}}]}`))
	}))
	defer dsServer.Close()

	p1 := 1
	p2 := 2
	// Equal leftover; openai's weekly cap resets 8 days out, deepseek's 2 days.
	now := time.Now().UTC()
	oaReset := now.Add(192 * time.Hour).Format(time.RFC3339)
	dsReset := now.Add(48 * time.Hour).Format(time.RFC3339)
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-oa", "openai", "apikey", "OA far reset", &p1,
		`{"apiKey":"sk-oa","baseUrl":"`+oaServer.URL+`","quotas":{"weekly":{"remainingPercentage":50,"resetAt":"`+oaReset+`"}}}`); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-ds", "deepseek", "apikey", "DS near reset", &p2,
		`{"apiKey":"sk-ds","baseUrl":"`+dsServer.URL+`","quotas":{"weekly":{"remainingPercentage":50,"resetAt":"`+dsReset+`"}}}`); err != nil {
		t.Fatal(err)
	}

	// openai is listed FIRST, but expiry-first must dispatch deepseek first.
	if err := repo.CreateCombo("expiry-first-combo", "expiry-first-combo", "chat", `["openai/gpt-4o", "deepseek/deepseek-chat"]`, "expiry-first", ""); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetComboStrategy("expiry-first-combo", db.ComboStrategy{Strategy: "expiry-first"}); err != nil {
		t.Fatal(err)
	}

	handler := NewChatHandler(repo)

	reqBody := `{"model":"expiry-first-combo","messages":[{"role":"user","content":"hello"}],"stream":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.HandleChatCompletions(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if firstHit != "deepseek" {
		t.Fatalf("expected expiry-first to dispatch deepseek first, but got: %s", firstHit)
	}
	if !strings.Contains(rec.Body.String(), "from deepseek") {
		t.Errorf("expected response from deepseek, got: %s", rec.Body.String())
	}
}
