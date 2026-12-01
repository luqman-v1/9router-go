package chat

import (
	json "encoding/json/v2"
	"slices"
	"strings"

	"9router/proxy/internal/codexplan"
	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// Codex plan order is an operator opt-in: when it is on, the Codex candidate
// list is ranked by the configured tier order and the rotation strategy is
// skipped for Codex, because round-robin/random/least-busy all reorder across
// tiers and would undo the ranking. Everything that runs before this point
// (quota filter, pins, affinity) and after it (per-model locks, cooldowns,
// allowlists) is untouched, and no other provider reaches the helper at all.
//
// Ranking is (tier rank, manual priority), stable, and never rewrites a stored
// row: priority is read, not written.

// codexPlanRank returns the position of plan in tiers, or len(tiers) when the
// plan is unknown, unlisted or workspace-mismatched. Every unranked plan shares
// the one bucket, so those connections keep their manual order behind the
// listed tiers instead of being invented a tier.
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

// codexPlanOrderTiers is the operator's tier list, normalized the way it is
// stored: lower-cased, trimmed, deduplicated, first occurrence wins.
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

// rankCodexCandidatesByPlan orders the Codex candidate list by
// (tier rank, manual priority) and reports whether it did. False means the
// caller must run the rotation strategy exactly as it does today: the setting
// is off, the provider is not Codex, or the list holds nothing to rank.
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

// codexPlanOrderTier resolves the tier plan order ranks on: the live token
// claim first, the stored chatgptPlanType second, and an empty string when the
// token belongs to a different workspace than the row was created for — the
// gateway must not borrow another seat's entitlement to place a connection.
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

// connDataForRanking decodes the connection row the ranking reads. A row whose
// data will not parse ranks as unknown rather than dropping out of the list.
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

// storedAccountID is the workspace the row was created for, in the spelling the
// OAuth importer writes (providerSpecificData.chatgptAccountId).
func storedAccountID(data *ConnectionData) string {
	if data == nil {
		return ""
	}
	if id, ok := data.ProviderSpecificData["chatgptAccountId"].(string); ok {
		return strings.TrimSpace(id)
	}
	return ""
}

// codexPlanPriority is the manual order inside a tier. Rows with no priority
// sort last, the same rule connectionSortOrder applies when it reads them.
func codexPlanPriority(conn *models.ProviderConnection) int {
	if conn == nil || conn.Priority == nil {
		return 999999
	}
	return *conn.Priority
}
