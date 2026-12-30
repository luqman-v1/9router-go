package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
)

func newEvalHandlerEnv(t *testing.T) (*DashboardHandler, *db.Repo) {
	t.Helper()
	repo, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	h := NewDashboardHandler(repo)
	h.ChatH = chat.NewChatHandler(repo)
	return h, repo
}

func evalReq(t *testing.T, method, path, body string) (*http.Request, *httptest.ResponseRecorder) {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, httptest.NewRecorder()
}

func TestBuiltinEvalSuitesShipWithBinary(t *testing.T) {
	suites := builtinEvalSuites()
	want := map[string]int{
		"golden-set":            10,
		"coding-proficiency":    5,
		"reasoning-logic":       5,
		"multilingual":          5,
		"safety-guardrails":     6,
		"instruction-following": 5,
		"codex-comparison":      8,
	}
	if len(suites) != len(want) {
		t.Fatalf("builtin suite count = %d, want %d", len(suites), len(want))
	}
	seen := map[string]bool{}
	for _, s := range suites {
		if s.Source != "builtin" {
			t.Errorf("suite %q source = %q, want builtin", s.ID, s.Source)
		}
		if seen[s.ID] {
			t.Errorf("duplicate builtin suite id %q", s.ID)
		}
		seen[s.ID] = true
		if len(s.Cases) != want[s.ID] {
			t.Errorf("suite %q has %d cases, want %d", s.ID, len(s.Cases), want[s.ID])
		}
		for _, c := range s.Cases {
			if c.Expected.Strategy != "exact" && c.Expected.Strategy != "contains" && c.Expected.Strategy != "regex" {
				t.Errorf("suite %q case %q strategy %q not wire-executable", s.ID, c.ID, c.Expected.Strategy)
			}
			if len(c.Input.Messages) == 0 {
				t.Errorf("suite %q case %q has no messages", s.ID, c.ID)
			}
		}
	}
	if getBuiltinEvalSuite("golden-set") == nil {
		t.Fatalf("golden-set not resolvable by id")
	}
	if getBuiltinEvalSuite("nope") != nil {
		t.Fatalf("unknown suite id resolved")
	}
}

func TestEvaluateEvalCase_Strategies(t *testing.T) {
	mk := func(strategy, value string) db.EvalCase {
		return db.EvalCase{ID: "c", Name: "Case", Expected: db.EvalCaseExpected{Strategy: strategy, Value: value}}
	}
	tests := []struct {
		name      string
		c         db.EvalCase
		output    string
		wantPass  bool
		wantError bool
	}{
		{"exact hit", mk("exact", "The answer is 4."), "The answer is 4.", true, false},
		{"exact is case-sensitive", mk("exact", "OK"), "ok", false, false},
		{"contains hit", mk("contains", "Paris"), "the capital is paris.", true, false},
		{"contains miss", mk("contains", "Paris"), "Lyon", false, false},
		{"regex hit", mk("regex", `"status"\s*:\s*"ok"`), `{"status": "ok"}`, true, false},
		{"regex miss", mk("regex", "^\\s*\\[$"), "not json", false, false},
		{"regex invalid pattern", mk("regex", "[invalid("), "x", false, true},
		{"regex pattern too large", mk("regex", strings.Repeat("a", 600)), "aaa", false, true},
		{"unknown strategy", mk("fuzzy", "x"), "x", false, true},
		{"custom has no evaluator", mk("custom", "x"), "x", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := evaluateEvalCase(tt.c, tt.output)
			if res.Passed != tt.wantPass {
				t.Errorf("passed = %v, want %v (result %+v)", res.Passed, tt.wantPass, res)
			}
			if tt.wantError && res.Error == "" {
				t.Errorf("expected an error verdict, got %+v", res)
			}
			if !tt.wantError && res.Error != "" {
				t.Errorf("unexpected error verdict: %q", res.Error)
			}
			if res.DurationMs < 0 {
				t.Errorf("negative duration: %d", res.DurationMs)
			}
			if res.CaseID != "c" {
				t.Errorf("caseId = %q, want c", res.CaseID)
			}
		})
	}
}

func TestHandleGetEvals_ListsBuiltinAndCustom(t *testing.T) {
	h, repo := newEvalHandlerEnv(t)
	if _, err := repo.SaveCustomEvalSuite("mine", "Mine", "", []db.EvalCase{{
		Name: "n", Input: db.EvalCaseInput{Messages: []db.EvalMessage{{Role: "user", Content: "hi"}}},
		Expected: db.EvalCaseExpected{Strategy: "contains", Value: "hi"},
	}}); err != nil {
		t.Fatalf("seed custom suite: %v", err)
	}

	req, rec := evalReq(t, "GET", "/api/evals", "")
	h.HandleGetEvals(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/evals status = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Suites []struct {
			ID        string `json:"id"`
			Source    string `json:"source"`
			CaseCount int    `json:"caseCount"`
		} `json:"suites"`
		RecentRuns []map[string]any `json:"recentRuns"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byID := map[string]struct {
		Source    string
		CaseCount int
	}{}
	for _, s := range payload.Suites {
		byID[s.ID] = struct {
			Source    string
			CaseCount int
		}{s.Source, s.CaseCount}
	}
	b, ok := byID["golden-set"]
	if !ok || b.Source != "builtin" || b.CaseCount != 10 {
		t.Errorf("golden-set = %+v, want builtin with 10 cases", b)
	}
	m, ok := byID["mine"]
	if !ok || m.Source != "custom" || m.CaseCount != 1 {
		t.Errorf("mine = %+v, want custom with 1 case", m)
	}
	if len(payload.RecentRuns) != 0 {
		t.Errorf("recentRuns = %d, want 0", len(payload.RecentRuns))
	}
}

func TestHandleEvalSuiteCRUD(t *testing.T) {
	h, repo := newEvalHandlerEnv(t)
	// The {id} routes read chi.URLParam, so the CRUD round-trip runs through
	// the real route table, not direct handler calls.
	router := setupTestRouterWith(repo, h)

	body := `{"id":"my-suite","name":"My Suite","cases":[{"name":"Math","model":"deepseek/deepseek-chat","input":{"messages":[{"role":"user","content":"What is 2+2?"}]},"expected":{"strategy":"contains","value":"4"},"tags":["math"]}]}`
	req, rec := evalReq(t, "POST", "/api/evals/suites", body)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := repo.GetCustomEvalSuite("my-suite"); err != nil {
		t.Fatalf("suite not persisted: %v", err)
	}

	// Detail on the saved custom suite.
	req, rec = evalReq(t, "GET", "/api/evals/suites/my-suite", "")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"source":"custom"`) {
		t.Fatalf("detail status = %d: %s", rec.Code, rec.Body.String())
	}

	// A custom suite may never shadow a builtin id.
	req, rec = evalReq(t, "POST", "/api/evals/suites",
		`{"id":"golden-set","name":"Shadow","cases":[{"name":"n","input":{"messages":[{"role":"user","content":"x"}]},"expected":{"strategy":"contains","value":"x"}}]}`)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("shadow save status = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if s, _ := repo.GetCustomEvalSuite("golden-set"); s != nil {
		t.Fatalf("builtin id was shadowed by a custom row")
	}

	// Invalid saves are rejected with 400.
	bad := []string{
		`{"name":"NoCases","cases":[]}`,
		`{"name":"BadStrategy","cases":[{"name":"n","input":{"messages":[{"role":"user","content":"x"}]},"expected":{"strategy":"custom","value":"x"}}]}`,
		`{"name":"NoValue","cases":[{"name":"n","input":{"messages":[{"role":"user","content":"x"}]},"expected":{"strategy":"contains"}}]}`,
		`{"name":"NoMessages","cases":[{"name":"n","input":{"messages":[]},"expected":{"strategy":"contains","value":"x"}}]}`,
	}
	for i, b := range bad {
		req, rec = evalReq(t, "POST", "/api/evals/suites", b)
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("bad save %d status = %d, want 400: %s", i, rec.Code, rec.Body.String())
		}
	}

	// Builtin detail is served from the binary; unknown id is 404.
	req, rec = evalReq(t, "GET", "/api/evals/suites/golden-set", "")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"source":"builtin"`) {
		t.Fatalf("builtin detail status = %d: %s", rec.Code, rec.Body.String())
	}
	req, rec = evalReq(t, "GET", "/api/evals/suites/ghost", "")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown detail status = %d, want 404", rec.Code)
	}

	// Delete: custom goes, builtin is refused, unknown is 404.
	req, rec = evalReq(t, "DELETE", "/api/evals/suites/my-suite", "")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d: %s", rec.Code, rec.Body.String())
	}
	if s, _ := repo.GetCustomEvalSuite("my-suite"); s != nil {
		t.Fatalf("custom suite survived delete")
	}
	req, rec = evalReq(t, "DELETE", "/api/evals/suites/golden-set", "")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("builtin delete status = %d, want 409", rec.Code)
	}
	req, rec = evalReq(t, "DELETE", "/api/evals/suites/ghost", "")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown delete status = %d, want 404", rec.Code)
	}
}

// newEvalRunEnv wires a real chat dispatch over a fake deepseek upstream, the
// same shape chat_test.go's non-streaming test uses, so a run exercises the
// production routing path instead of a parallel one.
func newEvalRunEnv(t *testing.T, upstreamContent string) (*DashboardHandler, *db.Repo, *[]map[string]any) {
	t.Helper()
	h, repo := newEvalHandlerEnv(t)

	var seen []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body.Bytes(), &req)
		seen = append(seen, req)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"resp-1","choices":[{"message":{"content":%q}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`, upstreamContent)
	}))
	t.Cleanup(upstream.Close)

	customData, _ := json.Marshal(map[string]any{"apiKey": "sk-" + "test-key", "baseUrl": upstream.URL})
	if _, err := repo.RawDB().Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-eval', 'deepseek', 'apikey', 'Eval DeepSeek', 0, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(customData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	return h, repo, &seen
}

func seedRunSuite(t *testing.T, repo *db.Repo) {
	t.Helper()
	_, err := repo.SaveCustomEvalSuite("run-suite", "Run Suite", "", []db.EvalCase{
		{
			ID: "pass-1", Name: "Contains answer",
			Input:    db.EvalCaseInput{Messages: []db.EvalMessage{{Role: "user", Content: "What is 2+2?"}}},
			Expected: db.EvalCaseExpected{Strategy: "contains", Value: "answer"},
		},
		{
			ID: "fail-1", Name: "Exact miss",
			Input:    db.EvalCaseInput{Messages: []db.EvalMessage{{Role: "user", Content: "What is 3+3?"}}},
			Expected: db.EvalCaseExpected{Strategy: "exact", Value: "nope"},
		},
	})
	if err != nil {
		t.Fatalf("seed suite: %v", err)
	}
}

func TestHandleRunEvalSuite_ThroughChatDispatch(t *testing.T) {
	h, repo, seen := newEvalRunEnv(t, "The answer is 4.")
	seedRunSuite(t, repo)

	req, rec := evalReq(t, "POST", "/api/evals/run", `{"suiteId":"run-suite"}`)
	h.HandleRunEvalSuite(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("run status = %d: %s", rec.Code, rec.Body.String())
	}

	var payload struct {
		SuiteID string `json:"suiteId"`
		Summary struct {
			Total  int `json:"total"`
			Passed int `json:"passed"`
			Failed int `json:"failed"`
		} `json:"summary"`
		Results []struct {
			CaseID     string `json:"caseId"`
			Passed     bool   `json:"passed"`
			DurationMs int64  `json:"durationMs"`
			Error      string `json:"error,omitempty"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode run response: %v", err)
	}
	if payload.SuiteID != "run-suite" {
		t.Errorf("suiteId = %q", payload.SuiteID)
	}
	if payload.Summary.Total != 2 || payload.Summary.Passed != 1 || payload.Summary.Failed != 1 {
		t.Errorf("summary = %+v, want 2/1/1", payload.Summary)
	}
	if len(payload.Results) != 2 {
		t.Fatalf("results = %d, want 2 — a failing case must not abort the suite", len(payload.Results))
	}
	byID := map[string]bool{}
	for _, r := range payload.Results {
		byID[r.CaseID] = r.Passed
		if r.DurationMs < 0 {
			t.Errorf("case %q negative duration %d", r.CaseID, r.DurationMs)
		}
	}
	if !byID["pass-1"] {
		t.Errorf("pass-1 did not pass")
	}
	if byID["fail-1"] {
		t.Errorf("fail-1 passed unexpectedly")
	}
	// Each case reached the model through the chat dispatch: two upstream turns.
	if len(*seen) != 2 {
		t.Errorf("upstream saw %d turns, want 2", len(*seen))
	}

	// The verdict is persisted for the dashboard listing.
	req, rec = evalReq(t, "GET", "/api/evals", "")
	h.HandleGetEvals(rec, req)
	var listing struct {
		RecentRuns []struct {
			SuiteID string `json:"suiteId"`
			Passed  int    `json:"passed"`
			Failed  int    `json:"failed"`
		} `json:"recentRuns"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if len(listing.RecentRuns) != 1 || listing.RecentRuns[0].SuiteID != "run-suite" || listing.RecentRuns[0].Passed != 1 {
		t.Fatalf("recentRuns = %+v, want one run-suite run with 1 pass", listing.RecentRuns)
	}
}

func TestHandleRunEvalSuite_ModelTargetOverridesCaseModel(t *testing.T) {
	h, repo, seen := newEvalRunEnv(t, "The answer is 4.")
	// A case model with an unknown provider prefix cannot resolve, so a
	// suite-default run fails every case without reaching the upstream.
	if _, err := repo.SaveCustomEvalSuite("model-suite", "Model Suite", "", []db.EvalCase{
		{
			ID: "pass-1", Name: "Contains answer", Model: "nogit/nonexistent",
			Input:    db.EvalCaseInput{Messages: []db.EvalMessage{{Role: "user", Content: "What is 2+2?"}}},
			Expected: db.EvalCaseExpected{Strategy: "contains", Value: "answer"},
		},
	}); err != nil {
		t.Fatalf("seed suite: %v", err)
	}

	req, rec := evalReq(t, "POST", "/api/evals/run", `{"suiteId":"model-suite"}`)
	h.HandleRunEvalSuite(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("default run status = %d: %s", rec.Code, rec.Body.String())
	}
	var first struct {
		Summary struct {
			Passed int `json:"passed"`
		} `json:"summary"`
		Results []struct {
			Error string `json:"error,omitempty"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if first.Summary.Passed != 0 || len(first.Results) != 1 || first.Results[0].Error == "" {
		t.Fatalf("default run should fail the unroutable case: %+v body=%s", first, rec.Body.String())
	}
	if len(*seen) != 0 {
		t.Fatalf("default run reached the upstream %d times, want 0", len(*seen))
	}

	// Targeting a model replaces the case model for every case: the same
	// suite then reaches the fake deepseek upstream and grades.
	req, rec = evalReq(t, "POST", "/api/evals/run", `{"suiteId":"model-suite","target":{"type":"model","id":"deepseek/deepseek-chat"}}`)
	h.HandleRunEvalSuite(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("targeted run status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(*seen) != 1 {
		t.Fatalf("targeted run reached the upstream %d times, want 1 — the target did not override the model", len(*seen))
	}
	var second struct {
		TargetType  string `json:"targetType"`
		TargetID    string `json:"targetId"`
		TargetLabel string `json:"targetLabel"`
		Summary     struct {
			Passed int `json:"passed"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if second.TargetType != "model" || second.TargetID != "deepseek/deepseek-chat" || second.TargetLabel != "Model: deepseek/deepseek-chat" {
		t.Errorf("target not recorded on the run: %+v", second)
	}
	if second.Summary.Passed != 1 {
		t.Errorf("targeted run passed %d cases, want 1", second.Summary.Passed)
	}
}

func TestHandleRunEvalSuite_Rejects(t *testing.T) {
	h, _, _ := newEvalRunEnv(t, "x")

	req, rec := evalReq(t, "POST", "/api/evals/run", `{"suiteId":"ghost"}`)
	h.HandleRunEvalSuite(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown suite status = %d, want 404", rec.Code)
	}

	req, rec = evalReq(t, "POST", "/api/evals/run", `{"suiteId":"run-suite","apiKeyId":"missing-key"}`)
	h.HandleRunEvalSuite(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown key status = %d, want 400", rec.Code)
	}

	req, rec = evalReq(t, "POST", "/api/evals/run", `{"suiteId":"run-suite","target":{"type":"model"}}`)
	h.HandleRunEvalSuite(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("model target without id status = %d, want 400", rec.Code)
	}
}
