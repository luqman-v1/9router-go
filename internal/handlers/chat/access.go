package chat

import (
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

// SentinelDenyAll aliases db.SentinelDenyAll.
const SentinelDenyAll = db.SentinelDenyAll

// ErrPolicyUnavailable is the typed 503 indicating policy storage or repo failure.
type ErrPolicyUnavailable struct {
	Message string
}

func (e *ErrPolicyUnavailable) Error() string {
	return e.Message
}

// IsPolicyUnavailable reports whether err is ErrPolicyUnavailable.
func IsPolicyUnavailable(err error) bool {
	var target *ErrPolicyUnavailable
	return errors.As(err, &target)
}

// ErrModelNotAllowed is the typed 403 the handlers translate. Callers match it
// with errors.As; it is deliberately distinct from a resolution failure, which
// is a 400 and means "no such model" rather than "not yours".
type ErrModelNotAllowed struct {
	Model string
}

func (e *ErrModelNotAllowed) Error() string {
	return "model not permitted for this API key: " + e.Model
}

// IsModelNotAllowed reports whether err is the typed access denial.
func IsModelNotAllowed(err error) bool {
	var target *ErrModelNotAllowed
	return errors.As(err, &target)
}

func (h *ChatHandler) effectiveAllowedModels(key *models.APIKey) ([]string, error) {
	if h == nil || key == nil || key.ID == "" {
		return nil, nil
	}
	if h.Repo == nil {
		log.Error("chat", "nil repo, fail-closed", "apiKeyId", key.ID)
		return nil, &ErrPolicyUnavailable{Message: "Policy service temporarily unavailable"}
	}
	patterns, err := h.Repo.GetAllowedModels(key.ID)
	if err != nil {
		log.Error("chat", "allowlist read failed, fail-closed", "error", err, "apiKeyId", key.ID)
		return nil, &ErrPolicyUnavailable{Message: "Policy service temporarily unavailable"}
	}
	merged, err := h.withPlanPatterns(key.ID, key.PlanID, patterns)
	if err != nil {
		// The plan half of the policy is unknown, so the union is unknown.
		// Dropping the plan silently would leave the key's own rows alone,
		// and a key whose only rows came from its plan would become
		// unrestricted — the same fail-open the own-rows read above avoids.
		log.Error("chat", "plan read failed, fail-closed", "error", err, "apiKeyId", key.ID)
		return nil, &ErrPolicyUnavailable{Message: "Policy service temporarily unavailable"}
	}
	return merged, nil
}

func (h *ChatHandler) allowedModelPatterns(keyID string) []string {
	if h == nil || keyID == "" {
		return nil
	}
	if h.Repo == nil {
		log.Error("chat", "nil repo, fail-closed", "apiKeyId", keyID)
		return []string{SentinelDenyAll}
	}
	patterns, err := h.Repo.GetAllowedModels(keyID)
	if err != nil {
		log.Error("chat", "allowlist read failed, fail-closed", "error", err, "apiKeyId", keyID)
		return []string{SentinelDenyAll}
	}
	merged, err := h.withPlanPatterns(keyID, nil, patterns)
	if err != nil {
		// Same reason as the own-rows read above: an unknown plan half means
		// the union is unknown, and a key whose only rows came from its plan
		// would otherwise be treated as unrestricted.
		log.Error("chat", "plan read failed, fail-closed", "error", err, "apiKeyId", keyID)
		return []string{SentinelDenyAll}
	}
	return merged
}

func (h *ChatHandler) withPlanPatterns(keyID string, planID *string, own []string) ([]string, error) {
	if h.Repo == nil {
		return own, nil
	}
	var planPatterns []string
	if planID != nil && strings.TrimSpace(*planID) != "" {
		plan, err := h.Repo.GetPlan(strings.TrimSpace(*planID))
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				// The plan row is gone, or the database predates the
				// plans table: the key's own rows are all that is
				// left, and that is not a failure.
				return own, nil
			}
			if errors.Is(err, db.ErrNoPlansTable) {
				// A database without the plans table cannot have a
				// key on a plan.
				return own, nil
			}
			return nil, err
		}
		planPatterns = plan.AllowedModels
	} else if planID == nil {
		// The caller holds only a key id, so the plan id is unknown: one joined
		// read answers it. A caller that passed a known-empty plan id is not
		// here, so a key with no plan skips this query entirely.
		plans, err := h.Repo.GetPlansForKeys([]string{keyID})
		if err != nil {
			if errors.Is(err, db.ErrNoPlansTable) {
				// A database created before F-3 has no plans table, and
				// a key in it cannot be on a plan.
				return own, nil
			}
			return nil, err
		}
		planPatterns = plans[keyID].AllowedModels
	}
	if len(planPatterns) == 0 {
		return own, nil
	}
	return unionModelPatterns(own, planPatterns), nil
}

func unionModelPatterns(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, m := range list {
			m = strings.TrimSpace(m)
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func modelAllowed(patterns []string, candidates ...string) bool {
	allows, denies, entries := parseAllowRules(patterns)
	if entries == 0 {
		return true
	}
	for _, deny := range denies {
		for _, candidate := range candidates {
			if providers.MatchDenyEntry(deny, candidate) {
				return false
			}
		}
	}
	if len(allows) == 0 {
		// Deny-only: open except what was denied above.
		return true
	}
	for _, pattern := range allows {
		for _, candidate := range candidates {
			if providers.MatchAllowPattern(pattern, candidate) {
				return true
			}
		}
	}
	return false
}

func parseAllowRules(patterns []string) (allows, denies []string, entries int) {
	allows = make([]string, 0, len(patterns))
	denies = make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if term, ok := providers.IsDenyEntry(pattern); ok {
			denies = append(denies, term)
			entries++
			continue
		}
		allows = append(allows, pattern)
		entries++
	}
	return allows, denies, entries
}

func (h *ChatHandler) accessCandidates(modelID string) []string {
	return h.accessCandidatesCtx(context.Background(), modelID)
}

func (h *ChatHandler) checkModelAccess(key *models.APIKey, modelID string) error {
	return h.checkModelAccessCtx(context.Background(), key, modelID)
}

// writeModelAccessError maps a gate error onto the wire: a policy failure is 503,
// a typed denial is 403, anything else is a 400.
//
// The 403 envelope comes from the shared writer (handlerutil.WriteJSONError),
// so its type and code are permission_error / insufficient_quota — the same
// pair upstream's ERROR_TYPES[403] produces (open-sse/config/errorConfig.js).
// The message is upstream's exact client-facing sentence, so it names the
// model the client asked for and nothing else — never the key name and never
// the key's allow list.
//
// The 503 policy failure keeps its own shape: it is not an upstream status,
// so it carries a code of its own rather than the status-derived one.
func writeModelAccessError(w http.ResponseWriter, err error) {
	if IsPolicyUnavailable(err) {
		handlerutil.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]string{
				"message": "Policy service temporarily unavailable",
				"type":    "api_error",
				"code":    "policy_unavailable",
			},
		})
		return
	}
	// errors.As and IsModelNotAllowed ask the same question of the same
	// error type, so this is the same verdict the 403 branch used to get —
	// but the typed error is unwrapped HERE, and the unwrap result is
	// checked, so the branch cannot dereference a nil pointer.
	var denied *ErrModelNotAllowed
	if errors.As(err, &denied) {
		handlerutil.WriteJSONError(w, http.StatusForbidden, modelAccessDeniedMessage(denied.Model))
		return
	}
	handlerutil.WriteJSONError(w, http.StatusBadRequest, err.Error())
}

// modelAccessDeniedMessage is the client-facing sentence for a model-access
// denial. It reproduces upstream decolua/9router's
// `keyAccessDeniedMessage(requested)` from
// src/shared/constants/keyAccess.js verbatim:
//
//	export function keyAccessDeniedMessage(requested) {
//	  return `This API key is not allowed to use model "${requested}"`;
//	}
//
// Upstream calls it at src/sse/services/keyAccess.js:115 and sends it through
// errorResponse(FORBIDDEN, ...) -> buildErrorBody -> ERROR_TYPES[403]
// (open-sse/config/errorConfig.js) = {type: permission_error, code:
// insufficient_quota}. The model is interpolated raw, so it is quoted with
// double quotes and never escaped.
func modelAccessDeniedMessage(model string) string {
	return `This API key is not allowed to use model "` + model + `"`
}

func (h *ChatHandler) enforceModelAccess(w http.ResponseWriter, r *http.Request, modelID string) bool {
	if modelID == "" {
		return true
	}
	// A gateway-executed tool call (the hosted-web loop) re-enters the media
	// lane on behalf of a request whose key already passed this gate; the
	// synthesized request carries no credential of its own. The marker is set
	// only by in-process code, never from an inbound header.
	if handlerutil.IsInternalTool(r.Context()) {
		return true
	}
	err := h.checkModelAccessCtx(r.Context(), requestKey(r), modelID)
	if err == nil {
		return true
	}
	if IsModelNotAllowed(err) {
		log.Info("chat", "model denied by api key allowlist", "model", modelID)
	}
	writeModelAccessError(w, err)
	return false
}

func (h *ChatHandler) EnforceModelAccess(w http.ResponseWriter, r *http.Request, modelID string) bool {
	return h.enforceModelAccess(w, r, modelID)
}

func (h *ChatHandler) filterModelsByAccess(r *http.Request, key *models.APIKey, data []ModelInfoObject) ([]ModelInfoObject, error) {
	patterns, err := h.allowedModelsForRequest(r.Context(), key)
	if err != nil {
		return nil, err
	}
	if len(patterns) == 0 {
		return data, nil
	}
	out := make([]ModelInfoObject, 0, len(data))
	for _, m := range data {
		if modelAllowed(patterns, modelEntryCandidates(m)...) {
			out = append(out, m)
		}
	}
	return out, nil
}

func modelEntryCandidates(m ModelInfoObject) []string {
	owner := strings.TrimSpace(m.OwnedBy)
	if owner == "" || owner == "combo" {
		return []string{m.ID}
	}
	return []string{m.ID, owner + "/" + m.ID}
}

func kindEntriesAsModelInfo(data []map[string]any) []ModelInfoObject {
	out := make([]ModelInfoObject, 0, len(data))
	for _, entry := range data {
		id, _ := entry["id"].(string)
		owner, _ := entry["owned_by"].(string)
		if owner == "" {
			owner = id
		}
		out = append(out, ModelInfoObject{ID: id, Object: "model", OwnedBy: owner})
	}
	return out
}

func kindEntriesFromModelInfo(data []ModelInfoObject, kind string, created int64) []map[string]any {
	out := make([]map[string]any, 0, len(data))
	for _, m := range data {
		entryKind, endpoint := kind, kindEndpoint(kind)
		// The web listing is the one kind that publishes two lanes under one
		// request, so its per-entry kind and endpoint come from the entry
		// itself (`<alias>/search`, `<alias>/fetch`) rather than from the
		// requested kind.
		if kind == "web" {
			switch {
			case strings.HasSuffix(m.ID, "/search"):
				entryKind, endpoint = "webSearch", "/v1/search"
			case strings.HasSuffix(m.ID, "/fetch"):
				entryKind, endpoint = "webFetch", "/v1/web/fetch"
			}
		}
		out = append(out, map[string]any{
			"id":       m.ID,
			"object":   "model",
			"kind":     entryKind,
			"owned_by": m.OwnedBy,
			"endpoint": endpoint,
			"created":  created,
		})
	}
	return out
}

func kindEndpoint(kind string) string {
	switch kind {
	case "web":
		return "/v1/search"
	case "image":
		return "/v1/images/generations"
	case "tts":
		return "/v1/audio/speech"
	case "stt":
		return "/v1/audio/transcriptions"
	case "embedding":
		return "/v1/embeddings"
	case "rerank":
		return "/v1/rerank"
	case "systemone":
		return "/v1/systemone"
	default:
		return "/v1/chat/completions"
	}
}

func requestKey(r *http.Request) *models.APIKey {
	if r == nil {
		return nil
	}
	return middleware.GetAuthenticatedApiKey(r)
}
