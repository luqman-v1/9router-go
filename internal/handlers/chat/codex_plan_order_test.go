package chat

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/models"
)

// Plan order is an operator opt-in, so every routing case below runs twice:
// once through the direct selection path (GetBestConnectionWithContext) and
// once through the 429 failover pass (handleAccountFallback). Those are two
// separate orderings in two files, and the point of the duplication is that a
// drift between them fails here.

// planOrderAccount is one seeded Codex seat. Token carries the live plan claim
// (empty for a claim-less row); stored is providerSpecificData.chatgptPlanType.
type planOrderAccount struct {
	id       string
	priority int
	token    string
	stored   string
}

// planOrderRoster is the shared three-seat roster. The manual priorities
// deliberately disagree with every tier order a case uses, so a ranking that
// fell back to priority alone could not satisfy the assertions.
//
// The first row also pins the workspace-mismatch rule: its token carries a
// different chatgpt_account_id than the row was created with, so it resolves
// to an unknown tier however the operator orders the list. That makes it the
// "unlisted tier stays eligible, ranked last" seat in every case.
func planOrderRoster() []planOrderAccount {
	return []planOrderAccount{
		{id: "conn-free", priority: 1, token: planOrderToken("free", "acct-mine")},
		{id: "conn-plus", priority: 2, token: planOrderToken("plus", "acct-mine")},
		{id: "conn-pro", priority: 3, token: planOrderToken("pro", "acct-other")},
	}
}

// planOrderCase is one scenario. wantFirst is the account the gateway must dial
// first; why is printed on failure so a regression names the rule it broke.
type planOrderCase struct {
	name      string
	enabled   bool
	tiers     []string
	strategy  string
	pin       string
	wantFirst string
	why       string
}

func planOrderCases() []planOrderCase {
	return []planOrderCase{
		{
			name:      "preferred tier wins over manual priority",
			enabled:   true,
			tiers:     []string{"plus", "free"},
			wantFirst: "conn-plus",
			why:       "tier rank leads, so the priority-2 Plus seat is picked before the priority-1 Free seat",
		},
		{
			name:      "equal tiers keep the manual order",
			enabled:   true,
			tiers:     []string{"plus"},
			wantFirst: "conn-plus",
			why:       "listed tier first, then the two unranked seats in manual order",
		},
		{
			name:      "unknown and unlisted tiers rank last but stay eligible",
			enabled:   true,
			tiers:     []string{"free"},
			wantFirst: "conn-free",
			why:       "the unlisted Plus and the workspace-mismatched Pro share one bucket behind Free",
		},
		{
			name:      "disabled default is a no-op",
			enabled:   false,
			tiers:     []string{"pro", "plus", "free"},
			wantFirst: "conn-free",
			why:       "with the setting off the stored manual order is untouched",
		},
		{
			name:      "empty tier list is a no-op",
			enabled:   true,
			tiers:     nil,
			wantFirst: "conn-free",
			why:       "a tier list with no entries ranks nothing, so an operator keeps today's routing",
		},
		{
			name:      "explicit pin wins over tier",
			enabled:   true,
			tiers:     []string{"plus", "free"},
			pin:       "conn-free",
			wantFirst: "conn-free",
			why:       "a pin names one account and never enters the candidate list",
		},
		{
			name:      "tier order replaces the round-robin sweep",
			enabled:   true,
			strategy:  "round-robin",
			tiers:     []string{"plus", "free"},
			wantFirst: "conn-plus",
			why:       "round-robin advances across tiers, which is exactly what the opt-in turns off for Codex",
		},
		{
			name:      "tier order replaces the random sweep",
			enabled:   true,
			strategy:  "random",
			tiers:     []string{"plus", "free"},
			wantFirst: "conn-plus",
			why:       "random reorders the whole slice, so it cannot survive the opt-in either",
		},
		{
			name:      "disabled keeps the round-robin sweep",
			enabled:   false,
			strategy:  "round-robin",
			tiers:     []string{"plus", "free"},
			wantFirst: "conn-free",
			why:       "with the setting off the strategy runs exactly as it does today",
		},
	}
}

func TestCodexPlanOrderDirectAndFailover(t *testing.T) {
	for _, tc := range planOrderCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("direct", func(t *testing.T) { planOrderAssertDirect(t, tc) })
			t.Run("failover", func(t *testing.T) { planOrderAssertFailover(t, tc) })
		})
	}
}

func planOrderAssertDirect(t *testing.T, tc planOrderCase) {
	h, repo, database := planOrderEnv(t)
	srv, _ := planOrderUpstream(t)
	seedPlanOrderAccounts(t, database, srv.URL)
	planOrderConfigure(t, repo, tc)

	conn, _, err := h.GetBestConnectionWithContext(context.Background(), "codex", tc.pin, nil, "gpt-6-astra")
	if err != nil {
		t.Fatalf("GetBestConnectionWithContext: %v", err)
	}
	if conn.ID != tc.wantFirst {
		t.Fatalf("direct pick = %s, want %s (%s)", conn.ID, tc.wantFirst, tc.why)
	}
}

func planOrderAssertFailover(t *testing.T, tc planOrderCase) {
	h, repo, database := planOrderEnv(t)
	srv, tokens := planOrderUpstream(t)
	byToken := seedPlanOrderAccounts(t, database, srv.URL)
	planOrderConfigure(t, repo, tc)

	rec := httptest.NewRecorder()
	if err := h.handleAccountFallback(context.Background(), rec, "codex", "gpt-6-astra", tc.pin, planOrderBody, false, false, "/v1/responses"); err != nil {
		t.Fatalf("handleAccountFallback: %v", err)
	}
	dialed := dialedIDs(tokens(), byToken)
	if len(dialed) == 0 {
		t.Fatalf("upstream saw no request; the failover path did not dial")
	}
	if dialed[0] != tc.wantFirst {
		t.Fatalf("failover first dial = %s, want %s (%s)", dialed[0], tc.wantFirst, tc.why)
	}
}

func planOrderConfigure(t *testing.T, repo *db.Repo, tc planOrderCase) {
	t.Helper()
	setCodexPlanOrder(t, repo, tc.enabled, tc.tiers...)
	if tc.strategy == "" {
		return
	}
	if err := repo.SetProviderStrategy("codex", db.ProviderStrategy{RotateStrategy: tc.strategy}); err != nil {
		t.Fatalf("SetProviderStrategy: %v", err)
	}
}

// TestCodexPlanOrderRanksWholeList pins the order the failover walk inherits,
// not only its head: the ranked slice is Plus, Free, then the
// workspace-mismatched Pro seat, which is neither the manual order nor the
// tier-list order alone.
func TestCodexPlanOrderRanksWholeList(t *testing.T) {
	h, repo, database := planOrderEnv(t)
	srv, _ := planOrderUpstream(t)
	seedPlanOrderAccounts(t, database, srv.URL)
	setCodexPlanOrder(t, repo, true, "plus", "free")

	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	conns, err := repo.GetProviderConnections("codex", true)
	if err != nil {
		t.Fatalf("GetProviderConnections: %v", err)
	}
	ranked, ordered := h.rankCodexCandidatesByPlan("codex", conns, settings)
	if !ordered {
		t.Fatalf("rankCodexCandidatesByPlan reported no-op with the setting on")
	}
	want := []string{"conn-plus", "conn-free", "conn-pro"}
	if len(ranked) != len(want) {
		t.Fatalf("ranked %d candidates, want %d", len(ranked), len(want))
	}
	for i, id := range want {
		if ranked[i].ID != id {
			t.Fatalf("ranked[%d] = %s, want %s (full order %v)", i, ranked[i].ID, id, planOrderIDs(ranked))
		}
	}
	// The input slice must not be reordered in place: the caller's list is the
	// DB read and other paths still hold it.
	if conns[0].ID != "conn-free" {
		t.Errorf("input slice reordered in place: %v", planOrderIDs(conns))
	}
}

// TestCodexPlanOrderOtherProviderUnchanged is the isolation half of AGENTS.md
// §3: the same three seats under a non-Codex provider keep their manual order
// with the setting on and a tier list that would reorder Codex.
func TestCodexPlanOrderOtherProviderUnchanged(t *testing.T) {
	h, repo, database := planOrderEnv(t)
	srv, _ := planOrderUpstream(t)
	seedPlanOrderAccounts(t, database, srv.URL)
	if _, err := database.Exec(`UPDATE providerConnections SET provider = 'deepseek'`); err != nil {
		t.Fatalf("re-point provider: %v", err)
	}
	setCodexPlanOrder(t, repo, true, "plus", "free")

	conn, _, err := h.GetBestConnectionWithContext(context.Background(), "deepseek", "", nil, "gpt-6-astra")
	if err != nil {
		t.Fatalf("GetBestConnectionWithContext: %v", err)
	}
	if conn.ID != "conn-free" {
		t.Fatalf("deepseek pick = %s, want conn-free (manual order)", conn.ID)
	}
}

// TestCodexPlanOrderSessionAffinityWinsOverTier is the affinity half of the
// precedence rule: a session bound to the Free seat keeps it although the
// operator's list prefers Plus, and the ranking never re-binds it.
func TestCodexPlanOrderSessionAffinityWinsOverTier(t *testing.T) {
	h, repo, database := planOrderEnv(t)
	srv, _ := planOrderUpstream(t)
	seedPlanOrderAccounts(t, database, srv.URL)
	setCodexPlanOrder(t, repo, true, "plus", "free")
	if err := repo.SetProviderStrategy("codex", db.ProviderStrategy{RotateStrategy: "round-robin"}); err != nil {
		t.Fatalf("SetProviderStrategy: %v", err)
	}

	ctx := ctxWithSession("sess-plan-order")
	h.getSessionAffinity().Bind("codex", "gpt-6-astra", "sess-plan-order", "conn-free")

	conn, _, err := h.GetBestConnectionWithContext(ctx, "codex", "", nil, "gpt-6-astra")
	if err != nil {
		t.Fatalf("pick with affinity: %v", err)
	}
	if conn.ID != "conn-free" {
		t.Fatalf("affinity pick = %s, want conn-free", conn.ID)
	}
}

// TestCodexPlanOrderStoredPriorityNotRewritten is the data-safety half: routing
// reads priority and never writes it, so a hand-set order survives ranked turns.
func TestCodexPlanOrderStoredPriorityNotRewritten(t *testing.T) {
	h, repo, database := planOrderEnv(t)
	srv, _ := planOrderUpstream(t)
	seedPlanOrderAccounts(t, database, srv.URL)
	setCodexPlanOrder(t, repo, true, "plus", "free")

	for range 3 {
		if _, _, err := h.GetBestConnectionWithContext(context.Background(), "codex", "", nil, "gpt-6-astra"); err != nil {
			t.Fatalf("ranked pick: %v", err)
		}
	}

	rows, err := database.Query(`SELECT id, priority FROM providerConnections ORDER BY id`)
	if err != nil {
		t.Fatalf("read priorities: %v", err)
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]int{}
	for rows.Next() {
		var id string
		var priority int
		if err := rows.Scan(&id, &priority); err != nil {
			t.Fatalf("scan priority: %v", err)
		}
		seen[id] = priority
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate priorities: %v", err)
	}
	want := map[string]int{"conn-free": 1, "conn-plus": 2, "conn-pro": 3}
	for id, w := range want {
		if seen[id] != w {
			t.Errorf("priority of %s = %d, want %d (routing must not rewrite stored order)", id, seen[id], w)
		}
	}
}

// TestCodexPlanOrderSettingsRoundTrip pins the settings contract the dashboard
// writes: the two keys persist through the store the API uses, read back as
// typed fields, and a caller mutating the slice cannot poison the cached row.
func TestCodexPlanOrderSettingsRoundTrip(t *testing.T) {
	_, repo, _ := planOrderEnv(t)
	setCodexPlanOrder(t, repo, true, "pro", "plus")

	settings, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if !settings.CodexPlanOrderEnabled {
		t.Errorf("CodexPlanOrderEnabled = false, want true")
	}
	if got := settings.CodexPlanOrderTiers; len(got) != 2 || got[0] != "pro" || got[1] != "plus" {
		t.Errorf("CodexPlanOrderTiers = %v, want [pro plus]", got)
	}

	settings.CodexPlanOrderTiers[0] = "free"
	again, err := repo.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings again: %v", err)
	}
	if again.CodexPlanOrderTiers[0] != "pro" {
		t.Errorf("cached tier list mutated through a caller: %v", again.CodexPlanOrderTiers)
	}
}

// seedPlanOrderAccounts writes planOrderRoster and returns the bearer-token → id
// map the dial assertions read.
func seedPlanOrderAccounts(t *testing.T, database *sql.DB, upstreamURL string) map[string]string {
	t.Helper()
	byToken := make(map[string]string, len(planOrderRoster()))
	for _, a := range planOrderRoster() {
		psd := map[string]any{"chatgptAccountId": "acct-mine"}
		if a.stored != "" {
			psd["chatgptPlanType"] = a.stored
		}
		seedPlanOrderConn(t, database, a.id, a.priority, planOrderData(upstreamURL, psd, a.token))
		byToken[a.token] = a.id
	}
	return byToken
}

// planOrderIDs is the readable form of a candidate slice for a failure message.
func planOrderIDs(conns []*models.ProviderConnection) []string {
	out := make([]string, 0, len(conns))
	for _, c := range conns {
		out = append(out, c.ID)
	}
	return out
}
