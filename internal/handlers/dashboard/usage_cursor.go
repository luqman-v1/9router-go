package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"io"
	"math"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Cursor IDE quota — DashboardService Connect JSON on api2.cursor.sh
// (upstream decolua/9router@3ef4d8e3, open-sse/services/usage/cursor.js).
//
// Pro / Team / Ultra plans report spend buckets on GetCurrentPeriodUsage;
// Enterprise request buckets come from the /auth/usage fallback; the plan
// label is a best-effort GetPlanInfo read that fails open.
var (
	cursorPeriodUsageURL = "https://api2.cursor.sh/aiserver.v1.DashboardService/GetCurrentPeriodUsage"
	cursorPlanInfoURL    = "https://api2.cursor.sh/aiserver.v1.DashboardService/GetPlanInfo"
	cursorAuthUsageURL   = "https://api2.cursor.sh/auth/usage"
	cursorClientVersion  = "3.12.17"
	cursorClientCommit   = "0fb762053c34788bb7760d5673f8a6d4c8589d50"
)

// cursorCleanToken strips the "method::token" prefix the Cursor IDE stores in
// its vscdb; the wire wants the bare token (upstream buildCursorHeaders).
func cursorCleanToken(accessToken string) string {
	if _, after, found := strings.Cut(accessToken, "::"); found {
		return after
	}
	return accessToken
}

// cursorHashed64Hex mirrors upstream generateHashed64Hex:
// sha256(input + salt) as hex.
func cursorHashed64Hex(input, salt string) string {
	sum := sha256.Sum256([]byte(input + salt))
	return hex.EncodeToString(sum[:])
}

// cursorChecksumAt implements the IDE's Jyh cipher for a given minute-stamp
// (upstream generateCursorChecksum): six big-endian timestamp bytes, each
// XORed with the rolling key and offset by its index, URL-safe base64 without
// padding, then the machine id appended.
func cursorChecksumAt(unixMinutes int64, machineID string) string {
	ts := uint64(unixMinutes)
	bytes6 := []byte{
		byte(ts >> 40), byte(ts >> 32), byte(ts >> 24),
		byte(ts >> 16), byte(ts >> 8), byte(ts),
	}
	key := 165
	for i, b := range bytes6 {
		b = (b ^ byte(key)) + byte(i%256)
		b &= 0xFF
		bytes6[i] = b
		key = int(b)
	}
	return base64.RawURLEncoding.EncodeToString(bytes6) + machineID
}

// cursorChecksum is the Jyh cipher over the current minute-stamp.
func cursorChecksum(machineID string) string {
	return cursorChecksumAt(time.Now().UnixMilli()/1e6, machineID)
}

// cursorUsageHeaders mirrors upstream buildCursorHeaders: the load-bearing
// items are the bearer token, the machine id (the connection's own, or the
// sha256 derivation the IDE falls back to), the uuidv5 session id, the
// sha256 client key, and the Jyh-cipher checksum over that machine id.
func cursorUsageHeaders(accessToken, machineID string) map[string]string {
	token := cursorCleanToken(accessToken)
	effectiveMachineID := machineID
	if effectiveMachineID == "" {
		effectiveMachineID = cursorHashed64Hex(token, "machineId")
	}
	goos := runtime.GOOS
	goarch := "x64"
	if runtime.GOARCH == "arm64" {
		goarch = "aarch64"
	}
	headers := map[string]string{
		"authorization":               "Bearer " + token,
		"connect-accept-encoding":     "gzip",
		"connect-protocol-version":    "1",
		"content-type":                "application/connect+proto",
		"user-agent":                  "connect-es/1.6.1",
		"x-amzn-trace-id":             "Root=" + uuid.NewString(),
		"x-client-key":                cursorHashed64Hex(token, ""),
		"x-cursor-checksum":           cursorChecksum(effectiveMachineID),
		"x-cursor-client-version":     cursorClientVersion,
		"x-cursor-client-commit":      cursorClientCommit,
		"x-cursor-client-type":        "ide",
		"x-cursor-client-os":          goos,
		"x-cursor-client-arch":        goarch,
		"x-cursor-client-device-type": "desktop",
		"x-cursor-config-version":     uuid.NewString(),
		"x-cursor-timezone":           "UTC",
		"x-ghost-mode":                "true",
		"x-request-id":                uuid.NewString(),
		"x-session-id":                uuid.NewSHA1(uuid.NameSpaceDNS, []byte(token)).String(),
	}
	return headers
}

// cursorConnectJSONHeaders is the usage fetcher's own header set: the IDE
// identity headers, but as a JSON request (upstream connectJsonHeaders).
func cursorConnectJSONHeaders(accessToken, machineID string) map[string]string {
	headers := cursorUsageHeaders(accessToken, machineID)
	headers["content-type"] = "application/json"
	headers["accept"] = "application/json"
	return headers
}

// cursorDo performs one DashboardService call and returns its status and
// bounded body; the response body is closed inside, so no caller holds one
// (the linter's bodyclose reads through this seam).
func cursorDo(ctx context.Context, method, url string, headers map[string]string, body io.Reader) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: usageHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, err
}

func cursorNumber(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	}
	return 0
}

// cursorCentsToUSD converts the wire's integer cents to a 2-decimal USD
// figure (upstream centsToUsd).
func cursorCentsToUSD(cents any) float64 {
	return math.Round(cursorNumber(cents)) / 100
}

func cursorRemainingFromPercent(percentUsed any) float64 {
	used := math.Max(0, math.Min(100, cursorNumber(percentUsed)))
	return math.Max(0, 100-used)
}

// fetchCursorUsage reads the Cursor plan's spend buckets and, for Enterprise,
// the request buckets (upstream decolua/9router@3ef4d8e3).
func fetchCursorUsage(ctx context.Context, accessToken string, psd map[string]any) usageResult {
	plan := "Cursor"
	if strings.TrimSpace(accessToken) == "" {
		return usageResult{plan: plan, message: "Cursor access token not available. Reconnect Cursor to view quota."}
	}
	token := strings.TrimSpace(accessToken)
	machineID := psdStr(psd, "machineId")

	// The period payload is a Connect JSON POST with an empty body.
	periodStatus, raw, err := cursorDo(ctx, http.MethodPost, cursorPeriodUsageURL,
		cursorConnectJSONHeaders(token, machineID), strings.NewReader("{}"))
	if err != nil {
		return usageResult{plan: plan, message: "Cursor error: " + err.Error()}
	}
	if periodStatus == http.StatusUnauthorized || periodStatus == http.StatusForbidden {
		return usageResult{plan: plan, message: "Cursor authentication failed. Reconnect the Cursor provider."}
	}

	quotas := map[string]any{}
	var period struct {
		PlanUsage      map[string]any `json:"planUsage"`
		SpendLimitUse  map[string]any `json:"spendLimitUsage"`
		BillingCycleEn string         `json:"billingCycleEnd"`
		DisplayMessage string         `json:"displayMessage"`
	}
	if periodStatus == http.StatusOK {
		_ = json.Unmarshal(raw, &period)
		quotas = cursorPeriodQuotas(period)
	}

	if len(quotas) == 0 {
		// Enterprise plans report nothing on the period payload; the request
		// buckets live on the plain REST endpoint.
		if authStatus, authRaw, authErr := cursorDo(ctx, http.MethodGet, cursorAuthUsageURL, map[string]string{
			"Authorization": "Bearer " + cursorCleanToken(token),
			"Accept":        "application/json",
		}, nil); authErr == nil {
			if authStatus == http.StatusOK {
				var buckets map[string]any
				if json.Unmarshal(authRaw, &buckets) == nil {
					quotas = cursorAuthUsageQuotas(buckets)
				}
			} else if periodStatus != http.StatusOK {
				return usageResult{plan: plan, message: fmt.Sprintf("Cursor usage API error (%d)", periodStatus)}
			}
		}
	}

	if len(quotas) == 0 {
		msg := strings.TrimSpace(period.DisplayMessage)
		if msg == "" {
			msg = "Cursor connected. No quota data returned for this plan."
		}
		return usageResult{plan: plan, message: msg}
	}

	// The plan label is a best-effort third read; a failure keeps "Cursor".
	if planStatus, planRaw, planErr := cursorDo(ctx, http.MethodPost, cursorPlanInfoURL,
		cursorConnectJSONHeaders(token, machineID), strings.NewReader("{}")); planErr == nil && planStatus == http.StatusOK {
		var planDoc struct {
			PlanInfo struct {
				PlanName string `json:"planName"`
			} `json:"planInfo"`
		}
		if json.Unmarshal(planRaw, &planDoc) == nil {
			if name := strings.TrimSpace(planDoc.PlanInfo.PlanName); name != "" {
				plan = "Cursor " + name
			}
		}
	}

	return usageResult{plan: plan, quotas: quotas}
}

// cursorPeriodQuotas maps GetCurrentPeriodUsage onto the dashboard rows
// (upstream addPlanSpendQuotas + addOnDemandQuota).
func cursorPeriodQuotas(period struct {
	PlanUsage      map[string]any `json:"planUsage"`
	SpendLimitUse  map[string]any `json:"spendLimitUsage"`
	BillingCycleEn string         `json:"billingCycleEnd"`
	DisplayMessage string         `json:"displayMessage"`
}) map[string]any {
	quotas := map[string]any{}
	resetAt := usageResetTime(period.BillingCycleEn)

	if planUsage := period.PlanUsage; planUsage != nil {
		limitCents := cursorNumber(planUsage["limit"])
		usedCents := cursorNumber(planUsage["includedSpend"])
		if usedCents == 0 {
			usedCents = cursorNumber(planUsage["totalSpend"])
		}
		if limitCents > 0 {
			total := cursorCentsToUSD(limitCents)
			remaining := cursorCentsToUSD(planUsage["remaining"])
			if remaining == 0 {
				remaining = cursorCentsToUSD(math.Max(0, limitCents-usedCents))
			}
			row := usageQuota(cursorCentsToUSD(usedCents), total, resetAt)
			if pct, ok := planUsage["totalPercentUsed"]; ok && pct != nil {
				row["remainingPercentage"] = cursorRemainingFromPercent(pct)
			} else if total > 0 {
				row["remainingPercentage"] = math.Max(0, remaining) / total * 100
			}
			quotas["Plan (USD)"] = row
		} else if pct, ok := planUsage["totalPercentUsed"]; ok && pct != nil {
			row := usageQuota(cursorNumber(pct), 100, resetAt)
			row["remainingPercentage"] = cursorRemainingFromPercent(pct)
			quotas["Included usage"] = row
		}
		for key, label := range map[string]string{
			"autoPercentUsed": "Auto models (%)",
			"apiPercentUsed":  "Named models (%)",
		} {
			if pct, ok := planUsage[key]; ok && pct != nil {
				used := math.Max(0, math.Min(100, cursorNumber(pct)))
				row := usageQuota(used, 100, resetAt)
				row["remainingPercentage"] = cursorRemainingFromPercent(pct)
				quotas[label] = row
			}
		}
	}

	if spend := period.SpendLimitUse; spend != nil {
		individualLimit := cursorNumber(spend["individualLimit"])
		pooledLimit := cursorNumber(spend["pooledLimit"])
		switch {
		case individualLimit > 0:
			remaining := cursorCentsToUSD(spend["individualRemaining"])
			if remaining == 0 {
				remaining = cursorCentsToUSD(math.Max(0, individualLimit-cursorNumber(spend["individualUsed"])))
			}
			total := cursorCentsToUSD(individualLimit)
			row := usageQuota(cursorCentsToUSD(spend["individualUsed"]), total, resetAt)
			row["remainingPercentage"] = math.Max(0, remaining) / total * 100
			quotas["On-demand (USD)"] = row
		case pooledLimit > 0:
			remaining := cursorCentsToUSD(spend["pooledRemaining"])
			if remaining == 0 {
				remaining = cursorCentsToUSD(math.Max(0, pooledLimit-cursorNumber(spend["pooledUsed"])))
			}
			total := cursorCentsToUSD(pooledLimit)
			row := usageQuota(cursorCentsToUSD(spend["pooledUsed"]), total, resetAt)
			row["remainingPercentage"] = math.Max(0, remaining) / total * 100
			quotas["Team on-demand (USD)"] = row
		}
	}
	return quotas
}

// cursorAuthUsageQuotas maps /auth/usage request buckets onto dashboard rows
// (upstream addAuthUsageQuotas): every object bucket carrying a positive
// maxRequestUsage becomes a "<key> requests" row.
func cursorAuthUsageQuotas(data map[string]any) map[string]any {
	quotas := map[string]any{}
	resetAt := usageResetTime(data["startOfMonth"])
	for key, raw := range data {
		bucket, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		total := cursorNumber(bucket["maxRequestUsage"])
		if total <= 0 {
			continue
		}
		quotas[key+" requests"] = usageQuota(cursorNumber(bucket["numRequests"]), total, resetAt)
	}
	return quotas
}
