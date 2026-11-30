package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
)

// Qoder Teams (qoder-team) is a third, strictly separate deployment: it signs
// in on qoder.com.cn, talks to openapi/gateway.qoder.com.cn, and carries an
// organization identity so a Teams account never collides with the operator's
// personal qoder-cn row (AGENTS.md section 3.A).

func qoderTeamPollBody() string {
	return `{"token":"dt-team","refresh_token":"rt-team","expires_in":3600}`
}

func qoderTeamSession() string {
	return `{"verifier":"verifier-1"}`
}

// A Teams login must reach the CN openapi host and persist the organization
// identity the userinfo body publishes.
func TestQoderTeamPollUsesCNOpenAPIAndStoresOrg(t *testing.T) {
	withQoderTransport(t, qoderFakeTransport{
		pollBody:     qoderTeamPollBody(),
		userinfoBody: `{"id":"user-7","email":"dev@example.com","name":"Dev","organization":{"id":"org-9","name":"Acme"}}`,
	})
	database, cleanup := setupTestDB(t)
	defer cleanup()

	rec := doQoderTeamPoll(t, database, "nonce-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("poll status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("poll body: %v", err)
	}
	if out["status"] != "authorized" {
		t.Fatalf("status = %v, want authorized (%v)", out["status"], out["error"])
	}

	data := qoderTeamConnData(t, database)
	psd, _ := data["providerSpecificData"].(map[string]any)
	if got := psdStr(psd, "orgId"); got != "org-9" {
		t.Errorf("orgId = %q, want org-9", got)
	}
	if got := psdStr(psd, "organizationId"); got != "org-9" {
		t.Errorf("organizationId = %q, want org-9", got)
	}
	if got := psdStr(psd, "orgName"); got != "Acme" {
		t.Errorf("orgName = %q, want Acme", got)
	}
	// Exact strings, not a substring: a doubled suffix would still contain
	// "Acme" while rendering "dev@example.com (Acme) (Acme)".
	if email, _ := data["email"].(string); email != "dev@example.com (Acme)" {
		t.Errorf("email = %q, want %q", email, "dev@example.com (Acme)")
	}
	if out["name"] != "dev@example.com (Acme)" {
		t.Errorf("response name = %v, want %q", out["name"], "dev@example.com (Acme)")
	}
}

// A personal account publishes no organization: the login must still succeed
// and the email must stay untouched (the qoder-cn shape).
func TestQoderTeamPollWithoutOrgKeepsPlainEmail(t *testing.T) {
	withQoderTransport(t, qoderFakeTransport{
		pollBody:     qoderTeamPollBody(),
		userinfoBody: `{"id":"user-8","email":"solo@example.com","name":"Solo"}`,
	})
	database, cleanup := setupTestDB(t)
	defer cleanup()

	rec := doQoderTeamPoll(t, database, "nonce-2")
	if rec.Code != http.StatusOK {
		t.Fatalf("poll status %d: %s", rec.Code, rec.Body.String())
	}
	data := qoderTeamConnData(t, database)
	if email, _ := data["email"].(string); email != "solo@example.com" {
		t.Errorf("email = %q, want solo@example.com", email)
	}
	psd, _ := data["providerSpecificData"].(map[string]any)
	if got := psdStr(psd, "orgId"); got != "" {
		t.Errorf("orgId = %q, want empty", got)
	}
}

// The same user id on qoder-cn and qoder-team yields two distinct rows: the
// Teams row is suffixed with its organization, the personal one is not.
func TestQoderTeamDoesNotCollideWithPersonalQoderCN(t *testing.T) {
	withQoderTransport(t, qoderFakeTransport{
		pollBody:     qoderTeamPollBody(),
		userinfoBody: `{"id":"user-7","email":"dev@example.com","organization_id":"org-9","organization_name":"Acme"}`,
	})
	database, cleanup := setupTestDB(t)
	defer cleanup()

	if rec := doQoderTeamPoll(t, database, "nonce-3"); rec.Code != http.StatusOK {
		t.Fatalf("teams poll status %d: %s", rec.Code, rec.Body.String())
	}
	// A personal qoder-cn login for the same account, no organization suffix.
	handler := NewOAuthHandler(db.NewRepo(database))
	handler.saveDeviceConnection(context.Background(), "qoder-cn", deviceTokens{
		access: "dt-personal",
		email:  "dev@example.com",
		extra:  map[string]any{"userId": "user-7", "machineId": "m-7"},
	})

	var teams, personal int
	var teamsEmail, personalEmail string
	for _, data := range qoderAllTeamConnData(t, database) {
		provider, _ := data["provider"].(string)
		email, _ := data["email"].(string)
		switch provider {
		case "qoder-team":
			teams++
			teamsEmail = email
		case "qoder-cn":
			personal++
			personalEmail = email
		}
	}
	if teams != 1 || personal != 1 {
		t.Fatalf("rows: teams=%d personal=%d, want 1 and 1", teams, personal)
	}
	if teamsEmail == personalEmail {
		t.Errorf("teams and personal rows share email %q", teamsEmail)
	}
	if teamsEmail != "dev@example.com (Acme)" {
		t.Errorf("teams email = %q, want %q", teamsEmail, "dev@example.com (Acme)")
	}
}

// qoderOrgIdentity reads the organization from every documented shape.
func TestQoderOrgIdentityShapes(t *testing.T) {
	tests := []struct {
		name     string
		ui       map[string]any
		wantID   string
		wantName string
	}{
		{"top-level snake", map[string]any{"organization_id": "o1", "organization_name": "Org One"}, "o1", "Org One"},
		{"top-level camel", map[string]any{"organizationId": "o2", "organizationName": "Org Two"}, "o2", "Org Two"},
		{"short keys", map[string]any{"orgId": "o3", "orgName": "Org Three"}, "o3", "Org Three"},
		{"nested", map[string]any{"organization": map[string]any{"id": "o4", "name": "Org Four"}}, "o4", "Org Four"},
		{"nested camel", map[string]any{"organization": map[string]any{"orgId": "o5", "orgName": "Org Five"}}, "o5", "Org Five"},
		{"absent", map[string]any{"id": "user-1"}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, name := qoderOrgIdentity(tt.ui)
			if id != tt.wantID || name != tt.wantName {
				t.Errorf("qoderOrgIdentity() = (%q,%q), want (%q,%q)", id, name, tt.wantID, tt.wantName)
			}
		})
	}
}

// Both the poll path (qoderPoll) and saveDeviceConnection apply the identity
// suffix, so a second pass must be a no-op — otherwise the row renders
// "dev@example.com (Acme) (Acme)".
func TestApplyQoderTeamIdentityIsIdempotent(t *testing.T) {
	tok := deviceTokens{email: "dev@example.com", name: "Dev", extra: map[string]any{"orgName": "Acme"}}
	applyQoderTeamIdentity("qoder-team", &tok)
	applyQoderTeamIdentity("qoder-team", &tok)
	if tok.email != "dev@example.com (Acme)" {
		t.Errorf("email = %q, want %q", tok.email, "dev@example.com (Acme)")
	}
	if tok.name != "Dev · Acme" {
		t.Errorf("name = %q, want %q", tok.name, "Dev · Acme")
	}
}

// applyQoderTeamIdentity is a no-op for every other provider, so a qoder-cn
// login can never gain a Teams suffix.
func TestApplyQoderTeamIdentityOnlyTouchesTeams(t *testing.T) {
	tok := deviceTokens{email: "dev@example.com", name: "Dev", extra: map[string]any{"orgName": "Acme"}}
	applyQoderTeamIdentity("qoder-cn", &tok)
	if tok.email != "dev@example.com" || tok.name != "Dev" {
		t.Errorf("qoder-cn identity mutated: %+v", tok)
	}
	applyQoderTeamIdentity("qoder-team", &tok)
	if tok.email != "dev@example.com (Acme)" || tok.name != "Dev · Acme" {
		t.Errorf("qoder-team identity not suffixed once: %+v", tok)
	}
}

// The Teams catalog fill runs on the CN gateway, the same as qoder-cn.
func TestQoderTeamCatalogRefreshUsesCNHost(t *testing.T) {
	var gotURL string
	do := func(_ context.Context, _, rawURL string, _ map[string]string, _ []byte) (int, []byte, error) {
		gotURL = rawURL
		return 200, []byte(`{"chat":[{"key":"auto","enable":true}]}`), nil
	}
	tokens := deviceTokens{access: "dt-team", extra: map[string]any{"userId": "u1", "machineId": "m1"}}
	refreshQoderCatalogWithDoer(context.Background(), "qoder-team", tokens, do)
	if gotURL != "https://gateway.qoder.com.cn/algo/api/v2/model/list" {
		t.Errorf("catalog url = %q, want the CN gateway", gotURL)
	}
}

func doQoderTeamPoll(t *testing.T, database *sql.DB, deviceCode string) *httptest.ResponseRecorder {
	t.Helper()
	handler := NewOAuthHandler(db.NewRepo(database))
	body := `{"provider":"qoder-team","device_code":"` + deviceCode + `","session":` + qoderTeamSession() + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/device/poll", strings.NewReader(body))
	rec := httptest.NewRecorder()
	handler.HandleDevicePoll(rec, req)
	return rec
}

func qoderTeamConnData(t *testing.T, database *sql.DB) map[string]any {
	t.Helper()
	rows := qoderAllTeamConnData(t, database)
	if len(rows) != 1 {
		t.Fatalf("expected exactly 1 qoder-team connection, got %d", len(rows))
	}
	return rows[0]
}

func qoderAllTeamConnData(t *testing.T, database *sql.DB) []map[string]any {
	t.Helper()
	rs, err := database.Query(`SELECT provider, data FROM providerConnections WHERE provider IN ('qoder','qoder-cn','qoder-team')`)
	if err != nil {
		t.Fatalf("query qoder connections: %v", err)
	}
	defer rs.Close()
	var out []map[string]any
	for rs.Next() {
		var provider, dataStr string
		if err := rs.Scan(&provider, &dataStr); err != nil {
			t.Fatalf("scan qoder connection: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(dataStr), &m); err != nil {
			t.Fatalf("parse qoder connection data: %v", err)
		}
		m["provider"] = provider
		out = append(out, m)
	}
	if err := rs.Err(); err != nil {
		t.Fatalf("iterate qoder connections: %v", err)
	}
	return out
}
