package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func creditsQuota(balance string) map[string]any {
	q := usageQuota(0, usageNum(balance, 0), "")
	q["isCreditBalance"] = true
	q["currency"] = "credits"
	return q
}

func epochMillis(v float64) int64 {
	if v < 1e12 {
		return int64(v) * 1000
	}
	return int64(v)
}

func planMessage(hasTokenPlan bool) string {
	if !hasTokenPlan {
		return "Free account (no M Plan)"
	}
	return "No usage data returned"
}

func miniMaxCodePlanLabel(hasTokenPlan bool, tier string) string {
	if !hasTokenPlan {
		return "Free"
	}
	if tier != "" {
		return "M Plan " + tier
	}
	return "M Plan"
}

func mergeMiniMaxCodePlan(dst *miniMaxCodePlan, src miniMaxCodePlan) {
	if src.hasPlanKnown {
		dst.hasTokenPlan = src.hasTokenPlan
		dst.hasPlanKnown = true
	}
	if src.opGroupID != "" {
		dst.opGroupID = src.opGroupID
	}
	if src.tier != "" {
		dst.tier = src.tier
	}
	if src.balance != "" {
		dst.balance = src.balance
	}
	if src.expiresAt > 0 {
		dst.expiresAt = src.expiresAt
	}
}

func parseMiniMaxCodeMembership(e map[string]any) miniMaxCodePlan {
	data := nestedMap(e, "data")
	pick := func(k string) any {
		if v, ok := e[k]; ok && v != nil {
			return v
		}
		return data[k]
	}
	m := miniMaxCodePlan{}
	if has, ok := pick("has_token_plan").(bool); ok {
		m.hasTokenPlan, m.hasPlanKnown = has, true
	}
	m.opGroupID = usageStr(pick("op_group_id"))
	m.tier = usageStr(pick("token_plan_tier"))
	m.expiresAt = usageNum(pick("token_plan_expires_at"), 0)
	m.balance = miniMaxCodeBalance(e, data)
	return m
}

func miniMaxCodeBalance(e, data map[string]any) string {
	sum := nestedMap(e, "op_credit_summary")
	if len(sum) == 0 {
		sum = nestedMap(data, "op_credit_summary")
	}
	if v := usageStr(sum["total_remaining_amount"]); v != "" {
		return strings.TrimSpace(v)
	}
	switch v := pickMiniMaxCodeField(e, data, "opcredit_balance").(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}

func pickMiniMaxCodeField(e, data map[string]any, key string) any {
	if v, ok := e[key]; ok && v != nil {
		return v
	}
	return data[key]
}

type miniMaxCodeWindow struct {
	name      string
	remaining float64
	resetAt   any
}

func miniMaxCodePlanWindows(ctx context.Context, site miniMaxCodeSite, access, group string) ([]miniMaxCodeWindow, error) {
	headers := map[string]string{
		"Accept":        "application/json",
		"Authorization": "Bearer " + access,
	}
	if group != "" {
		headers["X-Group-Id"] = group
	}
	status, _, out, err := usageDo(ctx, http.MethodGet,
		site.platform+"/v1/api/openplatform/coding_plan/remains", headers, nil)
	if err != nil {
		return nil, fmt.Errorf("M Plan: %w", err) //nolint:staticcheck // provider-facing label; the message reaches the dashboard alert verbatim
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("M Plan: HTTP %d", status) //nolint:staticcheck // same label as above
	}
	return parseMiniMaxCodePlanWindows(usageJSON(out))
}

type miniMaxCodeWindowSpec struct {
	left   any
	status float64
	start  float64
	end    float64
	weekly bool
}

func parseMiniMaxCodePlanWindows(body map[string]any) ([]miniMaxCodeWindow, error) {
	if br := nestedMap(body, "base_resp"); len(br) > 0 {
		if code := usageNum(br["status_code"], 0); code != 0 {
			return nil, fmt.Errorf("MiniMax said %d: %s", int(code), miniMaxCodeStatusText(br, code))
		}
	}
	rows, _ := body["model_remains"].([]any)
	if rows == nil {
		return nil, fmt.Errorf("no plan in the reply")
	}

	out := make([]miniMaxCodeWindow, 0, len(rows)*2)
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(usageStr(row["model_name"]))
		if name == "" || miniMaxCodeRowSpent(row) {
			continue
		}
		general := strings.EqualFold(name, "general")
		specs := []miniMaxCodeWindowSpec{
			{left: row["current_interval_remaining_percent"], status: usageNum(row["current_interval_status"], 0), start: usageNum(row["start_time"], 0), end: usageNum(row["end_time"], 0)},
			{left: row["current_weekly_remaining_percent"], status: usageNum(row["current_weekly_status"], 0), start: usageNum(row["weekly_start_time"], 0), end: usageNum(row["weekly_end_time"], 0), weekly: true},
		}
		for _, spec := range specs {
			if w, ok := miniMaxCodeWindowOf(spec, name, general); ok {
				out = append(out, w)
			}
		}
	}
	return out, nil
}

func miniMaxCodeRowSpent(row map[string]any) bool {
	return usageNum(row["current_interval_status"], 0) == 3 &&
		usageNum(row["current_weekly_status"], 0) == 3 &&
		usageNum(row["current_interval_total_count"], 0) == 0 &&
		usageNum(row["current_weekly_total_count"], 0) == 0
}

func miniMaxCodeWindowOf(spec miniMaxCodeWindowSpec, name string, general bool) (miniMaxCodeWindow, bool) {
	if spec.status == 3 || (spec.left == nil && spec.status != 2) {
		return miniMaxCodeWindow{}, false
	}
	left := 0.0
	if spec.status != 2 {
		left = max(0, min(100, usageNum(spec.left, 0)))
	}
	windowName := miniMaxCodeWindowLabel(spec)
	if !general {
		windowName = strings.ToUpper(name[:1]) + name[1:] + " · " + windowName
	}
	return miniMaxCodeWindow{name: windowName, remaining: left, resetAt: usageResetTime(spec.end)}, true
}

func miniMaxCodeWindowLabel(spec miniMaxCodeWindowSpec) string {
	if spec.weekly {
		return "7 days"
	}
	var span time.Duration
	if spec.start > 0 && spec.end > spec.start {
		span = time.Duration(epochMillis(spec.end)-epochMillis(spec.start)) * time.Millisecond
	}
	switch {
	case span > 0 && span%(24*time.Hour) == 0:
		return fmt.Sprintf("%d days", int(span/(24*time.Hour)))
	case span > 0 && span%time.Hour == 0:
		return fmt.Sprintf("%d hours", int(span/time.Hour))
	case span > 0:
		return fmt.Sprintf("%d minutes", int(span/time.Minute))
	default:
		return "Allowance"
	}
}

func miniMaxCodeStatusText(env map[string]any, code float64) string {
	if msg := firstNonEmptyStr(
		usageStr(env["status_msg"]),
		usageStr(env["message"]),
		usageStr(env["msg"]),
	); msg != "" {
		return msg
	}
	return "status " + strconv.FormatFloat(code, 'f', -1, 64)
}
