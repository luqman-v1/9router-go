package dashboard

import (
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

const maxPlanNameLen = 200

const maxPlanDescriptionLen = 2000

const maxPlanModels = maxAllowlistEntries

type planRequest struct {
	ID               string   `json:"id"`
	Name             *string  `json:"name"`
	Description      *string  `json:"description"`
	LimitMicros      *int64   `json:"limitMicros"`
	LimitTokens      *int64   `json:"limitTokens"`
	RPMLimit         *int     `json:"rpmLimit"`
	TPMLimit         *int     `json:"tpmLimit"`
	RPHLimit         *int     `json:"rphLimit"`
	RPDLimit         *int     `json:"rpdLimit"`
	ConcurrencyLimit *int     `json:"concurrencyLimit"`
	Period           *string  `json:"period"`
	AlertPct         *int     `json:"alertPct"`
	HardCutoff       *bool    `json:"hardCutoff"`
	AllowedModels    []string `json:"allowedModels"`
}

type planResponse struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Description      string   `json:"description"`
	LimitMicros      int64    `json:"limitMicros"`
	LimitTokens      int64    `json:"limitTokens"`
	RPMLimit         int      `json:"rpmLimit"`
	TPMLimit         int      `json:"tpmLimit"`
	RPHLimit         int      `json:"rphLimit"`
	RPDLimit         int      `json:"rpdLimit"`
	ConcurrencyLimit int      `json:"concurrencyLimit"`
	Period           string   `json:"period"`
	AlertPct         int      `json:"alertPct"`
	HardCutoff       bool     `json:"hardCutoff"`
	AllowedModels    []string `json:"allowedModels"`
	CreatedAt        string   `json:"createdAt"`
	UpdatedAt        string   `json:"updatedAt"`
}

func (h *DashboardHandler) HandleListPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := h.Repo.ListPlans("default")
	if err != nil {
		log.Error("plans", "list failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to list plans")
		return
	}
	out := make([]planResponse, 0, len(plans))
	for _, p := range plans {
		out = append(out, planToResponse(p))
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"plans": out})
}

func (h *DashboardHandler) HandleCreatePlan(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var req planRequest
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	plan, err := h.planFromRequest(req, db.Plan{Period: db.PlanPeriodMonthly})
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	plan.ID = uuid.New().String()
	plan.TenantID = "default"

	if err := h.Repo.CreatePlan(plan); err != nil {
		log.Error("plans", "create failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to create plan")
		return
	}
	stored, err := h.Repo.GetPlan(plan.ID)
	if err != nil {
		log.Error("plans", "read back failed", "error", err, "id", plan.ID)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read the new plan")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, planToResponse(stored))
}

func (h *DashboardHandler) HandleGetPlan(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing plan id")
		return
	}
	plan, err := h.Repo.GetPlan(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "plan not found")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, planToResponse(plan))
}

func (h *DashboardHandler) HandleUpdatePlan(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing plan id")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	existing, err := h.Repo.GetPlan(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "plan not found")
		return
	}

	var req planRequest
	if err := json.Unmarshal(body, &req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	plan, err := h.planFromRequest(req, existing)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	plan.ID = id
	plan.TenantID = existing.TenantID

	// Every field is validated before the first write, so a refused request
	// leaves the row exactly as it was.
	if err := h.Repo.UpdatePlan(plan); err != nil {
		log.Error("plans", "update failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to update plan")
		return
	}
	stored, err := h.Repo.GetPlan(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read the updated plan")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, planToResponse(stored))
}

func (h *DashboardHandler) HandleDeletePlan(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing plan id")
		return
	}
	keys, err := h.Repo.CountPlanKeys(id)
	if err != nil {
		log.Error("plans", "count keys failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to count the plan's keys")
		return
	}
	if keys > 0 {
		handlerutil.WriteJSON(w, http.StatusConflict, map[string]any{
			"error": fmt.Sprintf("%d api key(s) still use this plan", keys),
			"keys":  keys,
		})
		return
	}
	if err := h.Repo.DeletePlan(id); err != nil {
		log.Error("plans", "delete failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to delete plan")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "id": id})
}

func (h *DashboardHandler) HandlePlanKeys(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing plan id")
		return
	}
	keys, err := h.Repo.CountPlanKeys(id)
	if err != nil {
		log.Error("plans", "count keys failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to count the plan's keys")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "keys": keys})
}

func (h *DashboardHandler) planFromRequest(req planRequest, base db.Plan) (db.Plan, error) {
	plan := base

	if req.Name != nil {
		plan.Name = strings.TrimSpace(*req.Name)
	}
	if plan.Name == "" {
		return db.Plan{}, fmt.Errorf("name is required")
	}
	if len(plan.Name) > maxPlanNameLen {
		return db.Plan{}, fmt.Errorf("name is too long")
	}
	if req.Description != nil {
		plan.Description = strings.TrimSpace(*req.Description)
	}
	if len(plan.Description) > maxPlanDescriptionLen {
		return db.Plan{}, fmt.Errorf("description is too long")
	}

	if req.LimitMicros != nil {
		plan.LimitMicros = *req.LimitMicros
	}
	if req.LimitTokens != nil {
		plan.LimitTokens = *req.LimitTokens
	}
	if req.RPMLimit != nil {
		plan.RPMLimit = *req.RPMLimit
	}
	if req.TPMLimit != nil {
		plan.TPMLimit = *req.TPMLimit
	}
	if req.RPHLimit != nil {
		plan.RPHLimit = *req.RPHLimit
	}
	if req.RPDLimit != nil {
		plan.RPDLimit = *req.RPDLimit
	}
	if req.ConcurrencyLimit != nil {
		plan.ConcurrencyLimit = *req.ConcurrencyLimit
	}
	if req.AlertPct != nil {
		plan.AlertPct = *req.AlertPct
	}
	if req.HardCutoff != nil {
		plan.HardCutoff = *req.HardCutoff
	}
	if req.Period != nil {
		plan.Period = strings.TrimSpace(*req.Period)
	}
	if req.AllowedModels != nil {
		models, err := validateModelAllowlist(cleanModelPatterns(req.AllowedModels))
		if err != nil {
			return db.Plan{}, err
		}
		if len(models) > maxPlanModels {
			return db.Plan{}, fmt.Errorf("too many allowed models (limit %d)", maxPlanModels)
		}
		plan.AllowedModels = models
	}

	if plan.LimitMicros < 0 || plan.LimitTokens < 0 {
		return db.Plan{}, fmt.Errorf("budget limits must be zero (unlimited) or positive")
	}
	if plan.RPMLimit < 0 || plan.TPMLimit < 0 || plan.RPHLimit < 0 || plan.RPDLimit < 0 || plan.ConcurrencyLimit < 0 {
		return db.Plan{}, fmt.Errorf("rate limits must be zero (unlimited) or positive")
	}
	// A period with no budget to measure is harmless, but an unknown one would
	// make the budget engine guess a window, so only the four known values pass.
	if !db.IsValidPlanPeriod(plan.Period) {
		return db.Plan{}, fmt.Errorf("period must be one of daily, weekly, monthly, total")
	}
	if plan.AlertPct < 0 || plan.AlertPct > 100 {
		return db.Plan{}, fmt.Errorf("alertPct must be between 0 and 100")
	}
	return plan, nil
}

func planToResponse(p db.Plan) planResponse {
	out := planResponse{
		ID:               p.ID,
		Name:             p.Name,
		Description:      p.Description,
		LimitMicros:      p.LimitMicros,
		LimitTokens:      p.LimitTokens,
		RPMLimit:         p.RPMLimit,
		TPMLimit:         p.TPMLimit,
		RPHLimit:         p.RPHLimit,
		RPDLimit:         p.RPDLimit,
		ConcurrencyLimit: p.ConcurrencyLimit,
		Period:           p.Period,
		AlertPct:         p.AlertPct,
		HardCutoff:       p.HardCutoff,
		AllowedModels:    p.AllowedModels,
		CreatedAt:        p.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:        p.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if out.AllowedModels == nil {
		out.AllowedModels = []string{}
	}
	return out
}
