package dashboard

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"encoding/json/jsontext"
	json "encoding/json/v2"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

// Teams with shared budgets and per-key billing history (issue #2676). The
// CRUD surface mirrors OmniRoute's /api/teams routes: create/list/get/patch/
// archive, member assignment with a retryable conflict on a lost race, and
// the per-key billing history read. Every mutation is audit-logged by the
// dashboard's AuditMiddleware off the route pattern (teams.create,
// teams.members.update, ...).

// isRetryableAssignment maps the sentinel errors of the assignment path to
// the status codes the dashboard routes use: 404 for missing rows, 409 for
// archived teams and for the retryable concurrent-assignment conflict.
func teamErrorStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case isTeamNotFound(err):
		return http.StatusNotFound
	case isTeamConflict(err):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func isTeamNotFound(err error) bool {
	for _, target := range []error{db.ErrTeamNotFound, db.ErrKeyNotFound, db.ErrTeamMemberNotFound} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

func isTeamConflict(err error) bool {
	for _, target := range []error{db.ErrTeamArchived, db.ErrConcurrentAssignment, db.ErrTeamNameExists} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// isTeamInvalid reports whether the error is a validation failure (400).
func isTeamInvalid(err error) bool {
	return errors.Is(err, db.ErrInvalidTeam)
}

// decodeTeamBody decodes the JSON request body into req, answering 400 on a
// malformed payload.
func decodeTeamBody(w http.ResponseWriter, r *http.Request, req any) bool {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	if err := json.Unmarshal(body, req); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// writeTeamError answers with the status the sentinel maps to, 400 for
// validation failures, 500 otherwise.
func writeTeamError(w http.ResponseWriter, err error, action string) {
	status := teamErrorStatus(err)
	if status == http.StatusInternalServerError && !isTeamInvalid(err) {
		log.Error("teams", action+" failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to "+action)
		return
	}
	if isTeamInvalid(err) {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	handlerutil.WriteJSONError(w, status, err.Error())
}

// HandleListTeams handles GET /api/teams?includeArchived=true&includeKeyOptions=true.
func (h *DashboardHandler) HandleListTeams(w http.ResponseWriter, r *http.Request) {
	includeArchived := r.URL.Query().Get("includeArchived") == "true"
	teams, err := h.Repo.ListTeams(includeArchived)
	if err != nil {
		log.Error("teams", "list failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to list teams")
		return
	}
	if teams == nil {
		teams = []*db.Team{}
	}
	body := map[string]any{"teams": teams}
	if r.URL.Query().Get("includeKeyOptions") == "true" {
		options, err := h.Repo.ListTeamKeyOptions()
		if err != nil {
			log.Error("teams", "list key options failed", "error", err)
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to list teams")
			return
		}
		if options == nil {
			options = []*db.TeamKeyOption{}
		}
		body["keyOptions"] = options
	}
	handlerutil.WriteJSON(w, http.StatusOK, body)
}

// HandleCreateTeam handles POST /api/teams → 201 with the team. A duplicate
// name (case-insensitive) is a 409, matching the NOCASE-unique index both
// engines carry.
func (h *DashboardHandler) HandleCreateTeam(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name           *string  `json:"name"`
		Description    *string  `json:"description"`
		MaxBudgetUsd   *float64 `json:"maxBudgetUsd"`
		BudgetDuration *string  `json:"budgetDuration"`
	}
	if !decodeTeamBody(w, r, &req) {
		return
	}
	team := &db.Team{
		Name:           derefString(req.Name),
		Description:    derefString(req.Description),
		MaxBudgetUsd:   req.MaxBudgetUsd,
		BudgetDuration: req.BudgetDuration,
	}
	if err := h.Repo.CreateTeam(team); err != nil {
		writeTeamError(w, err, "create team")
		return
	}
	handlerutil.WriteJSON(w, http.StatusCreated, map[string]any{"team": team})
}

// HandleGetTeam handles GET /api/teams/{id}: the team, its open members, and
// the budget status computed exactly as the window machinery shapes it.
func (h *DashboardHandler) HandleGetTeam(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing team id")
		return
	}
	team, err := h.Repo.GetTeam(id)
	if err != nil {
		log.Error("teams", "read failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read team")
		return
	}
	if team == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "team not found")
		return
	}
	members, err := h.Repo.ListTeamMembers(id)
	if err != nil {
		log.Error("teams", "list members failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read team")
		return
	}
	if members == nil {
		members = []*db.TeamMember{}
	}
	body := map[string]any{"team": team, "members": members}
	if status := h.teamBudgetStatus(r, team); status != nil {
		body["budgetStatus"] = status
	}
	handlerutil.WriteJSON(w, http.StatusOK, body)
}

// HandleUpdateTeam handles PATCH /api/teams/{id}. The body is decoded as a
// field map so the budget fields carry presence: absent = untouched, null =
// clear, matching upstream's undefined-vs-null rule.
func (h *DashboardHandler) HandleUpdateTeam(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing team id")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var raw map[string]jsontext.Value
	if err := json.Unmarshal(body, &raw); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := &db.TeamUpdate{}
	if v, ok := raw["name"]; ok {
		var name *string
		if err := json.Unmarshal(v, &name); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid name")
			return
		}
		u.Name = name
	}
	if v, ok := raw["description"]; ok {
		var description *string
		if err := json.Unmarshal(v, &description); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid description")
			return
		}
		u.Description = description
	}
	amountRaw, hasAmount := raw["maxBudgetUsd"]
	durationRaw, hasDuration := raw["budgetDuration"]
	if hasAmount {
		u.MaxBudgetUsdPresent = true
		var amount *float64
		if err := json.Unmarshal(amountRaw, &amount); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid maxBudgetUsd")
			return
		}
		u.MaxBudgetUsd = amount
	}
	if hasDuration {
		u.BudgetDurationPresent = true
		var duration *string
		if err := json.Unmarshal(durationRaw, &duration); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid budgetDuration")
			return
		}
		u.BudgetDuration = duration
	}
	team, err := h.Repo.UpdateTeam(id, u)
	if err != nil {
		writeTeamError(w, err, "update team")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"team": team})
}

// HandleArchiveTeam handles DELETE /api/teams/{id}. Archiving is soft: the
// team keeps its history, stops accepting keys, and stops being listed.
func (h *DashboardHandler) HandleArchiveTeam(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing team id")
		return
	}
	team, err := h.Repo.ArchiveTeam(id)
	if err != nil {
		writeTeamError(w, err, "archive team")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"team": team})
}

// HandleListTeamMembers handles GET /api/teams/{id}/members.
func (h *DashboardHandler) HandleListTeamMembers(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	members, err := h.teamMembers(w, id)
	if err != nil {
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"members": members})
}

// teamMembers reads the member list after the 404 check, shared by the
// members and assignment handlers.
func (h *DashboardHandler) teamMembers(w http.ResponseWriter, id string) ([]*db.TeamMember, error) {
	team, err := h.Repo.GetTeam(id)
	if err != nil {
		log.Error("teams", "read failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read team")
		return nil, err
	}
	if team == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "team not found")
		return nil, db.ErrTeamNotFound
	}
	members, err := h.Repo.ListTeamMembers(id)
	if err != nil {
		log.Error("teams", "list members failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to list team members")
		return nil, err
	}
	if members == nil {
		members = []*db.TeamMember{}
	}
	return members, nil
}

// HandleAssignTeamMember handles PUT /api/teams/{id}/members with
// {apiKeyId, expectedTeamId?}. A lost assignment race is a retryable 409,
// never a silent overwrite.
func (h *DashboardHandler) HandleAssignTeamMember(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing team id")
		return
	}
	var req struct {
		APIKeyID       string  `json:"apiKeyId"`
		ExpectedTeamID *string `json:"expectedTeamId"`
	}
	if !decodeTeamBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.APIKeyID) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "apiKeyId is required")
		return
	}
	// The archived check happens inside the assignment, but the team
	// existence check here gives the 404 before the 409 the way upstream's
	// route orders its guards.
	team, err := h.Repo.GetTeam(id)
	if err != nil {
		log.Error("teams", "read failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read team")
		return
	}
	if team == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "team not found")
		return
	}
	assignment, err := h.Repo.AssignApiKeyBillingTeam(req.APIKeyID, id, req.ExpectedTeamID)
	if err != nil {
		writeTeamError(w, err, "assign api key to team")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"assignment": assignment})
}

// HandleUnassignTeamMember handles DELETE /api/teams/{id}/members?apiKeyId=.
func (h *DashboardHandler) HandleUnassignTeamMember(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing team id")
		return
	}
	apiKeyID := r.URL.Query().Get("apiKeyId")
	if strings.TrimSpace(apiKeyID) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "apiKeyId is required")
		return
	}
	team, err := h.Repo.GetTeam(id)
	if err != nil {
		log.Error("teams", "read failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read team")
		return
	}
	if team == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "team not found")
		return
	}
	removed, err := h.Repo.UnassignApiKeyBillingTeam(apiKeyID, id)
	if err != nil {
		log.Error("teams", "unassign failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to unassign api key")
		return
	}
	if !removed {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "active team assignment not found")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"success": true})
}

// HandleGetApiKeyBillingHistory handles GET /api/keys/{id}/billing-history:
// the key's full billing-team audit trail, oldest first.
func (h *DashboardHandler) HandleGetApiKeyBillingHistory(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing apiKey id")
		return
	}
	history, err := h.Repo.ListApiKeyBillingHistory(id)
	if err != nil {
		log.Error("teams", "billing history read failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read billing history")
		return
	}
	if history == nil {
		history = []*db.ApiKeyBillingTeamHistory{}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"history": history})
}

// HandleGetTeamBudget handles GET /api/teams/{id}/budget: the shared budget
// read. It advances the anchored window first (the same call the operator's
// next read would make), then measures the spend over the window with the
// per-binding attribution rule, so what the dashboard shows as exhausted is
// exactly what a wire-path check would refuse on.
func (h *DashboardHandler) HandleGetTeamBudget(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing team id")
		return
	}
	team, err := h.Repo.GetTeam(id)
	if err != nil {
		log.Error("teams", "budget read failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read team")
		return
	}
	if team == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "team not found")
		return
	}
	team, err = h.Repo.AdvanceTeamBudgetWindow(team, time.Now().UTC())
	if err != nil {
		log.Error("teams", "budget window advance failed", "error", err, "id", id)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to read team budget")
		return
	}
	if status := h.teamBudgetStatus(r, team); status != nil {
		handlerutil.WriteJSON(w, http.StatusOK, status)
		return
	}
	// No budget armed: the ok status with no axes, the same vocabulary the
	// per-key budget read uses.
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"teamId": team.ID, "teamName": team.Name, "armed": false,
		"status": string(budget.StatusOK), "exceeded": false,
		"windowStart": "", "resetAt": "",
		"maxBudgetUsd": nil, "budgetDuration": team.BudgetDuration,
		"limitMicros": 0, "spentMicros": 0, "remainingMicros": 0,
	})
}

// teamBudgetStatus computes the shared-budget read for a team, or nil when
// no budget is armed.
func (h *DashboardHandler) teamBudgetStatus(r *http.Request, team *db.Team) map[string]any {
	if team.MaxBudgetUsd == nil || team.BudgetDuration == nil || team.BudgetResetAt == nil {
		return nil
	}
	w, ok := budget.ResolveTeamWindow(*team.BudgetDuration, *team.BudgetResetAt, time.Now().UTC())
	if !ok {
		return nil
	}
	limits := budget.TeamLimits{LimitMicros: budget.USDToMicros(*team.MaxBudgetUsd)}
	a, err := budget.AssessTeam(r.Context(), h.Repo, team.ID, limits, w)
	if err != nil {
		log.Error("teams", "budget assess failed", "error", err, "teamId", team.ID)
		return nil
	}
	status := string(a.Status)
	if status == "" {
		status = string(budget.StatusOK)
	}
	return map[string]any{
		"teamId":          team.ID,
		"teamName":        team.Name,
		"armed":           true,
		"status":          status,
		"exceeded":        a.Exceeded,
		"windowStart":     a.WindowStart,
		"resetAt":         a.ResetAt,
		"maxBudgetUsd":    team.MaxBudgetUsd,
		"budgetDuration":  team.BudgetDuration,
		"limitMicros":     limits.LimitMicros,
		"spentMicros":     a.Spend.Micros,
		"spentTokens":     a.Spend.Tokens,
		"remainingMicros": a.RemainingMicros,
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
