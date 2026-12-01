package chat

import (
	"net/http"
	"strconv"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/middleware"
	"9router/proxy/internal/models"
)

// Self-service status and session reads: GET /v1/me/status and
// GET /v1/me/sessions (OmniRoute@v3.8.54,
// src/app/api/v1/me/{status,sessions}/route.ts).
//
// Both answer about the key that authenticated the request and nothing else:
// the ledger is read through the same three-way attribution the token quota
// uses, so one key can never see another key's rows.

// meAuthKey resolves the authenticated key, or nil when the caller is
// unauthenticated. An empty id is the env-key case upstream answers 401 for.
func meAuthKey(r *http.Request) *models.APIKey {
	key := middleware.GetAuthenticatedApiKey(r)
	if key == nil || key.ID == "" {
		return nil
	}
	return key
}

// meInt renders a nullable integer limit: 0/absent means "not set", which is
// what the key row stores for an unlimited axis.
func meInt(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// meLimits is the key's configured ceilings, resolved from the row. The plan's
// values are already merged into these columns at write time, so the row is
// the whole answer.
type meLimits struct {
	RateLimitRPM         int    `json:"rateLimitRPM"`
	RateLimitRPH         int    `json:"rateLimitRPH"`
	RateLimitRPD         int    `json:"rateLimitRPD"`
	RateLimitTPM         int    `json:"rateLimitTPM"`
	RateLimitConcurrency int    `json:"rateLimitConcurrency"`
	TokenQuota           int    `json:"tokenQuota"`
	LimitMicros          int64  `json:"limitMicros"`
	LimitTokens          int64  `json:"limitTokens"`
	BudgetPeriod         string `json:"budgetPeriod"`
	AlertPct             int    `json:"alertPct"`
	HardCutoff           bool   `json:"hardCutoff"`
	ContextLimit         int    `json:"contextLimit"`
}

func meLimitsOf(key *models.APIKey) meLimits {
	return meLimits{
		RateLimitRPM:         meInt(key.RateLimitRPM),
		RateLimitRPH:         meInt(key.RateLimitRPH),
		RateLimitRPD:         meInt(key.RateLimitRPD),
		RateLimitTPM:         meInt(key.RateLimitTPM),
		RateLimitConcurrency: meInt(key.RateLimitConcurrency),
		TokenQuota:           meInt(key.TokenQuota),
		LimitMicros:          key.LimitMicros,
		LimitTokens:          key.LimitTokens,
		BudgetPeriod:         key.BudgetPeriod,
		AlertPct:             key.AlertPct,
		HardCutoff:           key.HardCutoff,
		ContextLimit:         meInt(key.ContextLimit),
	}
}

// meKeyStatus is the key half of the status payload.
type meKeyStatus struct {
	ID         string  `json:"id"`
	Name       *string `json:"name,omitempty"`
	IsActive   int     `json:"isActive"`
	CreatedAt  string  `json:"createdAt"`
	ExpiresAt  *string `json:"expiresAt,omitempty"`
	LastUsedAt *string `json:"lastUsedAt,omitempty"`
	UsedCount  *int    `json:"usedCount,omitempty"`
}

// meStatusResponse is the /v1/me/status payload: the key, its limits, its
// model allowlist and one usage aggregate per window.
type meStatusResponse struct {
	Key           meKeyStatus                     `json:"key"`
	Limits        meLimits                        `json:"limits"`
	AllowedModels []string                        `json:"allowedModels"`
	Usage         map[string]db.UsageWindowTotals `json:"usage"`
}

// meStatusClock is the wall clock the usage windows are derived from. It is a
// variable only so tests can pin the day: the day, ISO week and month windows
// come from it, and without a pin the fixture had to place its seed rows
// relative to the day the suite happened to run - which is how it broke for the
// first week of every month. See TestHandleMeStatusPayload.
var meStatusClock = time.Now

// HandleMeStatus answers GET /v1/me/status: the authenticated key's identity,
// its configured limits, its model allowlist and its spend in the UTC day,
// UTC ISO week, UTC month and lifetime windows.
func (h *ChatHandler) HandleMeStatus(w http.ResponseWriter, r *http.Request) {
	key := meAuthKey(r)
	if key == nil {
		handlerutil.WriteJSONError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	if h == nil || h.Repo == nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	repo := h.Repo
	ctx := r.Context()

	now := meStatusClock().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	thisWeek := today.AddDate(0, 0, -int((today.Weekday()+6)%7))
	thisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	todayTotals, weekTotals, monthTotals, lifetimeTotals, err := repo.GetApiKeyUsageWindows(
		ctx, key.ID, key.Key,
		today.Format(time.RFC3339),
		thisWeek.Format(time.RFC3339),
		thisMonth.Format(time.RFC3339),
	)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Failed to build API key status")
		return
	}
	usage := map[string]db.UsageWindowTotals{
		"today":     todayTotals,
		"thisWeek":  weekTotals,
		"thisMonth": monthTotals,
		"lifetime":  lifetimeTotals,
	}

	allowedModels, err := repo.GetAllowedModels(key.ID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Failed to build API key status")
		return
	}

	handlerutil.WriteJSON(w, http.StatusOK, meStatusResponse{
		Key: meKeyStatus{
			ID:         key.ID,
			Name:       key.Name,
			IsActive:   key.IsActive,
			CreatedAt:  key.CreatedAt,
			ExpiresAt:  key.ExpiresAt,
			LastUsedAt: key.LastUsedAt,
			UsedCount:  key.UsedCount,
		},
		Limits:        meLimitsOf(key),
		AllowedModels: allowedModels,
		Usage:         usage,
	})
}

// meSessionsDefaultLimit is the page size an unparameterised request gets.
const meSessionsDefaultLimit = 50

// meSessionsResponse is the /v1/me/sessions payload.
type meSessionsResponse struct {
	Sessions []db.SelfServiceSessionRow `json:"sessions"`
	Total    int                        `json:"total"`
	Limit    int                        `json:"limit"`
	Offset   int                        `json:"offset"`
}

// parseMeSessionsQuery validates the query string. Every failure is a 400: a
// client that typo'd a sort key must learn, not get a silently different page.
func parseMeSessionsQuery(q map[string][]string) (db.SelfServiceSessionQuery, string) {
	get := func(name string) string {
		values := q[name]
		if len(values) == 0 {
			return ""
		}
		return values[len(values)-1]
	}

	out := db.SelfServiceSessionQuery{
		From:   get("from"),
		To:     get("to"),
		Sort:   get("sort"),
		Order:  get("order"),
		Limit:  meSessionsDefaultLimit,
		Offset: 0,
	}
	if out.Sort == "" {
		out.Sort = "lastSeen"
	}
	if out.Order == "" {
		out.Order = "desc"
	}

	// RFC3339 with an explicit offset, the shape z.string().datetime({offset:
	// true}) accepts upstream: a bare date or a zone-less stamp is a 400, not a
	// silently local-time read. Normalize to UTC second-precision Z-form so
	// stored RFC3339 timestamps compare lexicographically on SQLite and PostgreSQL.
	for _, bound := range []struct {
		name string
		dst  *string
	}{{"from", &out.From}, {"to", &out.To}} {
		if *bound.dst == "" {
			continue
		}
		ts, err := time.Parse(time.RFC3339, *bound.dst)
		if err != nil {
			return out, bound.name + " must be an RFC3339 timestamp with an offset"
		}
		*bound.dst = ts.UTC().Format(time.RFC3339)
	}
	if out.From != "" && out.To != "" && out.From > out.To {
		return out, "from must not be after to"
	}

	switch out.Sort {
	case "lastSeen", "firstSeen", "requests", "tokens", "cost":
	default:
		return out, "sort must be one of lastSeen|firstSeen|requests|tokens|cost"
	}
	switch out.Order {
	case "asc", "desc":
	default:
		return out, "order must be asc or desc"
	}

	if raw := get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			return out, "limit must be an integer between 1 and 100"
		}
		out.Limit = limit
	}
	if raw := get("offset"); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil || offset < 0 {
			return out, "offset must be a non-negative integer"
		}
		out.Offset = offset
	}
	return out, ""
}

// HandleMeSessions answers GET /v1/me/sessions: one page of the authenticated
// key's (provider, model, endpoint) groups, newest first by default.
func (h *ChatHandler) HandleMeSessions(w http.ResponseWriter, r *http.Request) {
	key := meAuthKey(r)
	if key == nil {
		handlerutil.WriteJSONError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	if h == nil || h.Repo == nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	query, msg := parseMeSessionsQuery(r.URL.Query())
	if msg != "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, msg)
		return
	}

	sessions, total, err := h.Repo.GetApiKeySessions(r.Context(), key.ID, key.Key, query)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "Failed to list sessions")
		return
	}
	handlerutil.WriteJSON(w, http.StatusOK, meSessionsResponse{
		Sessions: sessions,
		Total:    total,
		Limit:    query.Limit,
		Offset:   query.Offset,
	})
}
