package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"unicode"
)

// ZCode plan-lane usage — the start-plan grant buckets behind the two plan
// models, read the way the standalone zcode bridge reads them
// (zcode-bridge/quota.js). GET /api/v1/zcode-plan/billing/balance answers
// both the plan definitions and the per-entitlement balances with daily /
// one-time periods; billing/current is the definitions-only fallback.
//
// The balance endpoint refuses any request without a `x-device-mid` UUID
// (code 3001 parameter error) and the `app_version`/`platform` query —
// verified live 2026-11-01. `current` wants bare auth only: the control
// face empties its payload.

const (
	zcodeBalancePath = "/api/v1/zcode-plan/billing/balance"
	zcodeCurrentPath = "/api/v1/zcode-plan/billing/current"
	// zcodePreviewPath lists the plans this account may claim (the source of
	// the dashboard's claimable badge and claim chooser).
	zcodePreviewPath = "/api/v1/zcode-plan/billing/preview"
	// zcodeClaimPath claims one plan. The release app sends {plan_id} plus the
	// Aliyun captcha headers when its verification preflight is enabled.
	zcodeClaimPath = "/api/v1/zcode-plan/billing/claim"
)

// zcodePlanAppVersion is the app version the plan endpoints are queried with.
// It is the one the usage read already sends; upstream compares the declared
// version against its latest release and refuses claims from stale clients.
const zcodePlanAppVersion = "3.16.3"

// zcodeBillingOrigin is a var, not a const, so a test can point the fetcher at
// an httptest server. Same shape as antigravityDashboardBaseURL: the paths
// above stay constants, only the host moves.
var zcodeBillingOrigin = "https://zcode.z.ai"

// fetchZcodeUsage reads one connection's grant buckets and renders the
// normalized {plan, quotas} shape the dashboard parser consumes: one row
// per model, plans summed the way bridge quota.js byModel() does.
func fetchZcodeUsage(ctx context.Context, jwt, deviceID string) usageResult {
	jwt = strings.TrimSpace(jwt)
	if jwt == "" {
		return usageResult{message: "ZCode usage unavailable: no plan token stored", bare: true}
	}

	body, status, err := zcodeBillingGet(ctx, zcodeBalancePath+"?app_version=3.16.3&platform=linux-amd64", jwt, zcodeDeviceMid(deviceID))
	// The auth answer has to be read before the generic error: zcodeBillingGet
	// returns a non-nil error for every non-2xx, so checking err first made this
	// branch unreachable and told a user with an expired token to "retry" a
	// request that can only succeed after re-authorization.
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return usageResult{
			plan:    "ZCode",
			message: "ZCode authentication expired. Please re-authorize this connection.",
			bare:    true,
		}
	}
	// Every other non-2xx already arrives as an error carrying its status, so
	// there is no separate status branch below.
	if err != nil {
		return usageResult{message: fmt.Sprintf("ZCode connected. Unable to fetch usage: %v", err), bare: true}
	}

	plans, balances := zcodePlanRows(body)
	if len(plans) == 0 {
		// Balance answered but without plan definitions: fall back to
		// current (bare auth — the control face empties its payload).
		if cur, cstatus, cerr := zcodeBillingGet(ctx, zcodeCurrentPath, jwt, ""); cerr == nil && cstatus >= 200 && cstatus < 300 {
			curPlans, _ := zcodePlanRows(cur)
			if len(curPlans) > 0 {
				plans = curPlans
			}
		}
	}

	quotas := zcodeQuotaRows(plans, balances)
	// The claimable campaign (e.g. Weekend Build) lives on a separate
	// endpoint, and its preview is the ONLY place an unclaimed campaign
	// appears: an account that has never claimed has no balance rows at
	// all, so the preview must ride along even when quotas is empty —
	// otherwise the tracker reports "No plan grants" and hides the very
	// campaign the operator could claim. Its failure still must not hide
	// the quota rows (or the empty-state message) below.
	var claimable []zcodeClaimablePlan
	if c, err := zcodeClaimable(ctx, jwt, deviceID); err == nil {
		claimable = c
	}
	if len(quotas) == 0 {
		res := usageResult{
			plan:    "ZCode",
			message: "ZCode connected. No plan grants reported for this account.",
			bare:    true,
		}
		if len(claimable) > 0 {
			res.extra = map[string]any{"claimable": claimable}
		}
		return res
	}
	res := usageResult{plan: "ZCode", quotas: quotas}
	if len(claimable) > 0 {
		res.extra = map[string]any{"claimable": claimable}
	}
	return res
}

// zcodeClaimablePlan is one plan the account may claim right now.
type zcodeClaimablePlan struct {
	PlanID       string  `json:"planId"`
	Name         string  `json:"name"`
	Description  string  `json:"description,omitempty"`
	Priority     float64 `json:"priority"`
	TotalTokens  float64 `json:"totalTokens"`
	AllowanceDay float64 `json:"allowanceDay,omitempty"`
	Period       string  `json:"period,omitempty"`
}

// zcodeClaimable reads the claim preview and flattens it to the plans with a
// plan id. The preview answers {server_time, plans:[{plan_id, name,
// description, priority, entitlements:[{grant_units, capabilities,
// allowance_day, period}]}]}; only the first entitlement's figures are shown
// because the dashboard card needs one headline number per plan.
func zcodeClaimable(ctx context.Context, jwt, deviceID string) ([]zcodeClaimablePlan, error) {
	q := "?app_version=" + zcodePlanAppVersion + "&platform=linux-amd64"
	body, _, err := zcodeBillingGet(ctx, zcodePreviewPath+q, jwt, zcodeDeviceMid(deviceID))
	if err != nil {
		return nil, err
	}
	rows, _ := body["plans"].([]any)
	out := make([]zcodeClaimablePlan, 0, len(rows))
	for _, raw := range rows {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id := strings.TrimSpace(usageStr(m["plan_id"]))
		if id == "" {
			continue
		}
		p := zcodeClaimablePlan{
			PlanID:      id,
			Name:        zcodePlanLabel(usageStr(m["name"])),
			Description: strings.TrimSpace(usageStr(m["description"])),
			Priority:    usageNum(m["priority"], 0),
		}
		ents, _ := m["entitlements"].([]any)
		for _, e := range ents {
			ent, ok := e.(map[string]any)
			if !ok {
				continue
			}
			p.TotalTokens += usageNum(ent["grant_units"], 0)
			if p.AllowanceDay == 0 {
				p.AllowanceDay = usageNum(ent["allowance_day"], 0)
			}
			if p.Period == "" {
				p.Period = strings.ToLower(usageStr(ent["period"]))
			}
		}
		if p.Name == "" {
			p.Name = id
		}
		out = append(out, p)
	}
	return out, nil
}

// zcodeClaimResult is the dashboard-facing outcome of one claim.
type zcodeClaimResult struct {
	Claimed bool   `json:"claimed"`
	PlanID  string `json:"planId"`
	Code    int64  `json:"code"`
	Message string `json:"message,omitempty"`
}

// zcodeClaim posts one claim and maps the envelope to a result. The release
// app's terminal failure codes are 1001-1005 (not found, unavailable, already
// claimed, ineligible, daily quota exhausted), so they are reported verbatim
// with the server's own message rather than retried.
func zcodeClaim(ctx context.Context, jwt, deviceID, planID string) (zcodeClaimResult, int, error) {
	res := zcodeClaimResult{PlanID: planID}
	planID = strings.TrimSpace(planID)
	if planID == "" {
		return res, http.StatusBadRequest, fmt.Errorf("planId is required")
	}
	headers := map[string]string{
		"Authorization":       "Bearer " + jwt,
		"Accept":              "application/json",
		"Content-Type":        "application/json",
		"X-ZCode-App-Version": zcodePlanAppVersion,
		"X-Platform":          "linux-amd64",
	}
	if mid := zcodeDeviceMid(deviceID); mid != "" {
		headers["X-Device-Mid"] = mid
	}
	payload, _ := json.Marshal(map[string]string{"plan_id": planID})
	status, _, out, err := usageDo(ctx, http.MethodPost, zcodeBillingOrigin+zcodeClaimPath, headers, payload)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return res, status, fmt.Errorf("ZCode authentication expired. Please re-authorize this connection.") //nolint:staticcheck // user-facing message; the dashboard renders it verbatim
	}
	if err != nil {
		return res, status, err
	}
	env := usageJSON(out)
	if env == nil {
		return res, status, fmt.Errorf("HTTP %d", status)
	}
	res.Code = int64(usageNum(env["code"], -1))
	res.Message = strings.TrimSpace(usageStr(env["msg"]))
	if res.Message == "" {
		res.Message = strings.TrimSpace(usageStr(env["message"]))
	}
	if status < 200 || status >= 300 {
		if res.Message == "" {
			res.Message = fmt.Sprintf("HTTP %d", status)
		}
		return res, status, fmt.Errorf("%s", res.Message)
	}
	if res.Code != 0 {
		if res.Message == "" {
			res.Message = fmt.Sprintf("code %d", res.Code)
		}
		return res, status, fmt.Errorf("%s", res.Message)
	}
	data, _ := env["data"].(map[string]any)
	if data == nil || data["plan"] == nil {
		return res, status, fmt.Errorf("claim answer carried no plan")
	}
	res.Claimed = true
	return res, status, nil
}

// zcodePlanLabel normalizes a plan name for display: drops the ZCODE vendor
// prefix and title-cases an all-caps label ("ZCODE WEEKEND BUILD" -> "Weekend
// Build") so the preview card and the quota rows read the same.
func zcodePlanLabel(name string) string {
	name = strings.TrimSpace(name)
	for _, prefix := range []string{"ZCODE ", "ZCode "} {
		name = strings.TrimPrefix(name, prefix)
	}
	if name != "" && name == strings.ToUpper(name) {
		name = zcodeTitleCase(name)
	}
	return name
}

// zcodeBillingGet performs one billing GET with the auth (and optional
// control) face, unwrapping the {code,msg,data} envelope. A non-zero code
// inside a 200 is an error carrying the envelope's own message.
func zcodeBillingGet(ctx context.Context, path, jwt, deviceMid string) (map[string]any, int, error) {
	headers := map[string]string{
		"Authorization": "Bearer " + jwt,
		"Accept":        "application/json",
	}
	if deviceMid != "" {
		headers["X-Device-Mid"] = deviceMid
	}
	status, _, out, err := usageGet(ctx, zcodeBillingOrigin+path, headers)
	if err != nil {
		return nil, status, err
	}
	if status < 200 || status >= 300 {
		return nil, status, fmt.Errorf("HTTP %d", status)
	}
	env := usageJSON(out)
	if env == nil {
		return nil, status, fmt.Errorf("response was not JSON")
	}
	if code := usageNum(env["code"], 0); code != 0 {
		msg := usageStr(env["msg"])
		if msg == "" {
			msg = fmt.Sprintf("code %d", int64(code))
		}
		return nil, status, fmt.Errorf("%s", msg)
	}
	data, _ := env["data"].(map[string]any)
	return data, status, nil
}

// zcodePlanRows splits a balance/current payload into its plan definitions
// and per-entitlement balance rows.
func zcodePlanRows(data map[string]any) ([]map[string]any, []map[string]any) {
	if data == nil {
		return nil, nil
	}
	plans, _ := data["plans"].([]any)
	balances, _ := data["balances"].([]any)
	toMaps := func(rows []any) []map[string]any {
		out := make([]map[string]any, 0, len(rows))
		for _, r := range rows {
			if m, ok := r.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return toMaps(plans), toMaps(balances)
}

// zcodeQuotaRows merges plan entitlements and balance rows into per-model
// dashboard rows — the Go twin of bridge quota.js mergeRows + byModel:
// every grant is kept, keyed by model id, usage summed across plans.
func zcodeQuotaRows(plans, balances []map[string]any) map[string]any {
	// Entitlement metadata keyed by entitlement_id: show_name, grant and
	// period for rows the balance list does not carry.
	type ent struct {
		planName   string
		showName   string
		models     []string
		grantUnits float64
		periodEnd  float64
	}
	ents := map[string]ent{}
	for _, plan := range plans {
		planName := usageStr(plan["name"])
		if planName == "" {
			planName = usageStr(plan["plan_id"])
		}
		endsAt := usageNum(plan["ends_at"], 0)
		list, _ := plan["entitlements"].([]any)
		for _, e := range list {
			m, ok := e.(map[string]any)
			if !ok {
				continue
			}
			id := usageStr(m["entitlement_id"])
			if id == "" {
				continue
			}
			ents[id] = ent{
				planName:   planName,
				showName:   usageStr(m["show_name"]),
				models:     zcodeCapabilityModels(m),
				grantUnits: usageNum(m["grant_units"], 0),
				periodEnd:  endsAt,
			}
		}
	}

	// One row per grant bucket — plan grants differ in kind (Start Plan's
	// daily window resets; Weekend Build is one-time and dies with the plan),
	// so summing them under one model row would average away the reset
	// semantics. Each bucket keeps its own plan name and reset.
	type bucket struct {
		display, planName string
		total, used       float64
		// resetEpoch is whatever unit upstream sent for period_end/ends_at:
		// the live endpoint answers seconds (1793548799), but the field is
		// named for the value, not a unit, and usageResetTime normalises both.
		resetEpoch float64
	}
	buckets := map[string]*bucket{}
	order := []string{}
	add := func(key, display, planName string, total, used, periodEnd float64) {
		b, ok := buckets[key]
		if !ok {
			b = &bucket{display: display, planName: planName}
			buckets[key] = b
			order = append(order, key)
		}
		b.total += total
		b.used += used
		if periodEnd > b.resetEpoch {
			b.resetEpoch = periodEnd
		}
	}

	for _, b := range balances {
		id := usageStr(b["entitlement_id"])
		meta := ents[id]
		total := usageNum(b["total_units"], meta.grantUnits)
		used := usageNum(b["used_units"], 0)
		periodEnd := usageNum(b["period_end"], 0)
		if periodEnd == 0 {
			periodEnd = meta.periodEnd
		}
		planName := meta.planName
		if planName == "" {
			planName = usageStr(b["plan_id"])
		}
		display := usageStr(b["show_name"])
		if display == "" {
			display = meta.showName
		}
		models := zcodeCapabilityModels(b)
		if len(models) == 0 {
			models = meta.models
		}
		if len(models) == 0 {
			models = []string{strings.ToLower(display)}
		}
		for _, model := range models {
			// Key per model × entitlement: two grants billing one model stay
			// two bars instead of collapsing into each other.
			add(model+"|"+id, display, planName, total, used, periodEnd)
		}
	}
	// Entitlements defined but absent from the usage list still show their grant.
	for id, meta := range ents {
		found := false
		for _, b := range balances {
			if usageStr(b["entitlement_id"]) == id {
				found = true
				break
			}
		}
		if found {
			continue
		}
		display := meta.showName
		models := meta.models
		if len(models) == 0 {
			models = []string{strings.ToLower(display)}
		}
		for _, model := range models {
			add(model+"|"+id, display, meta.planName, meta.grantUnits, 0, meta.periodEnd)
		}
	}

	quotas := map[string]any{}
	for _, key := range order {
		b := buckets[key]
		model := key[:strings.IndexByte(key, '|')]
		resetAt := usageResetTime(b.resetEpoch)
		name := b.display
		if b.planName != "" {
			// "GLM-5.3 (Start Plan)" — short plan label, drop the vendor
			// prefix noise the upstream plan names carry, and quiet a
			// plan whose own name is all-caps ("ZCODE WEEKEND BUILD").
			name = fmt.Sprintf("%s (%s)", b.display, zcodePlanLabel(b.planName))
		}
		// The dashboard's generic parser names each row after its map key,
		// so the pretty name is the key. The internal model id rides along
		// in the row body for anything that needs the canonical id.
		key := name
		for i := 2; quotas[key] != nil; i++ {
			key = fmt.Sprintf("%s (%d)", name, i)
		}
		// The dashboard's generic row renderer reads `remaining` as the
		// remaining PERCENT (bar width + the "%"-suffixed label); the raw
		// token counts travel as used/total. Send the percent, not the
		// token count — the raw number there is what made the bar overflow.
		pct := 0.0
		if b.total > 0 {
			pct = (b.total - b.used) / b.total * 100
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
		}
		quotas[key] = map[string]any{
			"total":     b.total,
			"used":      b.used,
			"remaining": int64(pct + 0.5),
			"unit":      "tokens",
			"resetAt":   resetAt,
			"model":     model,
		}
	}
	return quotas
}

// zcodeTitleCase title-cases each word of an all-caps plan label
// ("WEEKEND BUILD" -> "Weekend Build"). strings.Title is deprecated and also
// upper-cases letters after punctuation the plan name never contains.
func zcodeTitleCase(s string) string {
	lower := strings.ToLower(s)
	words := strings.Fields(lower)
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

// zcodeCapabilityModels reads the `model:` prefixed capability entries —
// the model ids an entitlement bills.
func zcodeCapabilityModels(row map[string]any) []string {
	caps, _ := row["capabilities"].([]any)
	models := make([]string, 0, len(caps))
	for _, c := range caps {
		s, ok := c.(string)
		if !ok || !strings.HasPrefix(s, "model:") {
			continue
		}
		if id := strings.TrimPrefix(s, "model:"); id != "" {
			models = append(models, id)
		}
	}
	return models
}

// zcodeDeviceMid picks the billing device UUID: the connection's stored
// deviceId when present, else a stable per-connection fallback. The gateway
// uuid.parse's the value — it must look like a UUID, which the fallback
// guarantees by seeding a hex string from the caller's id.
func zcodeDeviceMid(deviceID string) string {
	if id := strings.TrimSpace(deviceID); id != "" {
		return id
	}
	// Deterministic UUID v4 shape from a fixed seed: same answer on every
	// panel open, no stored state.
	const seed = "9router-zcode-billing"
	sum := sha256.Sum256([]byte(seed))
	lo := binary.BigEndian.Uint64(sum[8:])
	return fmt.Sprintf("%08x-%04x-4%03x-%04x-%012x",
		binary.BigEndian.Uint32(sum[:4]), binary.BigEndian.Uint16(sum[4:6]),
		binary.BigEndian.Uint16(sum[6:8])&0x0fff,
		uint16(lo>>48)&0x3fff|0x8000, lo&0xffffffffffff)
}
