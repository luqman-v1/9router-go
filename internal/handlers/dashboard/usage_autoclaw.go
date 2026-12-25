package dashboard

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	autoclawAppID       = "100003"
	autoclawAppKey      = "38d2391985e2369a5fb8227d8e6cd5e5"
	autoclawSourceID    = "autoclaw"
	autoclawWalletsPath = "/agent-assetmgr/api/v2/wallets?biz_app_id=autoclaw"
	autoclawInstances   = "/agent-assetmgr/api/v1/wallet-instances?wallet_type=all&wallet_scope=all"
	autoclawLedgersPath = "/agent-assetmgr/api/v1/ledgers_std"
)

var autoclawUsageOrigin = "https://autoglm-api.autoglm.ai"

var autoclawNewUserDayRe = regexp.MustCompile(`Day (\d+)/7`)

func autoclawSplitCredential(cred string) (refreshToken, deviceID, appKey string) {
	parts := strings.SplitN(strings.TrimSpace(cred), "|", 3)
	refreshToken = strings.TrimSpace(parts[0])
	if len(parts) > 1 {
		deviceID = strings.TrimSpace(parts[1])
	}
	if len(parts) > 2 {
		appKey = strings.TrimSpace(parts[2])
	}
	return refreshToken, deviceID, appKey
}

func autoclawSign(ts, appKey string) string {
	sum := md5.Sum([]byte(autoclawAppID + "&" + ts + "&" + appKey))
	return hex.EncodeToString(sum[:])
}

func autoclawBearer(token string) string {
	if strings.HasPrefix(strings.TrimSpace(token), "Bearer ") {
		return token
	}
	return "Bearer " + token
}

func autoclawHeaders(accessToken, appKey string) map[string]string {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	if strings.TrimSpace(appKey) == "" {
		appKey = autoclawAppKey
	}
	return map[string]string{
		"Accept":           "application/json",
		"User-Agent":       "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36",
		"X-Auth-Appid":     autoclawAppID,
		"X-Auth-TimeStamp": ts,
		"X-Auth-Sign":      autoclawSign(ts, appKey),
		"X-Product":        autoclawSourceID,
		"X-Version":        "2.6.1",
		"X-Tm":             "win",
		"X-Lang":           "zh-CN",
		"Authorization":    autoclawBearer(accessToken),
	}
}

func fetchAutoclawUsage(ctx context.Context, accessToken, deviceID, appKey string) usageResult {
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return usageResult{message: "AutoClaw usage unavailable: no access token stored. Sign in again.", bare: true}
	}
	if strings.TrimSpace(appKey) == "" {
		appKey = autoclawAppKey
	}
	headers := autoclawHeaders(accessToken, appKey)

	status, _, out, err := usageGet(ctx, autoclawUsageOrigin+autoclawWalletsPath, headers)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return usageResult{plan: "AutoClaw", message: "AutoClaw authentication expired. Please re-authorize this connection.", bare: true}
	}
	if err != nil {
		return usageResult{message: fmt.Sprintf("AutoClaw connected. Unable to fetch credits: %v", err), bare: true}
	}
	if status < 200 || status >= 300 {
		return usageResult{message: fmt.Sprintf("AutoClaw connected. Credits read failed (HTTP %d).", status), bare: true}
	}
	wallets := autoclawWalletRows(out)
	if len(wallets) == 0 {
		return usageResult{plan: "AutoClaw", message: "AutoClaw connected. No credit wallets reported for this account.", bare: true}
	}

	// Instances enrich the wallet rows with scope + effective date; a
	// failure here leaves the wallet balances standing on their own.
	instances := map[string]autoclawInstance{}
	if st, _, body, err := usageGet(ctx, autoclawUsageOrigin+autoclawInstances, headers); err == nil && st >= 200 && st < 300 {
		instances = autoclawInstanceRows(body)
	}
	day := ""
	if inst, ok := instances["campaign"]; ok {
		day = inst.dayLabel(ctx, headers, deviceID)
	}

	quotas := autoclawQuotaRows(wallets, instances, day)
	if len(quotas) == 0 {
		return usageResult{plan: "AutoClaw", message: "AutoClaw connected. No credit wallets reported for this account.", bare: true}
	}
	plan := "AutoClaw"
	if day != "" {
		plan = "AutoClaw (" + day + ")"
	}
	return usageResult{plan: plan, quotas: quotas, extra: map[string]any{
		"campaignDay": day,
		"wallets":     wallets,
	}}
}

type autoclawWallet struct {
	Type     string  `json:"public_wallet_type"`
	Name     string  `json:"display_name"`
	Balance  float64 `json:"balance"`
	Display  bool    `json:"display"`
	Priority int     `json:"priority"`
}

type autoclawWalletsEnvelope struct {
	Code int `json:"code"`
	Data struct {
		TotalBalance float64          `json:"total_balance"`
		Wallets      []autoclawWallet `json:"wallets"`
	} `json:"data"`
}

type autoclawInstance struct {
	Scope      string  `json:"wallet_scope"`
	Type       string  `json:"wallet_type"`
	PublicType string  `json:"public_wallet_type"`
	Balance    float64 `json:"balance"`
	Display    bool    `json:"display"`
	Status     string  `json:"status"`
	Effective  string  `json:"effective_at"`
}

type autoclawInstancesEnvelope struct {
	Code int `json:"code"`
	Data struct {
		TotalBalance float64            `json:"total_balance"`
		Instances    []autoclawInstance `json:"wallet_instances"`
	} `json:"data"`
}

func autoclawWalletRows(body []byte) []autoclawWallet {
	var env autoclawWalletsEnvelope
	if err := json.Unmarshal(body, &env); err != nil || env.Code != 0 {
		return nil
	}
	out := make([]autoclawWallet, 0, len(env.Data.Wallets))
	for _, w := range env.Data.Wallets {
		if strings.TrimSpace(w.Type) == "" {
			continue
		}
		out = append(out, w)
	}
	return out
}

func autoclawInstanceRows(body []byte) map[string]autoclawInstance {
	var env autoclawInstancesEnvelope
	if err := json.Unmarshal(body, &env); err != nil || env.Code != 0 {
		return nil
	}
	out := make(map[string]autoclawInstance, len(env.Data.Instances))
	for _, in := range env.Data.Instances {
		scope := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(in.Scope), "wallet_scope_"))
		if scope == "" {
			scope = strings.TrimSpace(strings.ToLower(in.PublicType))
		}
		if scope == "" {
			continue
		}
		out[scope] = in
	}
	return out
}

func (in autoclawInstance) dayLabel(ctx context.Context, headers map[string]string, deviceID string) string {
	_ = deviceID
	url := autoclawUsageOrigin + autoclawLedgersPath + "?asset_type=point&wallet_type=all&page_size=50"
	status, _, out, err := usageGet(ctx, url, headers)
	if err != nil || status < 200 || status >= 300 {
		return ""
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Entries []struct {
				Amount      float64 `json:"amount"`
				Description string  `json:"description"`
			} `json:"entries"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &env); err != nil || env.Code != 0 {
		return ""
	}
	for _, e := range env.Data.Entries {
		if e.Amount <= 0 {
			continue
		}
		if m := autoclawNewUserDayRe.FindStringSubmatch(e.Description); m != nil {
			return "Day " + m[1] + "/7"
		}
	}
	return ""
}

func autoclawQuotaRows(wallets []autoclawWallet, instances map[string]autoclawInstance, day string) map[string]any {
	quotas := map[string]any{}
	for _, w := range wallets {
		name := autoclawWalletLabel(w, day)
		resetAt := ""
		if in, ok := instances[autoclawInstanceKey(w.Type)]; ok && in.Effective != "" {
			resetAt = in.Effective
		}
		row := usageQuota(0, w.Balance, resetAt)
		row["isCreditBalance"] = true
		row["currency"] = "credits"
		row["unit"] = "credits"
		row["remaining"] = w.Balance
		row["display"] = w.Display
		quotas[name] = row
	}
	if len(quotas) == 0 {
		// Wallet payload carried no usable buckets: fall back to instances
		// so a campaign balance still renders.
		for scope, in := range instances {
			row := usageQuota(0, in.Balance, in.Effective)
			row["isCreditBalance"] = true
			row["currency"] = "credits"
			row["unit"] = "credits"
			row["remaining"] = in.Balance
			row["display"] = in.Display
			quotas[autoclawInstanceLabel(scope, day)] = row
		}
	}
	return quotas
}

func autoclawWalletLabel(w autoclawWallet, day string) string {
	switch strings.ToLower(w.Type) {
	case "daily":
		return "Daily Points"
	case "reward":
		return "Reward Points"
	case "subscription":
		return "Subscription Points"
	case "fuel_pack":
		return "Fuel Pack Points"
	case "other":
		return "Other Points"
	default:
		if strings.TrimSpace(w.Name) != "" {
			return w.Name
		}
		return w.Type
	}
}

func autoclawInstanceKey(publicType string) string {
	switch strings.ToLower(publicType) {
	case "daily":
		return "daily"
	case "reward", "earned":
		return "campaign"
	case "subscription":
		return "monthly"
	default:
		return strings.ToLower(publicType)
	}
}

func autoclawInstanceLabel(scope, day string) string {
	switch scope {
	case "daily":
		return "Daily Points"
	case "campaign":
		if day != "" {
			return "Campaign Points (" + day + ")"
		}
		return "Campaign Points"
	case "long_term", "annual":
		return "Long-term Points"
	case "monthly":
		return "Monthly Points"
	default:
		return scope
	}
}
