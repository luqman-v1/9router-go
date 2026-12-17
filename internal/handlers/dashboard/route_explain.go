package dashboard

import (
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/resilience"
)

// Routing decision explain API (issue #2709, port of OmniRoute
// src/app/api/routing/decisions/[requestId]/route.ts + routeExplain.ts): one
// recorded request, answered from the factors the dispatch path stored with
// its detail row. Weights and contributions are replayed verbatim — a
// query-time recompute is the drift bug the issue forbids. Deliberate
// divergences from OmniRoute are recorded in the changelog fragment.

// RouteExplainFactor is one recorded routing factor as the wire carries it.
type RouteExplainFactor struct {
	Name         string  `json:"name"`
	Value        string  `json:"value"`
	Status       string  `json:"status"` // positive | warning | negative | neutral
	Weight       float64 `json:"weight"`
	Contribution float64 `json:"contribution"`
}

// RouteExplainFallback is one failed attempt the request made before (or
// instead of) its final target.
type RouteExplainFallback struct {
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	StatusCode int    `json:"statusCode"`
	Error      string `json:"error,omitempty"`
	LatencyMs  int64  `json:"latencyMs"`
}

// RouteExplainResponse is the explanation object. The request summary fields
// sit at the top level beside factors[], per the issue contract.
type RouteExplainResponse struct {
	RequestID   string `json:"requestId"`
	GeneratedAt string `json:"generatedAt"`
	RouteType   string `json:"routeType"` // combo | direct
	Summary     string `json:"summary"`

	Model          string                 `json:"model"`
	RequestedModel string                 `json:"requestedModel"`
	Provider       string                 `json:"provider"`
	ConnectionID   string                 `json:"connectionId"`
	Account        string                 `json:"account,omitempty"`
	Status         string                 `json:"status"`
	DurationMs     int64                  `json:"durationMs"`
	Tokens         any                    `json:"tokens"`
	Combo          string                 `json:"combo,omitempty"`
	CacheSource    string                 `json:"cacheSource,omitempty"`
	Timestamp      string                 `json:"timestamp,omitempty"`
	Factors        []RouteExplainFactor   `json:"factors"`
	Fallbacks      []RouteExplainFallback `json:"fallbacksTriggered,omitempty"`
	Attempts       []storedRouteAttempt   `json:"attempts,omitempty"`
	Resilience     any                    `json:"resilience,omitempty"`
}

// storedRouteDetail mirrors the keys the chat package stores in the
// requestDetails row. json/v2 is case-sensitive, so the tags are the contract.
type storedRouteDetail struct {
	ID             string `json:"id"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	RequestedModel string `json:"requestedModel"`
	ConnectionID   string `json:"connectionId"`
	Account        string `json:"account"`
	Combo          string `json:"combo"`
	CacheSource    string `json:"cacheSource"`
	Status         string `json:"status"`
	Timestamp      string `json:"timestamp"`
	Latency        struct {
		Ttft  int64 `json:"ttft"`
		Total int64 `json:"total"`
	} `json:"latency"`
	Tokens        any                  `json:"tokens"`
	Attempts      []storedRouteAttempt `json:"attempts"`
	RouteDecision []RouteExplainFactor `json:"routeDecision"`
}

type storedRouteAttempt struct {
	ConnectionID string `json:"connectionId"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	StatusCode   int    `json:"statusCode"`
	Error        string `json:"error"`
	LatencyMs    int64  `json:"latencyMs"`
}

// HandleRouteDecision handles GET /api/routing/decisions/{requestId}.
// Unknown (or retention-pruned) ids are a 404, not a server fault.
func (h *DashboardHandler) HandleRouteDecision(w http.ResponseWriter, r *http.Request) {
	// A model id may contain a "/", so chi hands the segment still
	// percent-encoded (see HandleRequestDetail for the same read).
	id, err := url.PathUnescape(r.PathValue("requestId"))
	if err != nil || id == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid request id")
		return
	}
	raw, err := h.Repo.GetRequestDetailByID(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			handlerutil.WriteJSONError(w, http.StatusNotFound, "Routing decision not found")
			return
		}
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var row storedRouteDetail
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "stored request detail is unreadable")
		return
	}

	factors := row.RouteDecision
	if len(factors) == 0 {
		// Rows stored before the decision recorder shipped carry no factors;
		// derive them from the row's own recorded values — still the
		// request's own numbers, never live state.
		factors = factorsFromStoredRow(row)
	}

	resp := RouteExplainResponse{
		RequestID:   row.ID,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		RouteType:   "direct",
		Summary: fmt.Sprintf("Request %s was routed directly to %s/%s.",
			row.ID, orUnknown(row.Provider), orUnknown(row.Model)),
		Model:          row.Model,
		RequestedModel: row.RequestedModel,
		Provider:       row.Provider,
		ConnectionID:   row.ConnectionID,
		Account:        row.Account,
		Status:         row.Status,
		DurationMs:     row.Latency.Total,
		Tokens:         row.Tokens,
		CacheSource:    row.CacheSource,
		Timestamp:      row.Timestamp,
		Factors:        factors,
		Attempts:       row.Attempts,
	}
	if row.Combo != "" {
		resp.RouteType = "combo"
		resp.Combo = row.Combo
		resp.Summary = fmt.Sprintf("Request %s was routed through combo %s to %s/%s.",
			row.ID, row.Combo, orUnknown(row.Provider), orUnknown(row.Model))
	}
	for _, attempt := range row.Attempts {
		if attempt.StatusCode >= 400 || attempt.Error != "" {
			resp.Fallbacks = append(resp.Fallbacks, RouteExplainFallback{
				Provider:   attempt.Provider,
				Model:      attempt.Model,
				StatusCode: attempt.StatusCode,
				Error:      attempt.Error,
				LatencyMs:  attempt.LatencyMs,
			})
		}
	}
	resp.Resilience = h.routeExplainResilience(row.Provider)

	handlerutil.WriteJSON(w, http.StatusOK, resp)
}

// routeExplainResilience inspects the chosen target's live resilience state:
// the provider's breakers (direct path and per-egress) and its account
// cooldown gates. Nil when the resilience layer is not wired to this handler.
func (h *DashboardHandler) routeExplainResilience(provider string) any {
	if h == nil || h.Resilience == nil || provider == "" {
		return nil
	}
	breakers, gates := h.Resilience.Statuses()
	var providerBreakers []resilience.BreakerStatus
	var providerGates []resilience.SemaphoreStat
	for _, b := range breakers {
		if b.Name == provider || strings.HasPrefix(b.Name, provider+"|") {
			providerBreakers = append(providerBreakers, b)
		}
	}
	for _, g := range gates {
		// SemaphoreKey is provider:account:proxyHash.
		if strings.HasPrefix(g.Key, provider+":") {
			providerGates = append(providerGates, g)
		}
	}
	if len(providerBreakers) == 0 && len(providerGates) == 0 {
		return nil
	}
	return map[string]any{
		"breakers":     providerBreakers,
		"accountGates": providerGates,
	}
}

// factorsFromStoredRow rebuilds the baseline factors from the row's own
// recorded values, with the same weight table the recorder uses.
func factorsFromStoredRow(row storedRouteDetail) []RouteExplainFactor {
	factors := make([]RouteExplainFactor, 0, 5)
	if row.Combo != "" {
		factors = append(factors, RouteExplainFactor{
			Name: "Combo routing", Value: row.Combo,
			Status: "positive", Weight: 0.25, Contribution: 0.25,
		})
	} else {
		factors = append(factors, RouteExplainFactor{
			Name: "Direct routing", Value: strings.Trim(row.Provider+"/"+row.Model, "/"),
			Status: "neutral", Weight: 0.25, Contribution: 0.15,
		})
	}

	target := strings.Trim(row.Provider+"/"+row.Model, "/")
	targetStatus, targetContribution := "warning", 0.08
	if row.Provider != "" && row.Model != "" {
		targetStatus, targetContribution = "positive", 0.2
	}
	factors = append(factors, RouteExplainFactor{
		Name: "Provider target", Value: target,
		Status: targetStatus, Weight: 0.2, Contribution: targetContribution,
	})

	outcome := RouteExplainFactor{Name: "Request outcome", Value: row.Status, Weight: 0.2}
	switch row.Status {
	case "success":
		outcome.Status, outcome.Contribution = "positive", 0.2
	case "canceled":
		outcome.Status = "neutral"
	default:
		outcome.Status = "negative"
	}
	factors = append(factors, outcome)

	latency := RouteExplainFactor{
		Name: "Latency", Value: fmt.Sprintf("%dms", row.Latency.Total),
		Status: "negative", Weight: 0.1, Contribution: 0.02,
	}
	switch {
	case row.Latency.Total <= 5000:
		latency.Status, latency.Contribution = "positive", 0.1
	case row.Latency.Total <= 15000:
		latency.Status, latency.Contribution = "warning", 0.05
	}
	factors = append(factors, latency)

	cacheSource := row.CacheSource
	if cacheSource == "" {
		cacheSource = "upstream"
	}
	cache := RouteExplainFactor{Name: "Cache", Value: cacheSource, Status: "neutral", Weight: 0.05, Contribution: 0.025}
	if row.CacheSource == "semantic" {
		cache.Status, cache.Contribution = "positive", 0.05
	}
	factors = append(factors, cache)
	return factors
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
