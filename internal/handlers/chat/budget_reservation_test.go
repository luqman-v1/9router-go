package chat

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

// In-flight budget reservation holds (#2720, LiteLLM budget reservation): a
// request about to dispatch holds its estimated cost against every budget
// dimension armed for it, clamped to the room that remains, and releases the
// hold when the turn ends. The ledger alone under-counts everything in
// flight; the hold is what a concurrent request sees.

const reservationModel = "deepseek-chat"

func reservationKey(raw string) *models.APIKey {
	return &models.APIKey{ID: "k1", Key: raw, IsActive: 1}
}

func reservationBody() map[string]any {
	return map[string]any{
		"model":      reservationModel,
		"max_tokens": float64(1_000_000),
		"messages":   []any{map[string]any{"role": "user", "content": strings.Repeat("hello ", 2000)}},
	}
}

func seedReservationSpend(t *testing.T, repo *db.Repo, raw string, cost float64) {
	t.Helper()
	if err := repo.WriteUsageBundle(db.UsageBundleWrite{
		Provider: "deepseek", Model: reservationModel, ConnectionID: "c1",
		APIKey: "sk-upstream", Endpoint: "/v1/chat/completions",
		PromptTokens: 10, CompletionTkns: 5, Cost: cost, Status: "success",
		TotalTokens: 15, Meta: "{}", TokensJSON: "{}",
		ClientKey: handlerutil.MaskAPIKey(raw),
	}); err != nil {
		t.Fatalf("seed ledger row: %v", err)
	}
}

func seedReservationSettings(t *testing.T, repo *db.Repo, extra map[string]any) {
	t.Helper()
	raw := map[string]any{
		"modelBudgets": map[string]any{
			reservationModel: map[string]any{"limitMicros": float64(1_000_000), "period": "monthly"},
		},
	}
	for k, v := range extra {
		raw[k] = v
	}
	if err := repo.UpdateSettingsRaw(raw); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
}

func reservationInfo() *ModelInfo {
	return &ModelInfo{Provider: "deepseek", Model: reservationModel}
}

// TestBudgetReservationHoldsClampedToRemainder pins the admission rule: room
// is what the ledger left after its settled spend, and a hold larger than the
// room is clamped down to it — budgets stay soft ceilings unless hardCutoff
// is set, and even a hard ceiling admits the request that fits the remainder.
func TestBudgetReservationHoldsClampedToRemainder(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-resv...0001"
	seedReservationSpend(t, repo, raw, 0.999)
	seedReservationSettings(t, repo, nil)

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	release, refused := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, reservationKey(raw)),
		rec, reservationBody(), reservationInfo(), reservationModel)
	if refused {
		t.Fatalf("reserveBudget refused with room left: %d", rec.Code)
	}
	if release == nil {
		t.Fatal("a priceable request under an armed budget must take a hold")
	}
	// A failed assertion must not leak the hold into a later test: the
	// registry is process-global, and a released hold settles to nothing.
	t.Cleanup(release)
	modelDim := budget.ModelDim(raw, modelBudgetLedgerSpellings(reservationInfo()))
	if got := budget.HeldMicros(modelDim); got != 1_000 {
		t.Fatalf("held %d, want the clamped remainder 1000 (limit 1000000 - spend 999000)", got)
	}

	// While the hold is alive, a second request sees spend+hold at the
	// ceiling and is refused 402 with the model budget's vocabulary.
	rec2 := httptest.NewRecorder()
	release2, refused2 := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, reservationKey(raw)),
		rec2, reservationBody(), reservationInfo(), reservationModel)
	if !refused2 {
		t.Fatal("second request must refuse while the first holds the remainder")
	}
	if rec2.Code != 402 {
		t.Fatalf("second request status = %d, want 402", rec2.Code)
	}
	if release2 != nil {
		release2()
	}

	// Settle releases the hold: the next request is admitted again, and the
	// hold does not linger past the turn that took it.
	release()
	if got := budget.HeldMicros(modelDim); got != 0 {
		t.Fatalf("held %d after release, want 0", got)
	}
	rec3 := httptest.NewRecorder()
	release3, refused3 := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, reservationKey(raw)),
		rec3, reservationBody(), reservationInfo(), reservationModel)
	if refused3 {
		t.Fatalf("fresh request after release refused: %d", rec3.Code)
	}
	if release3 != nil {
		release3()
	}
}

// TestBudgetReservationInertShapes pins every shape that must not hold: an
// unpriceable model falls back to the recorded-spend checks, a combo
// resolution is left alone in v1, a keyless caller has nothing to hold
// against, and the settings toggle turns the whole feature off.
func TestBudgetReservationInertShapes(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-resv...0002"
	seedReservationSpend(t, repo, raw, 0.0)
	seedReservationSettings(t, repo, nil)

	h := NewChatHandler(repo)
	body := reservationBody()

	t.Run("unpriceable model", func(t *testing.T) {
		rec := httptest.NewRecorder()
		release, refused := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, reservationKey(raw)),
			rec, body, &ModelInfo{Provider: "deepseek", Model: "no-such-model-xyz"}, "no-such-model-xyz")
		if refused || release != nil {
			t.Fatalf("unpriceable model must take no hold (held=%t refused=%t)", release != nil, refused)
		}
	})

	t.Run("combo resolution", func(t *testing.T) {
		rec := httptest.NewRecorder()
		info := &ModelInfo{Provider: "deepseek", Model: reservationModel, ComboModels: []string{"deepseek/deepseek-chat"}}
		release, refused := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, reservationKey(raw)),
			rec, body, info, "combo")
		if refused || release != nil {
			t.Fatalf("combo must take no hold in v1 (held=%t refused=%t)", release != nil, refused)
		}
	})

	t.Run("keyless caller", func(t *testing.T) {
		rec := httptest.NewRecorder()
		release, refused := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, nil),
			rec, body, reservationInfo(), reservationModel)
		if refused || release != nil {
			t.Fatalf("keyless caller must take no hold (held=%t refused=%t)", release != nil, refused)
		}
	})

	t.Run("settings toggle off", func(t *testing.T) {
		seedReservationSettings(t, repo, map[string]any{"budgetReservationDisabled": true})
		rec := httptest.NewRecorder()
		release, refused := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, reservationKey(raw)),
			rec, body, reservationInfo(), reservationModel)
		if refused || release != nil {
			t.Fatalf("disabled reservation must take no hold (held=%t refused=%t)", release != nil, refused)
		}
		seedReservationSettings(t, repo, nil)
	})
}

// TestBudgetReservationUnarmedKeyTakesNoHold pins the Armed() rule: a key
// with no budget on any dimension costs one short-circuit and holds nothing,
// so an install that has not configured a budget pays nothing per request.
func TestBudgetReservationUnarmedKeyTakesNoHold(t *testing.T) {
	_, repo, c := setupFailClosedTestDB(t)
	defer c()

	raw := "sk-resv...0003"
	seedReservationSpend(t, repo, raw, 0.0)
	seedReservationSettings(t, repo, map[string]any{"modelBudgets": map[string]any{}})

	h := NewChatHandler(repo)
	rec := httptest.NewRecorder()
	release, refused := h.reserveBudget(tagBudgetGateCtx(context.Background(), nil, reservationKey(raw)),
		rec, reservationBody(), reservationInfo(), reservationModel)
	if refused || release != nil {
		t.Fatalf("unarmed key must take no hold (held=%t refused=%t)", release != nil, refused)
	}
}
