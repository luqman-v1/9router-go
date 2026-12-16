package dashboard

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/proxy/executor/mcodelease"
)

// MiniMax Code account usage — credits balance, plan tier, and M Plan rate
// windows, read the way MiniMax Code itself reads them (its signed account
// API). Port of upstream open-sse/services/minimaxCodeUsage.js
// (decolua/9router 85bc33ce); the protocol itself is the one magpie's
// opencode-minimax-auth plugin speaks.
//
// Signing (account API only — the coding_plan/remains endpoint is plain
// Bearer): the request carries mcode's query params, a `yy` md5 over
// path+query, body and now, and an `x-signature` md5 over ts + secret
// (+ body).

const (
	miniMaxCodeSignSecret  = "I*7Cf%WZ#S&%1RlZJ&C2"
	miniMaxCodeSignSalt    = "ooui"
	miniMaxCodeBrowserName = "mcode"
	miniMaxCodeVersionCode = "22201"
	miniMaxCodeBizID       = "3"
	miniMaxCodeAppID       = "3001"
)

// miniMaxCodeSite is one mcode site's account and platform hosts.
//
// The China site is the odd one: its chat host is agent.minimax.cn, but the
// account API lives on agent.minimaxi.com. Sign-ins are per site, so the two
// are never cross-felled (AGENTS.md §3.A).
type miniMaxCodeSite struct {
	agent    string
	platform string
	lang     string
	// agentFallback is the China site's second account host. magpie's
	// accountCall retries agent.minimax.cn once when agent.minimaxi.com gets
	// no HTTP answer at all (a TLS/DNS/refused-connection failure), because
	// the .com chain failed on some Windows machines while .cn verified
	// (plugins#757). A 401, any other status, a business error, a redirect or
	// a timeout is an answer and is never sent twice. The global site has no
	// fallback.
	agentFallback string
}

var miniMaxCodeSites = map[string]miniMaxCodeSite{
	"minimax-code":        {agent: "https://agent.minimaxi.com", platform: "https://www.minimaxi.com", lang: "zh", agentFallback: "https://agent.minimax.cn"},
	"minimax-code-global": {agent: "https://agent.minimax.io", platform: "https://platform.minimax.io", lang: "en"},
}

// errMiniMaxCodeRefused marks an answer that says the sign-in itself is gone
// (401/403, or statusInfo 1000048). The quota route force-refreshes and retries
// once on that, unlike any other failure.
var errMiniMaxCodeRefused = errors.New("MiniMax Code sign-in refused")

// errMiniMaxCodeUnauthorized is the 401 subset of a refusal. The daily check-in
// hook renews the sign-in only on a 401 (magpie plugins#765 `e.status === 401`);
// a 403 or a business 1000048 is a refusal but not an expired token, so spending
// the single-use refresh token on it would be wrong.
var errMiniMaxCodeUnauthorized = errors.New("MiniMax Code sign-in unauthorized")

// miniMaxCodeRefusalError carries the HTTP status of a 401/403 refusal so the
// check-in hook can tell a 401 (renew) from a 403 (fail) without parsing the
// message. It satisfies errors.Is for errMiniMaxCodeRefused always, and for
// errMiniMaxCodeUnauthorized only on a 401.
type miniMaxCodeRefusalError struct {
	status int
	what   string
}

func (e *miniMaxCodeRefusalError) Error() string {
	return fmt.Sprintf("MiniMax Code sign-in refused (%s: HTTP %d)", e.what, e.status)
}

func (e *miniMaxCodeRefusalError) Is(target error) bool {
	return target == errMiniMaxCodeRefused || (e.status == http.StatusUnauthorized && target == errMiniMaxCodeUnauthorized)
}

// accountRefused reports whether err means the sign-in was refused.
func accountRefused(err error) bool { return errors.Is(err, errMiniMaxCodeRefused) }

// fetchMiniMaxCodeUsage reads credits, plan and M Plan windows for one
// connection, returning the normalized {plan, quotas} shape the dashboard
// parser consumes.
func fetchMiniMaxCodeUsage(ctx context.Context, provider, accessToken, userID string) usageResult {
	site, ok := miniMaxCodeSites[provider]
	if !ok || strings.TrimSpace(accessToken) == "" {
		return usageResult{message: fmt.Sprintf("Usage API not implemented for %s", provider)}
	}

	var who miniMaxCodeIdentity
	if strings.TrimSpace(userID) == "" {
		var err error
		if who, err = miniMaxCodeIdentityOf(ctx, site, accessToken); err != nil {
			return miniMaxCodeFailure(err)
		}
		userID = who.realUserID
	}

	plan, err := miniMaxCodeReadPlan(ctx, site, accessToken, userID)
	if err != nil {
		return miniMaxCodeFailure(err)
	}

	quotas := map[string]any{}
	if plan.balance != "" {
		quotas["Credits"] = creditsQuota(plan.balance)
	}
	if plan.hasTokenPlan && plan.opGroupID != "" {
		windows, wErr := miniMaxCodePlanWindows(ctx, site, accessToken, plan.opGroupID)
		if wErr != nil {
			// The M Plan reading is additive: losing it must not lose the
			// credits balance the account actually has.
			quotas["M Plan windows"] = map[string]any{
				"name": "M Plan windows", "used": float64(0), "total": float64(0),
				"resetAt": nil, "message": wErr.Error(),
			}
		}
		for _, w := range windows {
			quotas[w.name] = w
		}
	}
	if len(quotas) == 0 {
		quotas["Plan"] = map[string]any{
			"name": "Plan", "used": float64(0), "total": float64(0), "resetAt": nil,
			"message": planMessage(plan.hasTokenPlan),
		}
	}

	result := usageResult{
		plan:   miniMaxCodePlanLabel(plan.hasTokenPlan, plan.tier),
		quotas: quotas,
	}
	if plan.expiresAt > 0 {
		result.extra = map[string]any{
			"planExpiresAt": time.UnixMilli(epochMillis(plan.expiresAt)).UTC().Format(time.RFC3339),
		}
	}
	return result
}

// miniMaxCodeFailure turns a failure into the shape the route's auth-expired
// check recognises, so a refused sign-in force-refreshes and retries once
// instead of being shown as a dead panel.
func miniMaxCodeFailure(err error) usageResult {
	if accountRefused(err) {
		return usageResult{message: fmt.Sprintf("MiniMax Code sign-in expired — unauthorized, please re-authorize (%v)", err)}
	}
	return usageResult{message: err.Error()}
}

// miniMaxCodeIdentity is who the account is, best-effort.
type miniMaxCodeIdentity struct {
	realUserID string
	email      string
	name       string
}

// miniMaxCodeIdentityOf reads the account's identity from the signed API.
func miniMaxCodeIdentityOf(ctx context.Context, site miniMaxCodeSite, access string) (miniMaxCodeIdentity, error) {
	env, err := miniMaxCodeAccountCall(ctx, site, "/v1/api/user/info", access, "", nil, "account")
	if err != nil {
		return miniMaxCodeIdentity{}, err
	}
	data := nestedMap(env, "data")
	u := nestedMap(data, "userInfo")
	if u == nil {
		u = nestedMap(data, "user_info")
	}
	if u == nil {
		u = nestedMap(env, "userInfo")
	}
	if u == nil {
		u = nestedMap(env, "user_info")
	}
	id := firstNonEmptyStr(usageStr(u["realUserID"]), usageStr(u["real_user_id"]))
	if id == "" {
		return miniMaxCodeIdentity{}, fmt.Errorf("account: no user id in the reply")
	}
	return miniMaxCodeIdentity{
		realUserID: id,
		email:      firstNonEmptyStr(usageStr(u["userEmail"]), usageStr(u["email"]), usageStr(u["userMail"]), usageStr(u["user_email"])),
		name:       firstNonEmptyStr(usageStr(u["name"]), usageStr(u["userName"]), usageStr(u["user_name"])),
	}, nil
}

// miniMaxCodePlan is the account's plan and credits.
type miniMaxCodePlan struct {
	hasTokenPlan bool
	hasPlanKnown bool
	opGroupID    string
	tier         string
	balance      string
	expiresAt    float64
}

// miniMaxCodeReadPlan reads the account's own workspace (type 0) and then the
// membership API, merging the two the way MiniMax Code does.
func miniMaxCodeReadPlan(ctx context.Context, site miniMaxCodeSite, access, userID string) (miniMaxCodePlan, error) {
	ws, wsFound, err := miniMaxCodeOwnWorkspace(ctx, site, access, userID)
	if err != nil {
		return miniMaxCodePlan{}, err
	}
	if !wsFound {
		m, mErr := miniMaxCodeMembershipInfo(ctx, site, access, userID, nil)
		if mErr != nil {
			return miniMaxCodePlan{}, mErr
		}
		return m, nil
	}

	m, mErr := miniMaxCodeMembershipInfo(ctx, site, access, userID, ws.workspaceID)
	if mErr != nil {
		// The workspace row already carries a plan; the membership call only
		// enriches it, so its failure must not erase what we have.
		return ws.plan, nil
	}
	mergeMiniMaxCodePlan(&ws.plan, m)
	return ws.plan, nil
}

// ownWorkspace is the account's workspace entry.
type ownWorkspace struct {
	workspaceID any
	plan        miniMaxCodePlan
}

// miniMaxCodeOwnWorkspace finds the account's own workspace (workspace_type 0).
func miniMaxCodeOwnWorkspace(ctx context.Context, site miniMaxCodeSite, access, userID string) (ownWorkspace, bool, error) {
	env, err := miniMaxCodeAccountCall(ctx, site, "/matrix/api/v1/user/get_user_extra_info", access, userID, map[string]any{}, "workspace")
	if err != nil {
		if accountRefused(err) {
			return ownWorkspace{}, false, err
		}
		// The account has no workspace row at all; the membership API is the
		// next source, exactly as MiniMax Code falls back.
		return ownWorkspace{}, false, nil
	}
	list, _ := env["workspaces"].([]any)
	if list == nil {
		list, _ = nestedMap(env, "data")["workspaces"].([]any)
	}
	for _, raw := range list {
		w, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if usageNum(w["workspace_type"], -1) != 0 {
			continue
		}
		id, ok := w["workspace_id"]
		if !ok {
			continue
		}
		if n, isNum := id.(float64); isNum && n < 0 {
			continue
		}
		return ownWorkspace{workspaceID: id, plan: parseMiniMaxCodeMembership(w)}, true, nil
	}
	return ownWorkspace{}, false, nil
}

// miniMaxCodeMembershipInfo reads the membership API, optionally scoped to a
// workspace.
func miniMaxCodeMembershipInfo(ctx context.Context, site miniMaxCodeSite, access, userID string, workspaceID any) (miniMaxCodePlan, error) {
	body := map[string]any{}
	if workspaceID != nil {
		body["workspace_id"] = workspaceID
	}
	env, err := miniMaxCodeAccountCall(ctx, site, "/matrix/api/v1/commerce/get_membership_info", access, userID, body, "membership")
	if err != nil {
		return miniMaxCodePlan{}, err
	}
	return parseMiniMaxCodeMembership(env), nil
}

// miniMaxCodeAccountCall performs one signed account-API request and checks the
// answer's own status envelope.
func miniMaxCodeAccountCall(ctx context.Context, site miniMaxCodeSite, path, access, userID string, body map[string]any, what string) (map[string]any, error) {
	return miniMaxCodeAccountCallQuery(ctx, site, path, access, userID, body, nil, what)
}

// miniMaxCodeAccountCallQuery sends one signed account call, with extra query
// parameters merged over the mcode defaults and the China site's transport
// fallback. A call that gets no HTTP answer at all (TLS/DNS/refused connection,
// but not a timeout or cancellation) is retried once against agentFallback,
// matching magpie's accountCall. Any HTTP status, business error or timeout is
// an answer and is never sent twice.
func miniMaxCodeAccountCallQuery(ctx context.Context, site miniMaxCodeSite, path, access, userID string, body map[string]any, extra url.Values, what string) (map[string]any, error) {
	send := func(origin string) (int, []byte, error) {
		s := site
		s.agent = origin
		rawURL, headers, method, payload := signedMiniMaxCodeRequestQuery(s, path, access, userID, body, extra, time.Now())
		if payload != nil {
			headers["Content-Length"] = strconv.Itoa(len(payload))
		}
		status, _, out, err := usageDo(ctx, method, rawURL, headers, payload)
		return status, out, err
	}

	status, out, err := send(site.agent)
	if err != nil && status == 0 && site.agentFallback != "" && site.agentFallback != site.agent &&
		!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		var fallbackErr error
		status, out, fallbackErr = send(site.agentFallback)
		if fallbackErr != nil && status == 0 {
			return nil, fmt.Errorf("%s: %s couldn't be reached (%w), nor %s (%w)", what, site.agent, err, site.agentFallback, fallbackErr)
		}
		err = fallbackErr
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, &miniMaxCodeRefusalError{status: status, what: what}
	}
	if status != http.StatusOK {
		return nil, &miniMaxCodeHTTPError{status: status, what: what, reply: miniMaxCodeReplyExcerpt(out, access)}
	}
	env := usageJSON(out)
	if env == nil {
		return nil, fmt.Errorf("%s: not JSON: %s", what, miniMaxCodeReplyExcerpt(out, access))
	}
	return checkMiniMaxCodeEnvelope(env, what)
}

// checkMiniMaxCodeEnvelope rejects the answer's own status envelope, which
// carries an error inside a 200.
func checkMiniMaxCodeEnvelope(env map[string]any, what string) (map[string]any, error) {
	if si := nestedMap(env, "statusInfo"); si != nil {
		if code := usageNum(si["code"], 0); code != 0 {
			if code == 1000048 {
				return nil, fmt.Errorf("%w (%s)", errMiniMaxCodeRefused, what)
			}
			return nil, fmt.Errorf("%s: %s", what, miniMaxCodeStatusText(si, code))
		}
	}
	if br := nestedMap(env, "base_resp"); br != nil {
		if code := usageNum(br["status_code"], 0); code != 0 {
			return nil, fmt.Errorf("%s: %s", what, miniMaxCodeStatusText(br, code))
		}
	}
	return env, nil
}

// signedMiniMaxCodeRequest builds a request of the account API as mcode signs
// one: `yy` over the encoded path+query, the JSON body ("{}" for a GET) and
// md5(now); `x-signature` over ts (and the body of a POST).
func signedMiniMaxCodeRequest(site miniMaxCodeSite, path, access, userID string, body map[string]any, now time.Time) (string, map[string]string, string, []byte) {
	return signedMiniMaxCodeRequestQuery(site, path, access, userID, body, nil, now)
}

// signedMiniMaxCodeRequestQuery is signedMiniMaxCodeRequest with extra query
// parameters merged over the mcode defaults. The daily check-in asks as the
// desktop client (device_platform web, is_desktop 1, desktop_version 0.6.12)
// rather than as mcode, exactly as magpie's CHECKIN_QUERY does; every other
// default (biz_id, app_id, version_code, user_id, client) stays the same.
func signedMiniMaxCodeRequestQuery(site miniMaxCodeSite, path, access, userID string, body map[string]any, extra url.Values, now time.Time) (string, map[string]string, string, []byte) {
	_, offsetSeconds := now.Zone()
	q := url.Values{
		"device_platform": {miniMaxCodeBrowserName},
		"biz_id":          {miniMaxCodeBizID},
		"app_id":          {miniMaxCodeAppID},
		"version_code":    {miniMaxCodeVersionCode},
		"unix":            {strconv.FormatInt(now.UnixMilli(), 10)},
		"timezone_offset": {strconv.Itoa(-offsetSeconds)},
		"sys_language":    {site.lang},
		"lang":            {site.lang},
		"device_id":       {"0"},
		"os_name":         {runtime.GOOS},
		"browser_name":    {miniMaxCodeBrowserName},
		"user_id":         {firstNonEmptyStr(strings.TrimSpace(userID), "0")},
		"client":          {miniMaxCodeBrowserName},
	}
	for k, vs := range extra {
		q[k] = vs
	}
	rawURL := site.agent + path + "?" + q.Encode()
	at := path + "?" + q.Encode()

	ts := strconv.FormatInt(now.Unix(), 10)
	var payload []byte
	method := http.MethodGet
	signedPath := encodeURIComponent(at) + "_"
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			encoded = []byte("{}")
		}
		payload = encoded
		method = http.MethodPost
		signedPath += string(encoded)
	}
	signedPath += miniMaxCodeMD5(strconv.FormatInt(now.UnixMilli(), 10)) + miniMaxCodeSignSalt

	headers := map[string]string{
		"Accept":        "application/json",
		"Content-Type":  "application/json",
		"User-Agent":    "MiniMaxCode",
		"Authorization": "Bearer " + access,
		"yy":            miniMaxCodeMD5(signedPath),
		"x-timestamp":   ts,
		"x-signature":   miniMaxCodeMD5(ts + miniMaxCodeSignSecret + string(payload)),
	}
	return rawURL, headers, method, payload
}

// miniMaxCodeMD5 hex-encodes an md5 digest.
func miniMaxCodeMD5(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// encodeURIComponent percent-encodes every character outside JS's
// encodeURIComponent safe set, which is what the signature is computed over.
func encodeURIComponent(s string) string {
	const safe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := range len(s) {
		if strings.IndexByte(safe, s[i]) >= 0 {
			b.WriteByte(s[i])
			continue
		}
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

// borrowMiniMaxLease is the seam over the desktop broker so the dashboard
// usage path can be tested without a running MiniMax Code install.
var borrowMiniMaxLease = func(ctx context.Context, data map[string]any) (string, bool) {
	lease, err := mcodelease.GetLeaseToken(ctx, data)
	if err != nil || strings.TrimSpace(lease.AccessToken) == "" {
		return "", false
	}
	return lease.AccessToken, true
}

// applyMiniMaxLeaseForUsage injects the desktop app's borrowed sign-in as the
// connection's access token for a desktop-lease MiniMax Code connection, and
// reports whether one was injected. A lease connection stores no token of its
// own, so without this the usage fetcher is refused with "Usage API not
// implemented" even though the handler knows how to read the account's quota
// (upstream decolua/9router@201e81fb: the eligibility gates accept lease
// connections and the usage dispatch borrows from the broker). Any failure
// leaves the data untouched, so the existing failure path answers unchanged.
func applyMiniMaxLeaseForUsage(ctx context.Context, provider, authType string, data map[string]any) bool {
	if provider != "minimax-code" && provider != "minimax-code-global" {
		return false
	}
	psd, _ := data["providerSpecificData"].(map[string]any)
	if !mcodelease.IsLeaseAuthType(authType) && !mcodelease.IsLeaseConnection(data) && !mcodelease.IsLeaseConnection(psd) {
		return false
	}
	token, ok := borrowMiniMaxLease(ctx, data)
	if !ok {
		return false
	}
	data["accessToken"] = token
	return true
}
