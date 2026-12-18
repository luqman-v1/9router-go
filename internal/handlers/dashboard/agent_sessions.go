package dashboard

import (
	"net/http"
	"strconv"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// Agent-session usage listing (issue #2710, OmniRoute
// src/app/api/agent-sessions/route.ts): the read side of the per-agent-session
// aggregate. The rows are written by the usage bundle's transaction; this file
// only lists them.

// HandleGetAgentSessions handles GET /api/agent-sessions: one page of the
// aggregate with the total, so the dashboard can page a drill-down list.
// Filters: clientKey. Sorts: lastSeen|firstSeen|requests|tokens|cost.
func (h *DashboardHandler) HandleGetAgentSessions(w http.ResponseWriter, r *http.Request) {
	filter := db.AgentSessionFilter{
		ClientKey: r.URL.Query().Get("clientKey"),
		Sort:      r.URL.Query().Get("sort"),
		Order:     r.URL.Query().Get("order"),
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			filter.Limit = n
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			filter.Offset = n
		}
	}

	rows, total, err := h.Repo.ListAgentSessions(r.Context(), filter)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sessions := make([]agentSessionEntry, 0, len(rows))
	for _, row := range rows {
		sessions = append(sessions, agentSessionEntry{
			ID:              row.ID,
			ClientKey:       row.ClientKey,
			ClientSessionID: row.ClientSessionID,
			FirstSeenAt:     row.FirstSeenAt,
			LastSeenAt:      row.LastSeenAt,
			RequestCount:    row.RequestCount,
			ErrorCount:      row.ErrorCount,
			Tokens: agentSessionTokensEntry{
				Input:         row.TokensInput,
				Output:        row.TokensOutput,
				CacheRead:     row.TokensCacheRead,
				CacheCreation: row.TokensCacheCre,
				Reasoning:     row.TokensReasoning,
			},
			Cost:         row.Cost,
			LastProvider: row.LastProvider,
			LastModel:    row.LastModel,
			LastConnID:   row.LastConnID,
		})
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"data": sessions, "total": total})
}

// agentSessionEntry is one element of the { data: [...], total: n } response.
// Token buckets keep the write side's meaning: input includes cache reads and
// writes, output includes reasoning.
type agentSessionEntry struct {
	ID              string                  `json:"id"`
	ClientKey       string                  `json:"clientKey"`
	ClientSessionID *string                 `json:"clientSessionId"`
	FirstSeenAt     string                  `json:"firstSeenAt"`
	LastSeenAt      string                  `json:"lastSeenAt"`
	RequestCount    int64                   `json:"requestCount"`
	ErrorCount      int64                   `json:"errorCount"`
	Tokens          agentSessionTokensEntry `json:"tokens"`
	Cost            float64                 `json:"cost"`
	LastProvider    *string                 `json:"lastProvider"`
	LastModel       *string                 `json:"lastModel"`
	LastConnID      *string                 `json:"lastConnectionId"`
}

type agentSessionTokensEntry struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreation int64 `json:"cacheCreation"`
	Reasoning     int64 `json:"reasoning"`
}
