package chat

import (
	json "encoding/json/v2"
	"slices"
	"strings"

	"9router/proxy/internal/codexplan"
	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

func codexPlanRank(tiers []string, plan string) int {
	plan = strings.ToLower(strings.TrimSpace(plan))
	if plan == "" {
		return len(tiers)
	}
	if i := slices.Index(tiers, plan); i >= 0 {
		return i
	}
	return len(tiers)
}

func codexPlanOrderTiers(settings *db.SettingsData) []string {
	if settings == nil {
		return nil
	}
	out := make([]string, 0, len(settings.CodexPlanOrderTiers))
	for _, t := range settings.CodexPlanOrderTiers {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || slices.Contains(out, t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func (h *ChatHandler) rankCodexCandidatesByPlan(provider string, conns []*models.ProviderConnection, settings *db.SettingsData) ([]*models.ProviderConnection, bool) {
	if settings == nil || !settings.CodexPlanOrderEnabled || provider != "codex" {
		return conns, false
	}
	tiers := codexPlanOrderTiers(settings)
	if len(conns) < 2 || len(tiers) == 0 {
		return conns, false
	}
	// Ranks and priorities are resolved once per candidate and carried through
	// the sort, so the comparator never re-decodes a token or re-reads a row.
	type ranked struct {
		conn     *models.ProviderConnection
		rank     int
		priority int
	}
	order := make([]ranked, len(conns))
	for i, c := range conns {
		r := len(tiers)
		if c != nil {
			r = codexPlanRank(tiers, codexPlanOrderTier(c))
		}
		order[i] = ranked{conn: c, rank: r, priority: codexPlanPriority(c)}
	}
	slices.SortStableFunc(order, func(a, b ranked) int {
		if a.rank != b.rank {
			return a.rank - b.rank
		}
		return a.priority - b.priority
	})
	out := make([]*models.ProviderConnection, len(order))
	for i := range order {
		out[i] = order[i].conn
	}
	return out, true
}

func codexPlanOrderTier(conn *models.ProviderConnection) string {
	data := connDataForRanking(conn)
	if data == nil {
		return ""
	}
	credential := data.APIKey
	if credential == "" {
		credential = data.AccessToken
	}
	claim := codexplan.Type(credential, data.ProviderSpecificData)
	if claim == "" {
		return claim
	}
	if id := codexplan.AccountID(credential, data.ProviderSpecificData); id != "" && storedAccountID(data) != "" && id != storedAccountID(data) {
		return ""
	}
	return claim
}

func connDataForRanking(conn *models.ProviderConnection) *ConnectionData {
	if conn == nil || conn.Data == "" {
		return nil
	}
	var data ConnectionData
	if err := json.Unmarshal([]byte(conn.Data), &data); err != nil {
		return nil
	}
	return &data
}

func storedAccountID(data *ConnectionData) string {
	if data == nil {
		return ""
	}
	if id, ok := data.ProviderSpecificData["chatgptAccountId"].(string); ok {
		return strings.TrimSpace(id)
	}
	return ""
}

func codexPlanPriority(conn *models.ProviderConnection) int {
	if conn == nil || conn.Priority == nil {
		return 999999
	}
	return *conn.Priority
}
