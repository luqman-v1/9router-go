package chat

import (
	"context"
	"net/http"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
)

func (h *ChatHandler) enforceSessionCaps(w http.ResponseWriter, r *http.Request, ctx context.Context) bool {
	key := middleware.AuthenticatedApiKeyFromContext(ctx)
	if key == nil || key.Key == "" {
		return false
	}
	if key.MaxBudgetPerSession <= 0 && key.MaxIterations <= 0 && !key.RequireSessionID {
		return false
	}
	sessionID := handlerutil.GetSessionID(ctx)
	if key.RequireSessionID && sessionID == "" {
		log.Warn("rate limit", "session id required", "key", key.ID)
		middleware.RejectSessionIDRequired(w)
		return true
	}
	if sessionID == "" {
		// No identity to measure: an uncapped-for-this-request shape, the
		// same answer session affinity gives an anonymous call.
		return false
	}
	// The spend ceiling first, so a 402 does not also consume an iteration.
	if key.MaxBudgetPerSession > 0 {
		if u := budget.SessionUsageFor(key.Key, sessionID); u.Micros+budget.HeldMicros(budget.SessionDim(key.Key, sessionID)) >= key.MaxBudgetPerSession {
			log.Warn("rate limit", "session budget exhausted", "key", key.ID, "session", sessionID,
				"spendMicros", u.Micros, "limitMicros", key.MaxBudgetPerSession)
			middleware.RejectSessionBudgetExhausted(w, sessionID, u.Micros, key.MaxBudgetPerSession)
			return true
		}
	}
	if key.MaxIterations > 0 && !budget.AdmitSessionIteration(key.Key, sessionID, key.MaxIterations) {
		used := budget.SessionUsageFor(key.Key, sessionID).Iterations
		log.Warn("rate limit", "session iteration cap reached", "key", key.ID, "session", sessionID,
			"iterations", used, "limit", key.MaxIterations)
		middleware.RejectSessionIterationsExhausted(w, sessionID, used, key.MaxIterations)
		return true
	}
	return false
}
