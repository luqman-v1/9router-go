package dashboard

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/budget"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
)

// Provider-node capacity limits (docs/provider-limits-plan.md, PR4).
//
// A custom provider node is one upstream endpoint, so its limits are capacity
// rather than one caller's allowance: rpmLimit/tpmLimit bound what the endpoint
// tolerates, concurrencyLimit how many requests may be in flight, queueTimeoutMs
// how long one may wait for a slot, upstreamTimeoutMs how long one wait against
// the upstream itself may last, tokenQuota a lifetime token ceiling and
// contractExpiresAt the day the subscription behind it stops working. The
// enforcement lives in internal/handlers/chat (PR2/PR3); this file is the
// operator's view of it.
//
// The PUT merges instead of replacing, because a field the dashboard did not send
// is not a field the operator cleared: an omitted number keeps its stored value,
// an explicit 0 clears it, and an explicit number sets it. That is the same
// tri-state apiKeys already uses (mergeLimit), so an operator who learned one
// editor does not have to learn a second.

// ProviderNodeLimitsResponse is a node's policy plus the usage it is measured
// against, so the dashboard can render both from one read.
type ProviderNodeLimitsResponse struct {
	RPM            int `json:"rpm"`
	TPM            int `json:"tpm"`
	Concurrency    int `json:"concurrency"`
	TokenQuota     int `json:"tokenQuota"`
	QueueTimeoutMs int `json:"queueTimeoutMs"`
	// UpstreamTimeoutMs is the node's own upstream wait bound (issue #2686);
	// 0 inherits the global totalRequestTimeoutMs.
	UpstreamTimeoutMs int `json:"upstreamTimeoutMs"`
	// QuotaResetID is the usageHistory row the token quota is measured from, and
	// the reason usedTokens can fall back to zero without the history changing.
	QuotaResetID      int    `json:"quotaResetId"`
	ContractExpiresAt string `json:"contractExpiresAt,omitempty"`

	// UsedTokens is the number the quota gate compares against TokenQuota: the
	// lifetime prompt+completion sum since QuotaResetID, carryover included.
	UsedTokens int `json:"usedTokens"`
	// Expired mirrors the dispatch gate's own verdict, so a dashboard that shows
	// "expired" and a gateway that refuses cannot disagree about the same row.
	Expired bool `json:"expired"`

	// Live window and in-flight figures come from the in-process limiter. They are
	// zero when no limiter is wired, which is what a handler constructed outside a
	// boot sees — the same shape an unlimited node reports, so a caller that must
	// tell "unused" from "unobserved" reads the policy next to it.
	RPMUsedWindow     int `json:"rpmUsedWindow"`
	ActiveConcurrency int `json:"activeConcurrency"`

	// Per-period spend budget (issue #2689): the ceiling, its window and the
	// state the dispatch gate enforces right now, so a dashboard that shows
	// "approaching" and a gateway that warns cannot disagree. budgetStatus is
	// "ok", "approaching" or "exhausted", and absent when no ceiling is set.
	CostLimitMicros   int64  `json:"costLimitMicros"`
	CostPeriod        string `json:"costPeriod,omitempty"`
	CostAlertPct      int    `json:"costAlertPct"`
	CostHardCutoff    bool   `json:"costHardCutoff"`
	BudgetSpendMicros int64  `json:"budgetSpendMicros"`
	BudgetStatus      string `json:"budgetStatus,omitempty"`
	BudgetResetAt     string `json:"budgetResetAt,omitempty"`
}

// providerNodeLimitsFrom assembles the response from values the caller already
// holds, so a list read costs one query for the policies and one for the usage
// rather than a read per node. spendState is the node's budget assessment: nil
// when no cost ceiling is armed, which is what leaves budgetStatus absent.
func (h *DashboardHandler) providerNodeLimitsFrom(nodeID string, limits db.ProviderLimits, used int, spendState *budget.Assessment) ProviderNodeLimitsResponse {
	res := ProviderNodeLimitsResponse{
		RPM:               limits.RPM,
		TPM:               limits.TPM,
		Concurrency:       limits.Concurrency,
		TokenQuota:        limits.TokenQuota,
		QueueTimeoutMs:    limits.QueueTimeoutMs,
		QuotaResetID:      limits.QuotaResetID,
		ContractExpiresAt: limits.ContractExpiresAt,
		UsedTokens:        used,
		Expired:           limits.Expired(time.Now()),

		CostLimitMicros: limits.CostLimitMicros,
		CostPeriod:      limits.CostPeriod,
		CostAlertPct:    limits.CostAlertPct,
		CostHardCutoff:  limits.CostHardCutoff,
	}
	if spendState != nil {
		res.BudgetSpendMicros = spendState.Spend.Micros
		res.BudgetStatus = string(spendState.Status)
		res.BudgetResetAt = spendState.ResetAt
	}
	if h.Limiter != nil {
		res.RPMUsedWindow, res.ActiveConcurrency = h.Limiter.Snapshot(middleware.ProviderScopeKey(nodeID))
	}
	return res
}

// assessProviderBudget measures one node's window spend for the operator view.
// A nil answer means the budget is unarmed — no ceiling, no state. A failed
// spend read reports the error: the operator would rather see that the state
// could not be read than a zero that reads as a fresh window.
func (h *DashboardHandler) assessProviderBudget(ctx context.Context, nodeID string, limits db.ProviderLimits) (*budget.Assessment, error) {
	if limits.CostLimitMicros <= 0 {
		return nil, nil
	}
	state, err := budget.AssessProvider(ctx, h.Repo, nodeID, budget.Limits{
		LimitMicros: limits.CostLimitMicros,
		Period:      limits.CostPeriod,
		AlertPct:    limits.CostAlertPct,
		HardCutoff:  limits.CostHardCutoff,
	}, time.Now())
	if err != nil {
		return nil, err
	}
	return &state, nil
}

// providerNodeLimits reads one node's usage before assembling the response.
func (h *DashboardHandler) providerNodeLimits(ctx context.Context, nodeID string, limits db.ProviderLimits) (ProviderNodeLimitsResponse, error) {
	used, err := h.Repo.ProviderTokenUsage(ctx, nodeID)
	if err != nil {
		return ProviderNodeLimitsResponse{}, err
	}
	state, err := h.assessProviderBudget(ctx, nodeID, limits)
	if err != nil {
		return ProviderNodeLimitsResponse{}, err
	}
	return h.providerNodeLimitsFrom(nodeID, limits, used, state), nil
}

// HandleUpdateProviderNodeLimits handles PUT /api/provider-nodes/{id}/limits.
//
// The node must exist: a PUT to an id that names no row is a 404 rather than a
// silent success, because the dashboard would otherwise report a policy saved
// against a node the operator cannot find afterwards.
func (h *DashboardHandler) HandleUpdateProviderNodeLimits(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider node id")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	var patch struct {
		RPM               *int    `json:"rpm"`
		TPM               *int    `json:"tpm"`
		Concurrency       *int    `json:"concurrency"`
		TokenQuota        *int    `json:"tokenQuota"`
		QueueTimeoutMs    *int    `json:"queueTimeoutMs"`
		UpstreamTimeoutMs *int    `json:"upstreamTimeoutMs"`
		ContractExpiresAt *string `json:"contractExpiresAt"`
		// The per-period spend budget (issue #2689), merged with the same
		// tri-state semantics the counts above use.
		CostLimitMicros *int64  `json:"costLimitMicros"`
		CostPeriod      *string `json:"costPeriod"`
		CostAlertPct    *int    `json:"costAlertPct"`
		CostHardCutoff  *bool   `json:"costHardCutoff"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &patch); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
	}

	node, _, err := h.Repo.GetProviderNodeByID(id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if node == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "provider node not found")
		return
	}

	ctx := r.Context()
	current, err := h.Repo.GetProviderLimits(ctx, id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	merged := current
	pairs := []struct {
		field  string
		patch  *int
		target *int
	}{
		{"rpm", patch.RPM, &merged.RPM},
		{"tpm", patch.TPM, &merged.TPM},
		{"concurrency", patch.Concurrency, &merged.Concurrency},
		{"tokenQuota", patch.TokenQuota, &merged.TokenQuota},
		{"queueTimeoutMs", patch.QueueTimeoutMs, &merged.QueueTimeoutMs},
		{"upstreamTimeoutMs", patch.UpstreamTimeoutMs, &merged.UpstreamTimeoutMs},
	}
	for _, p := range pairs {
		v, err := mergeLimit(p.patch, p.target)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, p.field+": "+err.Error())
			return
		}
		*p.target = v
	}

	if patch.ContractExpiresAt != nil {
		expires, err := normalizeContractExpiry(*patch.ContractExpiresAt)
		if err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "contractExpiresAt: "+err.Error())
			return
		}
		merged.ContractExpiresAt = expires
	}

	if patch.CostLimitMicros != nil {
		if *patch.CostLimitMicros < 0 {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "costLimitMicros: cannot be negative")
			return
		}
		merged.CostLimitMicros = *patch.CostLimitMicros
	}
	if patch.CostPeriod != nil {
		period := strings.TrimSpace(*patch.CostPeriod)
		if period != "" && !db.IsValidPlanPeriod(period) {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "costPeriod: must be daily, weekly, monthly or total")
			return
		}
		merged.CostPeriod = period
	}
	if patch.CostAlertPct != nil {
		if *patch.CostAlertPct < 0 || *patch.CostAlertPct > 100 {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "costAlertPct: is a percentage (0-100)")
			return
		}
		merged.CostAlertPct = *patch.CostAlertPct
	}
	if patch.CostHardCutoff != nil {
		merged.CostHardCutoff = *patch.CostHardCutoff
	}

	if err := h.Repo.SetProviderLimits(ctx, id, merged); err != nil {
		if errors.Is(err, db.ErrNoSuchProviderNode) {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "provider node not found")
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	res, err := h.providerNodeLimits(ctx, id, merged)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"id":     id,
		"limits": res,
	})
}

// normalizeContractExpiry validates the operator's timestamp and stores it in the
// canonical shape the dispatch gate parses (RFC3339 UTC, or "" for no expiry).
//
// A date-only value is accepted because that is what a date input sends; storing
// it verbatim would be a value Expired() cannot parse, and an unreadable timestamp
// reads as "not expired", which is exactly the wrong answer for a date the
// operator picked.
func normalizeContractExpiry(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.UTC().Format(time.RFC3339), nil
	}
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return "", errors.New("must be RFC3339 (2026-01-31T00:00:00Z) or a date (2026-01-31)")
	}
	return parsed.UTC().Format(time.RFC3339), nil
}

// HandleResetProviderNodeQuota handles POST /api/provider-nodes/{id}/quota/reset.
//
// The reset moves the node's measurement mark to the end of its history rather
// than zeroing a counter, so the analytics reads behind it stay intact and no
// request can slip its usage onto the wrong side of the boundary. The response
// therefore reports usedTokens as zero while the history still holds the spend.
func (h *DashboardHandler) HandleResetProviderNodeQuota(w http.ResponseWriter, r *http.Request) {
	id := getURLParam(r, "id")
	if id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing provider node id")
		return
	}

	ctx := r.Context()
	mark, err := h.Repo.ResetProviderQuota(ctx, id)
	if err != nil {
		if errors.Is(err, db.ErrNoSuchProviderNode) {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "provider node not found")
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	limits, err := h.Repo.GetProviderLimits(ctx, id)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	state, err := h.assessProviderBudget(ctx, id, limits)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"id":           id,
		"quotaResetId": mark,
		"limits":       h.providerNodeLimitsFrom(id, limits, 0, state),
	})
}
