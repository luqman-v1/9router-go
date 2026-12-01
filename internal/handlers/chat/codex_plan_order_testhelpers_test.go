package chat

import (
	"context"
	"database/sql"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
)

// planOrderToken builds the smallest JWT the resolver accepts: a header, a
// payload carrying the namespaced auth block, and a signature nobody checks.
func planOrderToken(plan, accountID string) string {
	auth := "{}"
	if plan != "" || accountID != "" {
		fields := make([]string, 0, 2)
		if plan != "" {
			fields = append(fields, fmt.Sprintf(`"chatgpt_plan_type":%q`, plan))
		}
		if accountID != "" {
			fields = append(fields, fmt.Sprintf(`"chatgpt_account_id":%q`, accountID))
		}
		auth = "{" + strings.Join(fields, ",") + "}"
	}
	payload := `{"https://api.openai.com/auth":` + auth + `}`
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

// seedPlanOrderConn inserts one Codex row with an explicit priority and data
// blob, so a test controls the tier (token claim and/or stored value) and the
// manual order the ranking must keep inside a tier.
func seedPlanOrderConn(t *testing.T, database *sql.DB, id string, priority int, data string) {
	t.Helper()
	if _, err := database.Exec(`INSERT INTO providerConnections
		(id, provider, authType, name, priority, isActive, data, createdAt, updatedAt)
		VALUES (?, 'codex', 'oauth', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		id, id, priority, data); err != nil {
		t.Fatalf("seed codex connection %s: %v", id, err)
	}
}

// planOrderData is the connection data blob for a Codex row: a base URL
// pointing at the fake upstream, the row's own credential, plus whatever
// providerSpecificData the case needs.
func planOrderData(upstreamURL string, psd map[string]any, apiKey string) string {
	data := map[string]any{"apiKey": apiKey, "baseUrl": upstreamURL + "/responses"}
	if psd != nil {
		data["providerSpecificData"] = psd
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		panic("planOrderData: " + err.Error())
	}
	return string(encoded)
}

// planOrderUpstream answers a Codex turn with the smallest stream a client
// accepts, and records the bearer token of every request so a test can read
// which account the gateway actually dialled.
func planOrderUpstream(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokens = append(tokens, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n" +
				"data: [DONE]\n\n",
		))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), tokens...)
	}
}

// planOrderEnv is the shared fixture: a real handler over a temp database, with
// the seeded rows cleared so only the test's own Codex connections exist.
func planOrderEnv(t *testing.T) (*ChatHandler, *db.Repo, *sql.DB) {
	t.Helper()
	ClearCodexQuotaCache()
	t.Cleanup(ClearCodexQuotaCache)

	database, cleanup := setupChatTestDB(t)
	t.Cleanup(cleanup)
	clearSeededConns(t, database)

	repo := db.NewRepo(database)
	return NewChatHandler(repo), repo, database
}

// planOrderBody is a request body the Codex path accepts unchanged.
var planOrderBody = []byte(`{"model":"gpt-6-astra","input":[{"role":"user","content":"hi"}]}`)

// setCodexPlanOrder writes the two settings keys through the same store the
// settings API uses, so a test cannot pass by setting a field the router never
// reads.
func setCodexPlanOrder(t *testing.T, repo *db.Repo, enabled bool, tiers ...string) {
	t.Helper()
	if err := repo.UpdateSettingsRaw(map[string]any{
		"codexPlanOrderEnabled": enabled,
		"codexPlanOrderTiers":   tiers,
	}); err != nil {
		t.Fatalf("write codex plan order settings: %v", err)
	}
}

// dialedIDs maps the bearer tokens the upstream saw back to connection ids.
func dialedIDs(tokens []string, byToken map[string]string) []string {
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		raw := strings.TrimPrefix(tok, "Bearer ")
		if id, ok := byToken[raw]; ok {
			out = append(out, id)
		}
	}
	return out
}

// ctxWithSession is a request context carrying a session id, which is what the
// affinity path reads.
func ctxWithSession(session string) context.Context {
	return handlerutil.WithSessionID(context.Background(), session)
}
