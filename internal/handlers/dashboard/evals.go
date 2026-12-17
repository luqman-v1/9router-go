package dashboard

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"

	"github.com/go-chi/chi/v5"
)

// Eval runner (issue #2682): golden-set suites of prompt/expected-output cases
// executed against configured models, with exact | contains | regex | custom
// match strategies. A case is dispatched as an ordinary chat completion
// through the engine's own handler (the playground path), so routing, fallback
// and usage accounting stay the production paths. A failing case never aborts
// the suite: it is graded failed with its error recorded, and the run
// continues.

// evalDefaultCaseModel is the model a case is sent to when it names none and
// the run targets "suite defaults" (OmniRoute's EVAL_DEFAULT_CASE_MODEL).
const evalDefaultCaseModel = "gpt-4o"

// evalMaxRegexPattern bounds a regex expectation before compilation. Go's RE2
// is linear-time (the safe-regex catastrophic-backtracking guard has no Go
// counterpart to port), so the remaining guards are the size cap and compile
// rejection of patterns RE2 cannot express (backreferences, lookarounds).
const evalMaxRegexPattern = 512

// evalMaxActualSnippet caps the echoed model output in a verdict, matching
// OmniRoute's 240-character actualSnippet.
const evalMaxActualSnippet = 240

// evaluateEvalCase grades one case's actual output against its expectation.
// A strategy that cannot be executed grades failed with an error verdict, never
// a silent pass.
func evaluateEvalCase(c db.EvalCase, output string) db.EvalCaseResult {
	start := time.Now()
	res := db.EvalCaseResult{CaseID: c.ID, CaseName: c.Name}
	if len(output) > evalMaxActualSnippet {
		res.ActualSnippet = output[:evalMaxActualSnippet]
	} else {
		res.ActualSnippet = output
	}

	switch c.Expected.Strategy {
	case "exact":
		res.Passed = output == c.Expected.Value
	case "contains":
		res.Passed = strings.Contains(strings.ToLower(output), strings.ToLower(c.Expected.Value))
	case "regex":
		if len(c.Expected.Value) > evalMaxRegexPattern {
			res.Error = "regex pattern too large for safe evaluation"
			break
		}
		re, err := regexp.Compile(c.Expected.Value)
		if err != nil {
			res.Error = "regex pattern rejected: " + err.Error()
			break
		}
		res.Passed = re.MatchString(output)
	case "custom":
		// A custom evaluator is an in-process function reference; over the API
		// there is none, so the case grades failed with an explicit error —
		// the same verdict OmniRoute gives a custom case with no fn.
		res.Error = "custom strategy has no executable evaluator"
	default:
		res.Error = fmt.Sprintf("unknown strategy: %s", c.Expected.Strategy)
	}

	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

// evalCaptureWriter buffers one synthetic chat turn so the run can grade the
// body instead of forwarding it. The chat lane type-asserts http.Flusher with
// an ok-check, so the minimal writer is enough for a stream:false turn.
type evalCaptureWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *evalCaptureWriter) Header() http.Header { return w.header }

func (w *evalCaptureWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *evalCaptureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

// evalSuiteView is one suite as the API returns it: the suite plus its case
// count (the dashboard listing never re-counts).
type evalSuiteView struct {
	db.EvalSuite
	CaseCount int `json:"caseCount"`
}

func newEvalSuiteView(s *db.EvalSuite) evalSuiteView {
	return evalSuiteView{EvalSuite: *s, CaseCount: len(s.Cases)}
}

// HandleGetEvals handles GET /api/evals: every builtin suite, every persisted
// custom suite, and the most recent runs.
func (h *DashboardHandler) HandleGetEvals(w http.ResponseWriter, r *http.Request) {
	suites := make([]evalSuiteView, 0, 8)
	for _, s := range builtinEvalSuites() {
		suites = append(suites, newEvalSuiteView(s))
	}
	custom, err := h.Repo.ListCustomEvalSuites()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to list eval suites")
		return
	}
	for _, s := range custom {
		suites = append(suites, newEvalSuiteView(s))
	}

	runs, err := h.Repo.ListEvalRuns(20)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to list eval runs")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"suites":     suites,
		"recentRuns": runs,
	})
}

// HandleGetEvalSuite handles GET /api/evals/suites/{id}.
func (h *DashboardHandler) HandleGetEvalSuite(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if s := getBuiltinEvalSuite(id); s != nil {
		handlerutil.WriteJSON(w, http.StatusOK, newEvalSuiteView(s))
		return
	}
	s, err := h.Repo.GetCustomEvalSuite(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read eval suite")
		return
	}
	if s == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "suite not found")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, newEvalSuiteView(s))
}

// HandleSaveEvalSuite handles POST /api/evals/suites. A custom suite may never
// shadow a builtin id, and the case contract is enforced by the db layer.
func (h *DashboardHandler) HandleSaveEvalSuite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID          string        `json:"id"`
		Name        string        `json:"name"`
		Description string        `json:"description"`
		Cases       []db.EvalCase `json:"cases"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil || len(body) == 0 || json.Unmarshal(body, &req) != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if getBuiltinEvalSuite(req.ID) != nil {
		handlerutil.WriteJSONError(w, http.StatusConflict, "a custom suite may not shadow builtin suite id "+req.ID)
		return
	}
	saved, err := h.Repo.SaveCustomEvalSuite(req.ID, req.Name, req.Description, req.Cases)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, newEvalSuiteView(saved))
}

// HandleDeleteEvalSuite handles DELETE /api/evals/suites/{id}.
func (h *DashboardHandler) HandleDeleteEvalSuite(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if getBuiltinEvalSuite(id) != nil {
		handlerutil.WriteJSONError(w, http.StatusConflict, "builtin suites cannot be deleted")
		return
	}
	deleted, err := h.Repo.DeleteCustomEvalSuite(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to delete eval suite")
		return
	}
	if !deleted {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "suite not found")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// evalRunSummary is the aggregate block of a run response.
type evalRunSummary struct {
	Total    int `json:"total"`
	Passed   int `json:"passed"`
	Failed   int `json:"failed"`
	PassRate int `json:"passRate"`
}

// evalRunResponse is the POST /api/evals/run response: the persisted run plus
// its summary block.
type evalRunResponse struct {
	*db.EvalRun
	Summary evalRunSummary `json:"summary"`
}

// HandleRunEvalSuite handles POST /api/evals/run. The body is
// {suiteId, target?: {type: suite-default|model|combo, id?}, apiKeyId?}.
func (h *DashboardHandler) HandleRunEvalSuite(w http.ResponseWriter, r *http.Request) {
	if h.ChatH == nil {
		handlerutil.WriteJSONError(w, http.StatusServiceUnavailable, "chat engine unavailable")
		return
	}
	var req struct {
		SuiteID string `json:"suiteId"`
		Target  struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"target"`
		APIKeyID string `json:"apiKeyId"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || len(body) == 0 || json.Unmarshal(body, &req) != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if strings.TrimSpace(req.SuiteID) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "suiteId is required")
		return
	}
	switch req.Target.Type {
	case "", "suite-default", "model", "combo":
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "target.type must be suite-default, model or combo")
		return
	}
	if (req.Target.Type == "model" || req.Target.Type == "combo") && strings.TrimSpace(req.Target.ID) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "target.id is required for model and combo targets")
		return
	}

	// The key is resolved here, not trusted from the caller, exactly like the
	// playground: only an existing, active, unexpired row may scope the run.
	var key *models.APIKey
	if req.APIKeyID != "" {
		key, err = h.Repo.GetApiKeyByID(req.APIKeyID)
		if err != nil || key == nil || key.IsActive != 1 {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "unknown or inactive key")
			return
		}
		if key.ExpiresAt != nil && *key.ExpiresAt != "" {
			expires, parseErr := time.Parse(time.RFC3339, *key.ExpiresAt)
			if parseErr != nil || !time.Now().Before(expires) {
				handlerutil.WriteJSONError(w, http.StatusBadRequest, "expired API key")
				return
			}
		}
	}

	suite := getBuiltinEvalSuite(req.SuiteID)
	if suite == nil {
		suite, err = h.Repo.GetCustomEvalSuite(req.SuiteID)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read eval suite")
			return
		}
	}
	if suite == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "suite not found")
		return
	}

	// Sequential execution on purpose: one turn per case keeps the load on a
	// 1 vCPU box flat and the usage rows in run order.
	type caseMetrics struct {
		output   string
		duration int64
		err      string
		upstream bool // the case actually reached a model
	}
	metrics := make([]caseMetrics, len(suite.Cases))
	for i, c := range suite.Cases {
		metrics[i] = h.executeEvalCase(r, c, req.Target.Type, strings.TrimSpace(req.Target.ID), key)
	}

	run := &db.EvalRun{
		SuiteID:   suite.ID,
		SuiteName: suite.Name,
		TargetType: func() string {
			if req.Target.Type == "" {
				return "suite-default"
			}
			return req.Target.Type
		}(),
		TargetID: strings.TrimSpace(req.Target.ID),
	}
	switch run.TargetType {
	case "combo":
		run.TargetLabel = fmt.Sprintf("Combo: %s", run.TargetID)
	case "model":
		run.TargetLabel = fmt.Sprintf("Model: %s", run.TargetID)
	default:
		run.TargetLabel = "Suite defaults"
	}
	if key != nil {
		run.APIKeyID = key.ID
	}

	var latencySum int64
	var latencyN int64
	run.Results = make([]db.EvalCaseResult, len(suite.Cases))
	for i, c := range suite.Cases {
		res := evaluateEvalCase(c, metrics[i].output)
		if metrics[i].err != "" {
			// A case whose call errored never reached a model, so there is no
			// measured behaviour to grade: force the failure even when the
			// error text happens to match the expectation (#13137 semantics).
			res.Passed = false
			if res.Error == "" {
				res.Error = metrics[i].err
			}
		}
		run.Results[i] = res
		run.Total++
		if res.Passed {
			run.Passed++
		} else {
			run.Failed++
		}
		if metrics[i].upstream {
			latencySum += metrics[i].duration
			latencyN++
		}
	}
	if run.Total > 0 {
		run.PassRate = (run.Passed * 100) / run.Total
	}
	if latencyN > 0 {
		run.AvgLatencyMs = int(latencySum / latencyN)
	}

	if err := h.Repo.SaveEvalRun(run); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to persist eval run")
		return
	}
	// The summary block rides beside the run (the OmniRoute response shape):
	// the denormalized columns name the same numbers one level up.
	handlerutil.WriteJSON(w, http.StatusOK, evalRunResponse{
		EvalRun: run,
		Summary: evalRunSummary{run.Total, run.Passed, run.Failed, run.PassRate},
	})
}

// executeEvalCase sends one case as a chat completion through the engine's own
// handler and returns the model's text output, the wall time, and a non-empty
// error string when the turn did not produce a gradable answer.
func (h *DashboardHandler) executeEvalCase(r *http.Request, c db.EvalCase, targetType, targetID string, key *models.APIKey) (m struct {
	output   string
	duration int64
	err      string
	upstream bool
}) {
	model := c.Model
	if targetType == "model" || targetType == "combo" {
		model = targetID
	}
	if model == "" {
		model = evalDefaultCaseModel
	}

	payload := map[string]any{
		"model":      model,
		"messages":   c.Input.Messages,
		"stream":     false,
		"max_tokens": 512,
	}
	if c.Input.MaxTokens > 0 {
		payload["max_tokens"] = c.Input.MaxTokens
	}
	encoded, err := json.Marshal(payload, json.Deterministic(true))
	if err != nil {
		m.err = "failed to encode request"
		return m
	}

	ctx := r.Context()
	if key != nil {
		ctx = context.WithValue(ctx, middleware.ApiKeyContextKey, key)
	}
	inner := r.Clone(ctx)
	inner.Body = io.NopCloser(bytes.NewReader(encoded))
	inner.ContentLength = int64(len(encoded))
	inner.URL.Path = "/v1/chat/completions"
	inner.Header = inner.Header.Clone()
	inner.Header.Set("Content-Type", "application/json")
	// The dashboard session authorised this run; the engine lane would
	// authorise on a bearer token, which must not leak a dashboard credential
	// upstream through a header the executor forwards.
	inner.Header.Del("Authorization")

	cw := &evalCaptureWriter{header: make(http.Header)}
	start := time.Now()
	h.ChatH.HandleChatCompletions(cw, inner)
	m.duration = time.Since(start).Milliseconds()
	m.upstream = true

	status := cw.status
	if status == 0 {
		status = http.StatusOK
	}
	if status < 200 || status > 299 {
		m.err = evalExtractErrorMessage(cw.body.String(), status)
		m.output = "[ERROR] " + m.err
		return m
	}

	m.output = evalExtractChatOutput(cw.body.Bytes())
	if m.output == "" {
		m.output = "[No content returned]"
	}
	return m
}

// evalExtractChatOutput pulls the assistant text out of a chat-completions
// response body: choices[0].message.content as a string, or as an array of
// content parts joined by newline.
func evalExtractChatOutput(body []byte) string {
	var payload struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.Choices) == 0 {
		return ""
	}
	switch raw := payload.Choices[0].Message.Content.(type) {
	case string:
		return strings.TrimSpace(raw)
	case []any:
		joined := make([]string, 0, len(raw))
		for _, part := range raw {
			if m, ok := part.(map[string]any); ok {
				if t, ok := m["text"].(string); ok && t != "" {
					joined = append(joined, t)
				}
			}
		}
		return strings.TrimSpace(strings.Join(joined, "\n"))
	default:
		return ""
	}
}

// evalExtractErrorMessage reads an error body the way the dashboard does:
// error.message, then message, then a bare HTTP status.
func evalExtractErrorMessage(body string, status int) string {
	var payload struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &payload) == nil {
		if payload.Error != nil && payload.Error.Message != "" {
			return payload.Error.Message
		}
		if payload.Message != "" {
			return payload.Message
		}
	}
	return fmt.Sprintf("HTTP %d", status)
}
