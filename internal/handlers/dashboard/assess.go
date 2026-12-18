package dashboard

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"9router/proxy/internal/assessment"
	"9router/proxy/internal/handlerutil"
)

// The assessment endpoint (issue #2683, OmniRoute src/app/api/assess/route.ts):
// POST /api/assess runs one probe/categorize/self-heal sweep over a scope and
// GET /api/assess returns every stored verdict. The probes travel the same
// chat dispatch real traffic uses, so the measured verdict — and the breaker
// charge a model-scoped failure earns — is the one the public lane would
// record, not a private copy. A sweep is operator-triggered and paced, never
// request-path work.

// assessRunMu serialises sweeps: one run at a time, so two dashboard tabs
// cannot double-probe the same pairs concurrently.
var assessRunMu sync.Mutex

func (h *DashboardHandler) probeDispatch() assessment.ProbeDispatch {
	if h.assessDispatch != nil {
		return h.assessDispatch
	}
	chatH := h.ChatH
	return func(ctx context.Context, body []byte) (int, []byte, error) {
		req, err := http.NewRequestWithContext(handlerutil.WithProbeContext(ctx),
			http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		chatH.HandleChatCompletions(rec, req)
		return rec.Code, rec.Body.Bytes(), nil
	}
}

type assessScopeBody struct {
	Type       string `json:"type"`
	ProviderID string `json:"providerId"`
	ModelID    string `json:"modelId"`
}

type assessRequest struct {
	Scope   assessScopeBody `json:"scope"`
	Level   string          `json:"level"`
	Trigger string          `json:"trigger"`
}

// HandleAssess handles POST /api/assess: {scope:{type: all|provider|model,
// providerId?, modelId?}, level: quick|standard|deep, trigger?}.
func (h *DashboardHandler) HandleAssess(w http.ResponseWriter, r *http.Request) {
	if (h.assessDispatch == nil && h.ChatH == nil) || h.Repo == nil {
		handlerutil.WriteJSONError(w, http.StatusServiceUnavailable, "chat engine unavailable")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()
	var req assessRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}
	if err := req.validate(); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	targets, err := h.assessTargets(req.Scope)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	level := assessment.ProbeLevel(req.Level)
	if req.Level == "" {
		level = assessment.ProbeLevelQuick
	} else {
		switch level {
		case assessment.ProbeLevelQuick, assessment.ProbeLevelStandard, assessment.ProbeLevelDeep:
		default:
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "unknown level: "+req.Level)
			return
		}
	}
	trigger := assessment.AssessmentTrigger(req.Trigger)
	if trigger == "" {
		trigger = assessment.TriggerOnDemand
	}

	if !assessRunMu.TryLock() {
		handlerutil.WriteJSONError(w, http.StatusConflict, "assessment already running")
		return
	}
	defer assessRunMu.Unlock()

	eng := assessment.NewAssessor(h.probeDispatch(), h.Repo, assessment.DefaultConfig())
	run, err := eng.RunAssessment(r.Context(), targets, level, trigger)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := h.Repo.ListAssessments(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"run": run, "data": rows})
}

func errBadRequest(msg string) error { return errors.New(msg) }

func (req assessRequest) validate() error {
	switch req.Scope.Type {
	case assessment.ScopeAll:
		return nil
	case assessment.ScopeProvider:
		if req.Scope.ProviderID == "" {
			return errBadRequest("provider scope needs providerId")
		}
		return nil
	case assessment.ScopeModel:
		if req.Scope.ModelID == "" {
			return errBadRequest("model scope needs modelId")
		}
		return nil
	default:
		return errBadRequest("unknown scope type: " + req.Scope.Type)
	}
}

// assessTargets resolves the run's provider/model pairs. The catalogue source
// is the custom-model table — the rows an operator actually routes — because
// probing a static catalog nobody asked about is exactly the cost the
// model-health loop exists to avoid. A model scope naming no provider covers
// every provider alias that serves that model id.
func (h *DashboardHandler) assessTargets(scope assessScopeBody) ([]assessment.Target, error) {
	customs, err := h.Repo.GetCustomModels()
	if err != nil {
		return nil, err
	}
	var targets []assessment.Target
	for _, cm := range customs {
		if cm == nil || cm.ID == "" || cm.ProviderAlias == "" {
			continue
		}
		if !isLLMCustomType(cm.Type) {
			// Image/audio/video rows reject a chat probe on their own terms;
			// the assessment engine measures chat pairs.
			continue
		}
		switch scope.Type {
		case assessment.ScopeProvider:
			if cm.ProviderAlias != scope.ProviderID {
				continue
			}
		case assessment.ScopeModel:
			if cm.ID != scope.ModelID {
				continue
			}
			if scope.ProviderID != "" && cm.ProviderAlias != scope.ProviderID {
				continue
			}
		}
		targets = append(targets, assessment.Target{Provider: cm.ProviderAlias, Model: cm.ID})
	}
	// An explicit model scope may address a pair that has no custom row.
	if scope.Type == assessment.ScopeModel && scope.ProviderID != "" && len(targets) == 0 {
		targets = append(targets, assessment.Target{Provider: scope.ProviderID, Model: scope.ModelID})
	}
	return targets, nil
}

// isLLMCustomType keeps image/audio/video rows out of a chat probe, matching
// the model-health scheduler's candidate filter.
func isLLMCustomType(modelType string) bool {
	switch strings.TrimSpace(modelType) {
	case "", "llm", "chat", "completion":
		return true
	}
	return false
}

// HandleGetAssessments handles GET /api/assess: every stored verdict, so the
// dashboard renders measured health instead of catalog promises.
func (h *DashboardHandler) HandleGetAssessments(w http.ResponseWriter, r *http.Request) {
	if h.Repo == nil {
		handlerutil.WriteJSONError(w, http.StatusServiceUnavailable, "repository unavailable")
		return
	}
	rows, err := h.Repo.ListAssessments(r.Context())
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": rows})
}
