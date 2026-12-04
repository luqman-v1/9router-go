package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"9router/proxy/internal/proxy/executor"
)

// --- polls ---

// qoderOpenAPIBase is the openapi host for the provider's own deployment.
func qoderOpenAPIBase(provider string) string {
	if provider == "qoder-cn" || provider == "qoder-team" {
		return "https://openapi.qoder.com.cn"
	}
	return "https://openapi.qoder.sh"
}

// qoderDefaultTokenLifetimeSeconds bounds a Qoder grant that reports no
// expires_in (30 days) so a credential without a reported lifetime is still
// eventually skipped rather than used forever.
const qoderDefaultTokenLifetimeSeconds = 30 * 24 * 60 * 60

// qoderIDVal reads an account identifier Qoder may publish as a string or a
// number under any of several keys.
func qoderIDVal(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		case float64:
			if v > 0 {
				return fmt.Sprintf("%.0f", v)
			}
		}
	}
	return ""
}

// qoderOrgIdentity reads the organization a Qoder account belongs to. Teams
// accounts publish it top-level or nested under `organization`; a personal
// account publishes neither, which is what keeps a Teams login distinct from
// the operator's personal qoder-cn row.
func qoderOrgIdentity(ui map[string]any) (id, name string) {
	id = qoderIDVal(ui, "organization_id", "organizationId", "orgId", "org_id")
	name = strVal(ui, "organization_name", "organizationName", "orgName", "org_name")
	nested, _ := ui["organization"].(map[string]any)
	if nested != nil {
		if id == "" {
			id = qoderIDVal(nested, "id", "org_id", "orgId")
		}
		if name == "" {
			name = strVal(nested, "name", "org_name", "orgName")
		}
	}
	return id, name
}

// qoderFirstNonEmpty returns the first non-blank value, so an empty org name
// falls back to the org id rather than producing a dangling separator.
func qoderFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// applyQoderTeamIdentity suffixes a Teams connection's name and email with the
// organization label. Without it a user's Teams account and their personal
// qoder-cn account render as the same "user@example.com" row. Both the poll
// path and saveDeviceConnection call it, so it is idempotent: a second pass
// must not append the label twice ("dev@example.com (Acme) (Acme)").
func applyQoderTeamIdentity(provider string, t *deviceTokens) {
	if provider != "qoder-team" {
		return
	}
	orgLabel := qoderFirstNonEmpty(strVal(t.extra, "orgName"), strVal(t.extra, "orgId", "organizationId"))
	if orgLabel == "" {
		return
	}
	if emailSuffix := " (" + orgLabel + ")"; t.email != "" && !strings.HasSuffix(t.email, emailSuffix) {
		t.email += emailSuffix
	}
	if nameSuffix := " · " + orgLabel; t.name != "" && !strings.HasSuffix(t.name, nameSuffix) {
		t.name += nameSuffix
	}
}

func qoderPoll(ctx context.Context, provider string, session map[string]any, nonce string) (deviceTokens, error) {
	var t deviceTokens
	verifier, _ := session["verifier"].(string)
	if nonce == "" || verifier == "" {
		return t, fmt.Errorf("invalid_request: missing nonce/verifier")
	}
	openapi := qoderOpenAPIBase(provider)
	u := openapi + "/api/v1/deviceToken/poll?nonce=" + url.QueryEscape(nonce) +
		"&verifier=" + url.QueryEscape(verifier) + "&challenge_method=S256"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Go-http-client/2.0")
	resp, err := deviceClient.Do(req)
	if err != nil {
		return t, fmt.Errorf("poll_failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == 202 || resp.StatusCode == 404 {
		return t, fmt.Errorf("authorization_pending")
	}
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return t, fmt.Errorf("poll_failed: HTTP %d", resp.StatusCode)
	}
	var data map[string]any
	if json.Unmarshal(out, &data) != nil {
		return t, fmt.Errorf("poll_failed: invalid JSON")
	}
	// Qoder reports "still authorizing" as a 200 body carrying errorCode
	// NotFound / DeviceTokenNonceRequired rather than an HTTP 202/404. Keep those
	// pending; any other errorCode is a real poll failure.
	if errorCode := strVal(data, "errorCode"); errorCode != "" {
		if errorCode == "NotFound" || errorCode == "DeviceTokenNonceRequired" {
			return t, fmt.Errorf("authorization_pending")
		}
		return t, fmt.Errorf("poll_failed: %s", errorCode)
	}
	token := strVal(data, "token")
	if token == "" {
		return t, fmt.Errorf("poll_failed: no token")
	}
	t.access = token
	t.refresh = strVal(data, "refresh_token")
	t.extra = map[string]any{}
	// The COSY signature is bound to the account's user id, so it must be
	// persisted at login. Upstream stores it in providerSpecificData.userId
	// (src/lib/oauth/providers/qoder.js mapTokens); without it every later
	// request is signed with a placeholder and Qoder answers
	// 403 {"code":"105","message":"Login expired"}. Resolve it from the poll
	// body, then userinfo, and fail the login when neither yields one rather
	// than storing an unusable credential.
	uid := qoderIDVal(data, "user_id", "id")
	if ui, _, _ := getJSON(ctx, openapi+"/api/v1/userinfo",
		map[string]string{"Authorization": "Bearer " + token, "User-Agent": "Go-http-client/2.0"}); ui != nil {
		t.name = strVal(ui, "name", "username")
		t.email = strVal(ui, "email")
		orgID, orgName := qoderOrgIdentity(ui)
		if orgID != "" {
			t.extra["organizationId"] = orgID
			t.extra["orgId"] = orgID
		}
		if orgName != "" {
			t.extra["orgName"] = orgName
		}
		if uid == "" {
			uid = qoderIDVal(ui, "id", "userId", "user_id")
		}
	}
	if uid == "" {
		return t, fmt.Errorf("MISSING_UID: the Qoder connection has no user id; reconnect the Qoder account")
	}
	t.extra["userId"] = uid
	// Persist a stable per-account machine id derived from the user id — the
	// same derivation the COSY signer uses (executor.QoderDeriveMachineID) —
	// instead of the fresh random UUID minted at device-start, which made every
	// re-login a brand-new device.
	t.extra["machineId"] = executor.QoderDeriveMachineID(uid)
	// Persist the token lifetime the poll reports; a grant without expires_in
	// still gets a bounded 30-day lifetime so a stale credential is eventually
	// skipped on use instead of being dialled forever.
	t.expiresIn = positiveIntOr(data, "expires_in", qoderDefaultTokenLifetimeSeconds)
	// Upstream falls back to a stable synthetic email so a re-login updates the
	// existing row instead of piling up "Account N" duplicates.
	if t.email == "" {
		t.email = "qoder-user-" + uid
	}
	applyQoderTeamIdentity(provider, &t)
	return t, nil
}
