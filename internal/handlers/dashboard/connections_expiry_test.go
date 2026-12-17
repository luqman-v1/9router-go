package dashboard

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// putConnectionExpiry PUTs a partial update body against /api/connections/{id}.
func putConnectionExpiry(t *testing.T, router http.Handler, id string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/connections/"+id, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// getExpirations GETs the expiration-health summary.
func getExpirations(t *testing.T, router http.Handler) (rows []map[string]any, summary map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/connections/expiration", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/connections/expiration = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Rows    []map[string]any `json:"rows"`
		Summary map[string]any   `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	return body.Rows, body.Summary
}

// seedExpiryConnections creates one connection per status, using the repo the
// way the rotation code does.
func seedExpiryConnections(t *testing.T, repo *db.Repo) {
	t.Helper()
	ctx := context.Background()
	seed := func(id, provider, name string) {
		if err := repo.CreateProviderConnectionFull(ctx, id, provider, "oauth", name, nil, `{}`); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	seed("c-expired", "claude", "Claude Pro")
	seed("c-soon", "codex", "Codex Seat")
	seed("c-active", "gemini-cli", "Gemini CLI")
	seed("c-unknown", "kimi", "Kimi")

	past := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	soon := time.Now().UTC().Add(3 * 24 * time.Hour).Format(time.RFC3339)
	far := time.Now().UTC().Add(40 * 24 * time.Hour).Format(time.RFC3339)
	oauthToken := db.ExpiryTypeOAuthToken
	subscription := db.ExpiryTypeSubscription
	apiCredits := db.ExpiryTypeAPICredits
	note := "Membership expired, needs re-auth on dashboard"
	activeAlertDays := 30
	if err := repo.UpdateConnectionExpiry(ctx, "c-expired", db.ConnectionExpiryUpdate{
		ExpiryType: &oauthToken, ExpiresAt: &past, Note: &note,
	}); err != nil {
		t.Fatalf("seed expired: %v", err)
	}
	if err := repo.UpdateConnectionExpiry(ctx, "c-soon", db.ConnectionExpiryUpdate{
		ExpiryType: &subscription, ExpiresAt: &soon,
	}); err != nil {
		t.Fatalf("seed soon: %v", err)
	}
	if err := repo.UpdateConnectionExpiry(ctx, "c-active", db.ConnectionExpiryUpdate{
		ExpiryType: &apiCredits, ExpiresAt: &far, AlertDays: &activeAlertDays,
	}); err != nil {
		t.Fatalf("seed active: %v", err)
	}
}

func requireLoginOff(t *testing.T, repo *db.Repo) {
	t.Helper()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
}

// TestHandleGetConnectionExpirationsSummary pins GET /api/connections/expiration
// (issue #2679): one row per connection in OmniRoute's shape, sorted expired
// first, with counts and the soonest future expiry for the header badge.
func TestHandleGetConnectionExpirationsSummary(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	requireLoginOff(t, repo)
	router := setupTestRouter(repo)
	seedExpiryConnections(t, repo)

	rows, summary := getExpirations(t, router)
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4: %v", len(rows), rows)
	}
	// Sorted expired first, then expiring_soon, active, unknown.
	wantOrder := []string{"c-expired", "c-soon", "c-active", "c-unknown"}
	for i, want := range wantOrder {
		if got, _ := rows[i]["connectionId"].(string); got != want {
			t.Fatalf("rows[%d].connectionId = %q, want %q (full order: %v)", i, got, want, rows)
		}
	}
	row := rows[0]
	for _, key := range []string{"connectionId", "provider", "connectionName", "expiresAt", "expiryType", "alertDays", "lastChecked", "status", "note"} {
		if _, ok := row[key]; !ok {
			t.Errorf("row missing key %q: %v", key, row)
		}
	}
	if row["connectionName"] != "Claude Pro" {
		t.Errorf("connectionName = %v, want Claude Pro", row["connectionName"])
	}
	if row["status"] != db.ExpiryStatusExpired {
		t.Errorf("expired row status = %v, want expired", row["status"])
	}
	if row["expiryType"] != db.ExpiryTypeOAuthToken {
		t.Errorf("expired row expiryType = %v, want oauth_token", row["expiryType"])
	}
	if row["note"] != "Membership expired, needs re-auth on dashboard" {
		t.Errorf("expired row note = %v, want the seeded note", row["note"])
	}
	if rows[1]["status"] != db.ExpiryStatusExpiringSoon {
		t.Errorf("soon row status = %v, want expiring_soon (default alertDays 7)", rows[1]["status"])
	}
	if got, _ := rows[1]["alertDays"].(float64); got != 7 {
		t.Errorf("soon row alertDays = %v, want the 7 default", rows[1]["alertDays"])
	}
	if rows[2]["status"] != db.ExpiryStatusActive {
		t.Errorf("active row status = %v, want active", rows[2]["status"])
	}
	if rows[3]["status"] != db.ExpiryStatusUnknown {
		t.Errorf("unknown row status = %v, want unknown", rows[3]["status"])
	}
	if rows[3]["expiresAt"] != nil {
		t.Errorf("unknown row expiresAt = %v, want null (never fake a date)", rows[3]["expiresAt"])
	}

	for key, want := range map[string]float64{"total": 4, "active": 1, "expiringSoon": 1, "expired": 1, "unknown": 1} {
		if got, _ := summary[key].(float64); got != want {
			t.Errorf("summary[%s] = %v, want %v", key, summary[key], want)
		}
	}
	next, _ := summary["nextExpiration"].(map[string]any)
	if next == nil {
		t.Fatalf("summary.nextExpiration missing: %v", summary)
	}
	if next["connectionId"] != "c-soon" {
		t.Errorf("nextExpiration.connectionId = %v, want c-soon (soonest future expiry)", next["connectionId"])
	}
}

// TestHandleUpdateConnectionExpiryFields pins the write side: expiryType,
// expiresAt, alertDays and note ride PUT /api/connections/{id}, an omitted
// field is untouched, an empty note is a deliberate clear, and every refused
// body names its field.
func TestHandleUpdateConnectionExpiryFields(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	requireLoginOff(t, repo)
	router := setupTestRouter(repo)
	if err := repo.CreateProviderConnectionFull(context.Background(), "c-put", "claude", "oauth", "Claude Pro", nil, `{}`); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	future := time.Now().UTC().Add(40 * 24 * time.Hour).Format(time.RFC3339)
	rec := putConnectionExpiry(t, router, "c-put", map[string]any{
		"expiryType": "subscription",
		"expiresAt":  future,
		"alertDays":  30,
		"note":       "team seat",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT expiry fields = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// The list endpoint echoes the registry fields (the round-trip proof).
	req := httptest.NewRequest(http.MethodGet, "/api/connections", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var listed []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	var row map[string]any
	for _, r := range listed {
		if r["id"] == "c-put" {
			row = r
		}
	}
	if row == nil {
		t.Fatalf("connection missing from the list: %v", listed)
	}
	if row["expiryType"] != "subscription" {
		t.Errorf("listed expiryType = %v, want subscription", row["expiryType"])
	}
	if row["alertDays"] != float64(30) {
		t.Errorf("listed alertDays = %v, want 30", row["alertDays"])
	}
	if row["note"] != "team seat" {
		t.Errorf("listed note = %v, want team seat", row["note"])
	}
	if row["expiresAt"] != future {
		t.Errorf("listed expiresAt = %v, want %q", row["expiresAt"], future)
	}
	if row["expiryStatus"] != db.ExpiryStatusActive {
		t.Errorf("listed expiryStatus = %v, want active", row["expiryStatus"])
	}

	// An omitted field is left alone.
	rec = putConnectionExpiry(t, router, "c-put", map[string]any{"name": "Renamed"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT rename = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable requireLogin: %v", err)
	}
	rows, _ := getExpirations(t, router)
	if len(rows) != 1 || rows[0]["note"] != "team seat" || rows[0]["expiryType"] != "subscription" {
		t.Fatalf("rename must not touch the registry fields, got %v", rows)
	}

	// An empty note is a deliberate clear.
	rec = putConnectionExpiry(t, router, "c-put", map[string]any{"note": ""})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT empty note = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rows, _ = getExpirations(t, router)
	if rows[0]["note"] != nil {
		t.Fatalf("empty note must clear the stored one, got %v", rows[0]["note"])
	}

	// A status-only body with a registry field still takes the full path.
	rec = putConnectionExpiry(t, router, "c-put", map[string]any{"isActive": true, "note": "after re-enable"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT isActive+note = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rows, _ = getExpirations(t, router)
	if rows[0]["note"] != "after re-enable" {
		t.Fatalf("isActive+note body lost the note, got %v", rows[0]["note"])
	}
}

func TestHandleUpdateConnectionExpiryRefusals(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	requireLoginOff(t, repo)
	router := setupTestRouter(repo)
	if err := repo.CreateProviderConnectionFull(context.Background(), "c-bad", "claude", "oauth", "Claude Pro", nil, `{}`); err != nil {
		t.Fatalf("create connection: %v", err)
	}

	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"unknown expiry type", map[string]any{"expiryType": "gold"}, "expiryType"},
		{"wrong-case expiry type", map[string]any{"expiryType": "OAUTH_TOKEN"}, "expiryType"},
		{"unparseable expiresAt", map[string]any{"expiresAt": "next tuesday"}, "expiresAt"},
		{"negative alertDays", map[string]any{"alertDays": -1}, "alertDays"},
		{"alertDays past a year", map[string]any{"alertDays": 366}, "alertDays"},
		{"oversized note", map[string]any{"note": strings.Repeat("a", maxConnectionNoteLen+1)}, "note"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := putConnectionExpiry(t, router, "c-bad", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("body %q must name the refused field %q", rec.Body.String(), tc.want)
			}
		})
	}

	rec := putConnectionExpiry(t, router, "no-such-conn", map[string]any{"note": "x"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id = %d, want 404", rec.Code)
	}
}

// TestProbeStampsExpiryLastChecked pins the probe path's contribution: every
// verification run stamps lastChecked, so the summary shows how stale each
// row's health reading is.
func TestProbeStampsExpiryLastChecked(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	h := NewDashboardHandler(repo)
	ctx := context.Background()
	if err := repo.CreateProviderConnectionFull(ctx, "c-probe", "claude", "apikey", "Claude", nil, `{}`); err != nil {
		t.Fatalf("create connection: %v", err)
	}
	conn, err := repo.GetProviderConnectionByID("c-probe")
	if err != nil || conn == nil {
		t.Fatalf("get connection: %v", err)
	}
	if conn.LastChecked != nil {
		t.Fatalf("fresh connection carries lastChecked %q before any probe", *conn.LastChecked)
	}

	h.persistProbeResult(ctx, conn, map[string]any{}, probeOutcome{valid: true})

	conn, err = repo.GetProviderConnectionByID("c-probe")
	if err != nil || conn == nil {
		t.Fatalf("get connection after probe: %v", err)
	}
	if conn.LastChecked == nil || *conn.LastChecked == "" {
		t.Fatalf("probe did not stamp lastChecked")
	}
	if _, err := time.Parse(time.RFC3339, *conn.LastChecked); err != nil {
		t.Fatalf("stamped lastChecked %q is not RFC3339: %v", *conn.LastChecked, err)
	}
}
