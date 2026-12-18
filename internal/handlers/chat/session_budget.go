package chat

import (
	"context"
	"net/http"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/middleware"
)

// Per-session budget and iteration caps (issue #2721, LiteLLM's
// max_budget_per_session / max_iterations): a key can cap what one agent
// session may spend and how many calls it may make, so a runaway agent loop
// stops at the gateway instead of on the invoice. The gate runs where the
// session id is already on the request context, beside the tag budget gate
// and before any cache answer: a session at its cap is refused, not served
// from a cache that would hide the cap.
//
// One admitted request is one iteration. The cap counts the loop's calls as
// the client made them — a request the pipeline later refuses on another
// axis (an unknown model, a model budget) still consumed a loop turn, which
// is the traffic the cap exists to bound; a combo's internal failovers do
// not count, they are one call from the client's side. The gate runs before
// withConversationSession: only a client-declared session id (header or
// metadata) is measured, never the internal conversation fingerprint that
// lift installs for account affinity.
//
// The measured spend is the settled counter charged from logUsage plus the
// in-flight holds on budget.SessionDim — ledger-shaped numbers without a
// ledger read, on the comboBudget precedent: process-local, a restart opens
// a fresh window, the durable attribution being the agent_sessions
// aggregate.

// enforceSessionCaps refuses a request whose session has spent its spend or
// iteration ceiling, or which a require-session-id key cannot attribute. It
// returns true when a refusal was written.
//
// Every inert shape short-circuits before any read: a key with no cap column
// set behaves byte-identically to before (default 0 = off, existing keys
// unaffected), and a capped key's sessionless request is only refused when
// the key demands attribution.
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
