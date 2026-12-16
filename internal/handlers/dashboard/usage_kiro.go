package dashboard

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"9router/proxy/internal/proxy/kiroidentity"
)

func fetchCodeBuddyIntlUsage(ctx context.Context, accessToken, apiKey string) usageResult {
	token := firstNonEmptyStr(accessToken, apiKey)
	if token == "" {
		return usageResult{message: "CodeBuddy (codebuddy-intl) credential not available."}
	}
	headers := map[string]string{"Authorization": "Bearer " + token}
	for k, v := range codebuddyIntlHeaders {
		headers[k] = v
	}
	status, _, out, err := usageDo(ctx, http.MethodPost, "https://www.codebuddy.ai/v2/billing/meter/get-user-resource", headers, []byte("{}"))
	if err != nil {
		return usageResult{message: fmt.Sprintf("CodeBuddy (codebuddy-intl) error: %v", err)}
	}
	if status == 401 || status == 403 {
		return usageResult{message: "CodeBuddy CN credential invalid or expired."}
	}
	if status < 200 || status >= 300 {
		return usageResult{message: fmt.Sprintf("CodeBuddy CN quota API error (%d).", status)}
	}
	body := usageJSON(out)
	if body == nil {
		return usageResult{message: "CodeBuddy (codebuddy-intl) error: invalid JSON"}
	}
	if code := usageNum(body["code"], -1); code != 0 {
		msg, _ := body["msg"].(string)
		if msg == "" {
			msg = "unknown"
		}
		return usageResult{message: fmt.Sprintf("CodeBuddy CN quota error: %s", msg)}
	}
	var data map[string]any
	if d, ok := body["data"].(map[string]any); ok {
		if r, ok := d["Response"].(map[string]any); ok {
			data, _ = r["Data"].(map[string]any)
		}
	}
	var accounts []any
	if a, ok := data["Accounts"].([]any); ok {
		accounts = a
	}
	if len(accounts) == 0 {
		return usageResult{message: "CodeBuddy CN connected. No credit package found."}
	}
	var refills, bonuses []map[string]any
	for _, a := range accounts {
		if acc, ok := a.(map[string]any); ok {
			if codebuddyIsRefill(acc) {
				refills = append(refills, acc)
			} else {
				bonuses = append(bonuses, acc)
			}
		}
	}
	sort.SliceStable(refills, func(i, j int) bool { return codebuddyCycleEndMs(refills[i]) < codebuddyCycleEndMs(refills[j]) })
	sort.SliceStable(bonuses, func(i, j int) bool { return codebuddyCycleEndMs(bonuses[i]) < codebuddyCycleEndMs(bonuses[j]) })
	quotas := map[string]any{}
	seen := map[string]int{}
	for _, acc := range refills {
		base := codebuddyCadence(acc)
		seen[base]++
		name := base
		if seen[base] > 1 {
			name = fmt.Sprintf("%s %d", base, seen[base])
		}
		quotas[name] = map[string]any{
			"used":      codebuddyNum(acc["CycleCapacityUsedPrecise"], acc["CycleCapacityUsed"]),
			"total":     codebuddyNum(acc["CycleCapacitySizePrecise"], acc["CycleCapacitySize"]),
			"resetAt":   usageResetTimeToNil(acc["CycleEndTime"]),
			"unlimited": false, "recurring": true,
		}
	}
	for i, acc := range bonuses {
		quotas[fmt.Sprintf("Bonus Pack %d", i+1)] = map[string]any{
			"used":      codebuddyNum(acc["CapacityUsedPrecise"], acc["CapacityUsed"]),
			"total":     codebuddyNum(acc["CapacitySizePrecise"], acc["CapacitySize"]),
			"resetAt":   usageResetTimeToNil(acc["CycleEndTime"]),
			"unlimited": false, "recurring": false,
		}
	}
	plan := "CodeBuddy"
	base := map[string]any{}
	if len(refills) > 0 {
		base = refills[0]
	} else if len(accounts) > 0 {
		if m, ok := accounts[0].(map[string]any); ok {
			base = m
		}
	}
	if p, _ := base["PackageName"].(string); p != "" {
		plan = p
	} else if p, _ := base["SubProductName"].(string); p != "" {
		plan = p
	}
	return usageResult{plan: plan, quotas: quotas}
}

// ---------- kiro: codewhisperer getUsageLimits (3 attempts) ----------

const (
	kiroCwHost            = "https://codewhisperer.us-east-1.amazonaws.com"
	kiroQHost             = "https://q.us-east-1.amazonaws.com"
	kiroLimitsPath        = "/getUsageLimits"
	kiroProfileARNBuilder = "arn:aws:codewhisperer:us-east-1:638616132270:profile/AAAACCCCXXXX"
	kiroProfileARNSocial  = "arn:aws:codewhisperer:us-east-1:699475941385:profile/EHGA3GRVQMUK"
)

func resolveKiroDefaultProfileARN(authMethod string) string {
	if authMethod == "google" || authMethod == "github" {
		return kiroProfileARNSocial
	}
	return kiroProfileARNBuilder
}

func parseKiroQuotaData(data map[string]any) usageResult {
	var list []any
	if l, ok := data["usageBreakdownList"].([]any); ok {
		list = l
	}
	resetAt := usageResetTime(firstNonEmptyAny(data["nextDateReset"], data["resetDate"]))
	quotas := map[string]any{}
	for _, item := range list {
		b, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rt, _ := b["resourceType"].(string)
		rt = strings.ToLower(strings.TrimSpace(rt))
		if rt == "" {
			rt = "unknown"
		}
		// A pooling seat answers two CREDIT rows: the NON_POOLED one carries
		// usage but no limit, the POOLED one carries the shared pool. Keying
		// both by resourceType made the later row overwrite the earlier, so the
		// dashboard showed whichever came last — and when AWS sent the
		// limit-less row last it read as "0 total, -0.59 remaining". The
		// dimension is what tells them apart, so it always joins the key rather
		// than only on collision: which row lands first must not decide the
		// name a quota is shown under.
		if dim, _ := b["dimensionType"].(string); strings.TrimSpace(dim) != "" {
			rt += "_" + strings.ToLower(strings.TrimSpace(dim))
		}
		used := usageNum(b["currentUsageWithPrecision"], 0)
		limit, hasLimit := b["usageLimitWithPrecision"]
		unlimited := !hasLimit || limit == nil
		total, remaining := 0.0, 0.0
		if !unlimited {
			total = usageNum(limit, 0)
			remaining = total - used
		}
		quotas[rt] = map[string]any{
			"used": used, "total": total, "remaining": remaining,
			"resetAt":   usageResetTimeToNil(resetAtStr(resetAt)),
			"unlimited": unlimited,
		}
		if ft, ok := b["freeTrialInfo"].(map[string]any); ok {
			fu := usageNum(ft["currentUsageWithPrecision"], 0)
			ftot := usageNum(ft["usageLimitWithPrecision"], 0)
			fr := usageResetTime(ft["freeTrialExpiry"])
			if fr == "" {
				fr = resetAt
			}
			quotas[rt+"_freetrial"] = map[string]any{
				"used": fu, "total": ftot, "remaining": ftot - fu,
				"resetAt": usageResetTimeToNil(fr), "unlimited": false,
			}
		}
	}
	plan := "Kiro"
	if sub, ok := data["subscriptionInfo"].(map[string]any); ok {
		if title, _ := sub["subscriptionTitle"].(string); title != "" {
			plan = title
		}
	}
	return usageResult{plan: plan, quotas: quotas}
}

func resetAtStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func fetchKiroUsage(ctx context.Context, accessToken string, psd map[string]any) usageResult {
	// Without a credential every attempt sends an empty bearer and comes back as
	// an auth rejection, which reads as "your token expired" when the real
	// problem is that the connection was saved without one.
	if strings.TrimSpace(accessToken) == "" {
		return usageResult{message: "No Kiro credential is stored for this connection.", quotas: map[string]any{}}
	}
	authMethod, _ := psd["authMethod"].(string)
	if authMethod == "" {
		authMethod = "builder-id"
	}
	extra := map[string]string{}
	switch authMethod {
	case "api_key":
		extra["tokentype"] = "API_KEY"
	case "external_idp":
		extra["TokenType"] = "EXTERNAL_IDP"
	}
	var profileARN string
	if authMethod == "api_key" {
		profileARN, _ = psd["profileArn"].(string)
	} else {
		profileARN, _ = psd["profileArn"].(string)
		if profileARN == "" {
			profileARN = resolveKiroDefaultProfileARN(authMethod)
		}
	}
	params := url.Values{"isEmailRequired": {"true"}, "origin": {"AI_EDITOR"}, "resourceType": {"AGENTIC_REQUEST"}}
	type attempt struct {
		name    string
		method  string
		url     string
		headers map[string]string
		body    []byte
	}
	postBody := map[string]any{"origin": "AI_EDITOR", "resourceType": "AGENTIC_REQUEST"}
	if profileARN != "" {
		postBody["profileArn"] = profileARN
	}
	postBytes, _ := json.Marshal(postBody)
	qParams := url.Values{"origin": {"AI_EDITOR"}, "resourceType": {"AGENTIC_REQUEST"}}
	if profileARN != "" {
		qParams.Set("profileArn", profileARN)
	}
	// The same shared identity the inference and refresh paths send: Kiro's
	// client-version gate answers "This version of Kiro is no longer
	// supported" to a stale identity on every call (upstream
	// decolua/9router@ada236da). The seed follows upstream's precedence and
	// stays a sha256, so no raw credential reaches a header.
	identityUA, identityAmzUA := kiroidentity.Headers(kiroidentity.Seed(psd, "", accessToken), "runtime")
	base := map[string]string{
		"Authorization": "Bearer " + accessToken,
		"Accept":        "application/json",
	}
	cwGetHeaders := map[string]string{}
	for k, v := range base {
		cwGetHeaders[k] = v
	}
	cwGetHeaders["x-amz-user-agent"] = identityAmzUA
	cwGetHeaders["user-agent"] = identityUA
	for k, v := range extra {
		cwGetHeaders[k] = v
	}
	cwPostHeaders := map[string]string{}
	for k, v := range base {
		cwPostHeaders[k] = v
	}
	cwPostHeaders["Content-Type"] = "application/x-amz-json-1.0"
	cwPostHeaders["x-amz-target"] = "AmazonCodeWhispererService.GetUsageLimits"
	cwPostHeaders["x-amz-user-agent"] = identityAmzUA
	cwPostHeaders["user-agent"] = identityUA
	for k, v := range extra {
		cwPostHeaders[k] = v
	}
	qGetHeaders := map[string]string{}
	for k, v := range base {
		qGetHeaders[k] = v
	}
	qGetHeaders["x-amz-user-agent"] = identityAmzUA
	qGetHeaders["user-agent"] = identityUA
	for k, v := range extra {
		qGetHeaders[k] = v
	}
	attempts := []attempt{
		{"codewhisperer-get", http.MethodGet, kiroCwHost + kiroLimitsPath + "?" + params.Encode(), cwGetHeaders, nil},
		{"codewhisperer-post", http.MethodPost, kiroCwHost, cwPostHeaders, postBytes},
		{"q-get", http.MethodGet, kiroQHost + kiroLimitsPath + "?" + qParams.Encode(), qGetHeaders, nil},
	}
	sawAuthError := false
	var lastErr string
	for _, a := range attempts {
		status, _, out, err := usageDo(ctx, a.method, a.url, a.headers, a.body)
		if err != nil {
			lastErr = a.name + ":" + err.Error()
			continue
		}
		if status < 200 || status >= 300 {
			t := strings.TrimSpace(string(out))
			if status == 401 || status == 403 {
				sawAuthError = true
			}
			lastErr = fmt.Sprintf("%s:%d", a.name, status)
			if t != "" {
				if len(t) > 120 {
					t = t[:120]
				}
				lastErr += ":" + t
			}
			continue
		}
		if data := usageJSON(out); data != nil {
			return parseKiroQuotaData(data)
		}
		lastErr = a.name + ":invalid JSON"
	}
	if sawAuthError && authMethod == "idc" {
		return usageResult{message: "Kiro quota API is unavailable for the current AWS IAM Identity Center session. Chat may still work. If this persists after renewing your session, reconnect Kiro.", quotas: map[string]any{}}
	}
	if sawAuthError && (authMethod == "google" || authMethod == "github") {
		return usageResult{message: "Kiro quota API authentication expired. Chat may still work.", quotas: map[string]any{}}
	}
	if sawAuthError {
		return usageResult{message: "Kiro quota API rejected the current token. Chat may still work.", quotas: map[string]any{}}
	}
	if lastErr != "" {
		return usageResult{message: fmt.Sprintf("Unable to fetch Kiro usage right now. (%s)", lastErr), quotas: map[string]any{}}
	}
	return usageResult{message: "Unable to fetch Kiro usage right now.", quotas: map[string]any{}}
}

// kiroUsageToken mirrors resolveProviderAuthToken in internal/handlers/chat, which
// picks the credential the chat path sends. Keeping the same precedence here is
// what stops the quota tracker from sending an empty bearer for a connection whose
// chat traffic works: a Kiro connection stores its credential in apiKey, and
// passing only accessToken produced "Kiro quota API rejected the current token"
// while chat succeeded with the very credential the quota read never looked at.
func kiroUsageToken(accessToken, apiKey string, psd map[string]any) string {
	authMethod, _ := psd["authMethod"].(string)
	if authMethod == "api_key" && apiKey != "" {
		return apiKey
	}
	if accessToken != "" {
		return accessToken
	}
	return apiKey
}
