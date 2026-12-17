package dashboard

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/db"
)

// setupTeamsRouter builds a repo over the full runtime schema and the real
// route table, so every case below exercises the registered endpoints and
// their status codes exactly as a request lands.
func setupTeamsRouter(t *testing.T) (http.Handler, *db.Repo) {
	t.Helper()
	database, err := db.OpenDatabase(filepath.Join(t.TempDir(), "teams-handler.sqlite"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.EnsureCoreSchema(database); err != nil {
		t.Fatalf("ensure core schema: %v", err)
	}
	repo := db.NewRepo(database)
	return setupTestRouter(repo), repo
}

func doTeamsJSON(t *testing.T, router http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal %s %s: %v: %s", method, path, err, rec.Body.String())
		}
	}
	return rec.Code, out
}

func createTeam(t *testing.T, router http.Handler, body string) (int, map[string]any) {
	t.Helper()
	return doTeamsJSON(t, router, http.MethodPost, "/api/teams", body)
}

func seedHandlerKey(t *testing.T, router http.Handler) string {
	t.Helper()
	code, out := doTeamsJSON(t, router, http.MethodPost, "/api/keys", `{"name":"Handler Key"}`)
	if code != http.StatusOK {
		t.Fatalf("create key: status %d: %v", code, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("create key returned no id: %v", out)
	}
	return id
}

func TestTeamsCreateListAndDuplicates(t *testing.T) {
	router, _ := setupTeamsRouter(t)

	code, out := createTeam(t, router, `{"name":"eng","description":"platform","maxBudgetUsd":30,"budgetDuration":"30d"}`)
	if code != http.StatusCreated {
		t.Fatalf("create: status %d: %v", code, out)
	}
	team := out["team"].(map[string]any)
	if team["status"] != "active" || team["maxBudgetUsd"] != float64(30) || team["budgetDuration"] != "30d" {
		t.Fatalf("created shape: %v", team)
	}
	if team["budgetResetAt"] == nil || team["archivedAt"] != nil {
		t.Fatalf("budget stamps: %v", team)
	}

	// Duplicate name is a 409, case-insensitively.
	if code, _ = createTeam(t, router, `{"name":"eng"}`); code != http.StatusConflict {
		t.Fatalf("duplicate: status %d", code)
	}
	if code, _ = createTeam(t, router, `{"name":"ENG"}`); code != http.StatusConflict {
		t.Fatalf("case-insensitive duplicate: status %d", code)
	}

	// Validation failures are 400.
	if code, _ = createTeam(t, router, `{"name":""}`); code != http.StatusBadRequest {
		t.Fatalf("empty name: status %d", code)
	}
	if code, _ = createTeam(t, router, `{"name":"x","maxBudgetUsd":5}`); code != http.StatusBadRequest {
		t.Fatalf("one-sided budget: status %d", code)
	}

	// The list excludes nothing yet; archived filtering is covered in the
	// archive test.
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/teams", "")
	if code != http.StatusOK {
		t.Fatalf("list: status %d", code)
	}
	teams := out["teams"].([]any)
	if len(teams) != 1 {
		t.Fatalf("list: %v", out)
	}

	// keyOptions ride the same read when asked for.
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/teams?includeKeyOptions=true", "")
	if code != http.StatusOK {
		t.Fatalf("list with options: status %d", code)
	}
	if _, ok := out["keyOptions"]; !ok {
		t.Fatalf("keyOptions missing: %v", out)
	}
}

func TestTeamsUpdateBudgetPresenceRules(t *testing.T) {
	router, _ := setupTeamsRouter(t)
	_, out := createTeam(t, router, `{"name":"u"}`)
	team := out["team"].(map[string]any)
	id := team["id"].(string)

	// Enable: both fields present.
	code, out := doTeamsJSON(t, router, http.MethodPatch, "/api/teams/"+id,
		`{"maxBudgetUsd":10,"budgetDuration":"1d"}`)
	if code != http.StatusOK {
		t.Fatalf("enable: status %d: %v", code, out)
	}
	updated := out["team"].(map[string]any)
	reset := updated["budgetResetAt"].(string)

	// Edit amount only: reset must not restart.
	time.Sleep(2 * time.Millisecond)
	code, out = doTeamsJSON(t, router, http.MethodPatch, "/api/teams/"+id, `{"maxBudgetUsd":12}`)
	if code != http.StatusOK {
		t.Fatalf("edit: status %d: %v", code, out)
	}
	updated = out["team"].(map[string]any)
	if updated["maxBudgetUsd"] != float64(12) || updated["budgetResetAt"].(string) != reset {
		t.Fatalf("edit must keep the reset: %v", updated)
	}

	// Absent fields leave the budget untouched.
	code, out = doTeamsJSON(t, router, http.MethodPatch, "/api/teams/"+id, `{"description":"ops"}`)
	if code != http.StatusOK {
		t.Fatalf("rename: status %d", code)
	}
	updated = out["team"].(map[string]any)
	if updated["maxBudgetUsd"] != float64(12) {
		t.Fatalf("absent budget fields must be untouched: %v", updated)
	}

	// Explicit nulls clear the whole budget.
	code, out = doTeamsJSON(t, router, http.MethodPatch, "/api/teams/"+id,
		`{"maxBudgetUsd":null,"budgetDuration":null}`)
	if code != http.StatusOK {
		t.Fatalf("clear: status %d: %v", code, out)
	}
	updated = out["team"].(map[string]any)
	if updated["maxBudgetUsd"] != nil || updated["budgetDuration"] != nil || updated["budgetResetAt"] != nil {
		t.Fatalf("clear must empty all three: %v", updated)
	}

	// 404 on an unknown team.
	if code, _ = doTeamsJSON(t, router, http.MethodPatch, "/api/teams/nope", `{"name":"x"}`); code != http.StatusNotFound {
		t.Fatalf("unknown team: status %d", code)
	}
}

func TestTeamsMembersAndArchive(t *testing.T) {
	router, repo := setupTeamsRouter(t)
	_, out := createTeam(t, router, `{"name":"m"}`)
	team := out["team"].(map[string]any)
	id := team["id"].(string)
	_, out = createTeam(t, router, `{"name":"m2"}`)
	team2 := out["team"].(map[string]any)
	id2 := team2["id"].(string)
	keyID := seedHandlerKey(t, router)

	// Assign.
	code, out := doTeamsJSON(t, router, http.MethodPut, "/api/teams/"+id+"/members", `{"apiKeyId":"`+keyID+`"}`)
	if code != http.StatusOK {
		t.Fatalf("assign: status %d: %v", code, out)
	}
	assignment := out["assignment"].(map[string]any)
	if assignment["apiKeyId"] != keyID || assignment["teamId"] != id || assignment["validTo"] != nil {
		t.Fatalf("assignment shape: %v", assignment)
	}

	// Members read back with the key's name.
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/teams/"+id+"/members", "")
	if code != http.StatusOK {
		t.Fatalf("members: status %d", code)
	}
	members := out["members"].([]any)
	if len(members) != 1 {
		t.Fatalf("members: %v", out)
	}
	member := members[0].(map[string]any)
	if member["apiKeyName"] != "Handler Key" || member["assignedAt"] != assignment["validFrom"] {
		t.Fatalf("member shape: %v", member)
	}

	// Stale expectation is a retryable 409.
	code, _ = doTeamsJSON(t, router, http.MethodPut, "/api/teams/"+id+"/members",
		`{"apiKeyId":"`+keyID+`","expectedTeamId":"`+id2+`"}`)
	if code != http.StatusConflict {
		t.Fatalf("stale expectation: status %d", code)
	}

	// Unknown team / key are 404.
	if code, _ = doTeamsJSON(t, router, http.MethodPut, "/api/teams/nope/members", `{"apiKeyId":"`+keyID+`"}`); code != http.StatusNotFound {
		t.Fatalf("unknown team assign: status %d", code)
	}
	if code, _ = doTeamsJSON(t, router, http.MethodPut, "/api/teams/"+id+"/members", `{"apiKeyId":"nope"}`); code != http.StatusNotFound {
		t.Fatalf("unknown key assign: status %d", code)
	}

	// Unassign via DELETE, then a second unassign is 404.
	if code, _ = doTeamsJSON(t, router, http.MethodDelete, "/api/teams/"+id+"/members?apiKeyId="+keyID, ""); code != http.StatusOK {
		t.Fatalf("unassign: status %d", code)
	}
	if code, _ = doTeamsJSON(t, router, http.MethodDelete, "/api/teams/"+id+"/members?apiKeyId="+keyID, ""); code != http.StatusNotFound {
		t.Fatalf("double unassign: status %d", code)
	}

	// Billing history: the assign→unassign cycle is one closed row.
	history, err := repo.ListApiKeyBillingHistory(keyID)
	if err != nil || len(history) != 1 {
		t.Fatalf("history: %d rows, %v", len(history), err)
	}
	if history[0].ValidTo == nil {
		t.Fatalf("unassigned binding must be closed: %+v", history[0])
	}
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/keys/"+keyID+"/billing-history", "")
	if code != http.StatusOK {
		t.Fatalf("billing-history read: status %d", code)
	}
	rows := out["history"].([]any)
	if len(rows) != 1 {
		t.Fatalf("billing history: %v", out)
	}

	// Archive: team vanishes from the default list, stops accepting keys.
	time.Sleep(2 * time.Millisecond)
	if code, _ = doTeamsJSON(t, router, http.MethodPut, "/api/teams/"+id+"/members", `{"apiKeyId":"`+keyID+`"}`); code != http.StatusOK {
		t.Fatalf("re-assign: status %d", code)
	}
	code, out = doTeamsJSON(t, router, http.MethodDelete, "/api/teams/"+id, "")
	if code != http.StatusOK {
		t.Fatalf("archive: status %d: %v", code, out)
	}
	archived := out["team"].(map[string]any)
	if archived["status"] != "archived" || archived["archivedAt"] == nil {
		t.Fatalf("archived shape: %v", archived)
	}
	// The re-assign + archive cycle is the second history row.
	history, err = repo.ListApiKeyBillingHistory(keyID)
	if err != nil || len(history) != 2 || history[1].ValidTo == nil {
		t.Fatalf("history after archive: %d rows, %v", len(history), err)
	}
	if code, _ = doTeamsJSON(t, router, http.MethodGet, "/api/teams", ""); code != http.StatusOK {
		t.Fatalf("list: status %d", code)
	}
	// Archived team's binding closed: no members, key unassigned.
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/teams/"+id+"/members", "")
	if code != http.StatusOK || len(out["members"].([]any)) != 0 {
		t.Fatalf("archived members: %d %v", code, out)
	}
	if code, _ = doTeamsJSON(t, router, http.MethodPut, "/api/teams/"+id+"/members", `{"apiKeyId":"`+keyID+`"}`); code != http.StatusConflict {
		t.Fatalf("assign to archived: status %d", code)
	}
	// GET includeArchived=true still shows it.
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/teams?includeArchived=true", "")
	if code != http.StatusOK || len(out["teams"].([]any)) != 2 {
		t.Fatalf("includeArchived: %d %v", code, out)
	}
}

func TestTeamsBudgetRead(t *testing.T) {
	router, repo := setupTeamsRouter(t)
	_, out := createTeam(t, router, `{"name":"b","maxBudgetUsd":10,"budgetDuration":"30d"}`)
	team := out["team"].(map[string]any)
	id := team["id"].(string)
	keyID := seedHandlerKey(t, router)

	// No members and no spend yet: armed, ok, zero.
	code, out := doTeamsJSON(t, router, http.MethodGet, "/api/teams/"+id+"/budget", "")
	if code != http.StatusOK {
		t.Fatalf("budget read: status %d: %v", code, out)
	}
	if out["armed"] != true || out["status"] != "ok" || out["spentMicros"] != float64(0) {
		t.Fatalf("fresh budget: %v", out)
	}
	if out["windowStart"] == "" || out["resetAt"] == "" {
		t.Fatalf("window bounds: %v", out)
	}

	// Seed ledger spend through the repo's own key id: attribute via a
	// binding, then read. The raw key string must match what the ledger
	// carries, so look the key up.
	key, err := repo.GetApiKeyByID(keyID)
	if err != nil || key == nil {
		t.Fatalf("read key: %v", err)
	}
	if _, err := repo.AssignApiKeyBillingTeam(keyID, id, nil); err != nil {
		t.Fatalf("assign: %v", err)
	}
	// The ledger row must land inside the binding: joining a team does not
	// retroactively bill it, so a row stamped before the assignment start
	// counts for nobody. Stamp it just after the binding opened.
	now := time.Now().UTC()
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, apiKey, clientKey, promptTokens, completionTokens, cost, status)
		 VALUES (?, ?, '', 0, 0, 2.5, 'success')`,
		now.Add(2*time.Second).Format(time.RFC3339), key.Key,
	); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/teams/"+id+"/budget", "")
	if code != http.StatusOK {
		t.Fatalf("budget read: status %d: %v", code, out)
	}
	// 2.5 USD = 2_500_000 micros; limit 10 USD = 10_000_000.
	if out["spentMicros"] != float64(2_500_000) || out["remainingMicros"] != float64(7_500_000) {
		t.Fatalf("spend math: %v", out)
	}
	if out["limitMicros"] != float64(10_000_000) || out["exceeded"] != false {
		t.Fatalf("limits: %v", out)
	}

	// Unarmed team: ok with zero axes.
	_, out = createTeam(t, router, `{"name":"plain"}`)
	plain := out["team"].(map[string]any)
	code, out = doTeamsJSON(t, router, http.MethodGet, "/api/teams/"+plain["id"].(string)+"/budget", "")
	if code != http.StatusOK || out["armed"] != false || out["status"] != "ok" {
		t.Fatalf("unarmed read: %d %v", code, out)
	}

	// 404 unknown team.
	if code, _ = doTeamsJSON(t, router, http.MethodGet, "/api/teams/nope/budget", ""); code != http.StatusNotFound {
		t.Fatalf("unknown budget: status %d", code)
	}
}
