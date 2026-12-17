package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	json "encoding/json/v2"

	"9router/proxy/internal/assessment"
	"9router/proxy/internal/modelbreaker"
)

// assessDispatchFunc is the canned probe transport the tests install so no
// upstream is dialled.
func assessDispatchFunc(status int, body string) assessment.ProbeDispatch {
	return func(_ context.Context, _ []byte) (int, []byte, error) {
		return status, []byte(body), nil
	}
}

const assessOKBody = `{"choices":[{"message":{"content":"hi"}}],"usage":{"completion_tokens":1}}`

func postAssess(t *testing.T, h *DashboardHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/assess", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleAssess(rec, req)
	return rec
}

func TestHandleAssessProbesScopedModelAndPersists(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	h := &DashboardHandler{Repo: repo, assessDispatch: assessDispatchFunc(200, assessOKBody)}
	rec := postAssess(t, h, `{"scope":{"type":"model","providerId":"kiro","modelId":"claude-sonnet-4.5"},"level":"quick"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}

	var resp struct {
		Run  assessment.Run               `json:"run"`
		Data []assessment.ModelAssessment `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Run.ModelsTested != 1 || resp.Run.ModelsPassed != 1 {
		t.Fatalf("run = tested %d passed %d, want 1/1", resp.Run.ModelsTested, resp.Run.ModelsPassed)
	}
	if len(resp.Data) != 1 || resp.Data[0].Status != assessment.StatusWorking {
		t.Fatalf("data = %+v, want one working row", resp.Data)
	}
	if resp.Data[0].ID != "kiro/claude-sonnet-4.5" {
		t.Fatalf("row id = %q, want provider/model", resp.Data[0].ID)
	}

	// GET returns the persisted rows: the dashboard reads measured health here.
	getReq := httptest.NewRequest(http.MethodGet, "/api/assess", nil)
	getRec := httptest.NewRecorder()
	h.HandleGetAssessments(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "kiro/claude-sonnet-4.5") {
		t.Fatalf("GET /api/assess = %d %s, want the persisted row", getRec.Code, getRec.Body.String())
	}
}

func TestHandleAssessValidatesScopeAndLevel(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	h := &DashboardHandler{Repo: repo, assessDispatch: assessDispatchFunc(200, assessOKBody)}
	tests := []struct {
		name string
		body string
	}{
		{"unknown scope type", `{"scope":{"type":"galaxy"}}`},
		{"provider scope without id", `{"scope":{"type":"provider"}}`},
		{"model scope without model", `{"scope":{"type":"model"}}`},
		{"unknown level", `{"scope":{"type":"model","providerId":"p","modelId":"m"},"level":"extreme"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rec := postAssess(t, h, tt.body); rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body: %s)", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestHandleAssessProviderScopeUsesCustomModels(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	if err := repo.SetKV("customModels", "kiro|claude-sonnet-4.5|llm", `{"id":"claude-sonnet-4.5","providerAlias":"kiro","type":"llm"}`); err != nil {
		t.Fatalf("seed custom model: %v", err)
	}
	if err := repo.SetKV("customModels", "kiro|img-maker|image", `{"id":"img-maker","providerAlias":"kiro","type":"image"}`); err != nil {
		t.Fatalf("seed custom model: %v", err)
	}

	var calls int
	h := &DashboardHandler{Repo: repo, assessDispatch: func(_ context.Context, _ []byte) (int, []byte, error) {
		calls++
		return 200, []byte(assessOKBody), nil
	}}
	rec := postAssess(t, h, `{"scope":{"type":"provider","providerId":"kiro"},"level":"quick"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if calls != 1 {
		t.Fatalf("probe calls = %d, want 1 (the LLM row only; media kinds are not chat-probed)", calls)
	}
}

func TestHandleAssessWithoutChatEngineReturns503(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()

	h := &DashboardHandler{Repo: repo}
	if rec := postAssess(t, h, `{"scope":{"type":"model","providerId":"p","modelId":"m"}}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestHandleAssessWorkingProbeRevivesDisabledPair(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	modelbreaker.ResetAll()

	b := modelbreaker.BreakerFor("kiro", "claude-sonnet-4.5", modelbreaker.Options{})
	for i := 0; i < 15; i++ {
		b.RecordFailure()
	}
	if b.State() != modelbreaker.StateDisabled {
		t.Fatalf("precondition: state = %q, want disabled", b.State())
	}

	h := &DashboardHandler{Repo: repo, assessDispatch: assessDispatchFunc(200, assessOKBody)}
	if rec := postAssess(t, h, `{"scope":{"type":"model","providerId":"kiro","modelId":"claude-sonnet-4.5"},"level":"quick"}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if b.State() != modelbreaker.StateClosed {
		t.Fatalf("state = %q, want closed: the assessment proved the pair answers", b.State())
	}
}
