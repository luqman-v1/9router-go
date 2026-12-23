package executor

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	json "encoding/json/v2"

	fhttp "github.com/bogdanfinn/fhttp"

	"9router/proxy/internal/log"
)

const geminiWebQuotaRPC = "qpEbW"

var geminiWebQuotaPayloads = []string{
	"[[[1,11],[2,11],[6,11]]]",
	"[[[1,4],[6,6],[1,15]]]",
}

var geminiWebQuotaActionLabels = map[int]string{
	4:  "Gemini Pro",
	11: "Gemini Flash",
	15: "Gemini Flash Thinking",
}

const geminiWebQuotaGraphQLPath = "/_/BardChatUi/graphql/schemas/GEMINI_WEB_GRAPHQL/executeQuery"

const geminiWebQuotaQuerySignature = "2/eV2urSc0npZclHCYNGf6nOVD14WHCs52VfsJoHiZgEs="

const geminiWebQuotaVariables = `{"g1Request":{"entrypoints":["GEMINI_USAGE_SETTINGS_UPGRADE_BANNER",` +
	`"GEMINI_USAGE_SETTINGS_AI_CREDITS_UPSELL_CARD","GEMINI_USAGE_SETTINGS_UPGRADE_AND_CREDITS_BANNER"]},` +
	`"workspaceRequest":{"surface":"GEMINI_CHAT_USAGE_LIMITS_UPSELL"}}`

const (
	geminiWebQuotaFiveHourTotal = 2400
	geminiWebQuotaWeeklyTotal   = 48384
)

// GeminiWebQuotaBucket is one allowance window.
type GeminiWebQuotaBucket struct {
	// ID names the window: "5h", "weekly", or the RPC's own bucket id.
	ID string
	// Label is the human-readable name.
	Label string
	// Used is how much of the window is spent.
	Used int
	// Total is the window's size.
	Total int
	// Remaining is how much is left.
	Remaining int
	// ResetAt is when the window refreshes, RFC 3339.
	ResetAt string
	// Unlimited reports a bucket the site reports as unbounded.
	Unlimited bool
}

// GeminiWebQuota reads the account's allowance.
//
// An empty credential is not an error: an anonymous session has no allowance
// to report, and the caller is told so with an empty list rather than a
// failure that would look like the provider is broken.
func GeminiWebQuota(ctx context.Context, cookie string) ([]GeminiWebQuotaBucket, error) {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return nil, nil
	}
	session := geminiWebSessionForCredential(cookie)
	buckets, err := session.quotaBuckets(ctx)
	if err != nil {
		return nil, err
	}
	return session.enrichWithUsagePools(ctx, buckets), nil
}

func (s *geminiWebSession) quotaBuckets(ctx context.Context) ([]GeminiWebQuotaBucket, error) {
	var buckets []GeminiWebQuotaBucket
	for _, payload := range geminiWebQuotaPayloads {
		decoded, err := s.batchPayload(ctx, geminiWebQuotaRPC, payload)
		if err != nil {
			return nil, err
		}
		buckets = append(buckets, geminiWebQuotaBucketsFrom(decoded)...)
	}
	return buckets, nil
}

func geminiWebQuotaBucketsFrom(payload any) []GeminiWebQuotaBucket {
	arr, ok := payload.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	items, ok := arr[0].([]any)
	if !ok {
		return nil
	}
	var buckets []GeminiWebQuotaBucket
	for _, itemAny := range items {
		item, ok := itemAny.([]any)
		if !ok || len(item) < 6 {
			continue
		}
		idList, ok := item[0].([]any)
		if !ok || len(idList) < 2 {
			continue
		}
		actionID, ok := geminiWebIntAt(idList, 1)
		if !ok {
			continue
		}
		label, known := geminiWebQuotaActionLabels[actionID]
		if !known {
			continue
		}
		idParts := make([]string, 0, len(idList))
		for _, part := range idList {
			if number, ok := jsonNumber(part); ok {
				idParts = append(idParts, fmt.Sprintf("%d", int(number)))
			}
		}
		total, _ := geminiWebIntAt(item, 4)
		remaining, _ := geminiWebIntAt(item, 5)
		bucket := GeminiWebQuotaBucket{
			ID:        strings.Join(idParts, "-"),
			Label:     label,
			Total:     total,
			Remaining: remaining,
			Used:      total - remaining,
			Unlimited: total == 0 && remaining == 0,
		}
		if usage, ok := jsonNumber(item[2]); ok {
			// The site's percentage is authoritative when it is there: it
			// counts what the window has spent, which is not the same as
			// total minus remaining once the window has rolled over.
			bucket.Used = int(math.Round(usage * float64(total) / 100))
		}
		if reset, ok := item[3].([]any); ok && len(reset) > 0 {
			if seconds, ok := jsonNumber(reset[0]); ok && seconds > 0 {
				bucket.ResetAt = time.Unix(int64(seconds), 0).UTC().Format(time.RFC3339)
			}
		}
		buckets = append(buckets, bucket)
	}
	return buckets
}

func (s *geminiWebSession) enrichWithUsagePools(ctx context.Context, buckets []GeminiWebQuotaBucket) []GeminiWebQuotaBucket {
	pools := s.usagePools(ctx)
	if len(pools) == 0 {
		return buckets
	}
	fiveHourTotal, fiveHourRemaining := geminiWebQuotaFiveHourTotal, -1
	weeklyTotal, weeklyRemaining := geminiWebQuotaWeeklyTotal, -1
	for _, bucket := range buckets {
		switch {
		case bucket.Total > 5000:
			weeklyTotal, weeklyRemaining = bucket.Total, bucket.Remaining
		case bucket.Total > 0:
			fiveHourTotal, fiveHourRemaining = bucket.Total, bucket.Remaining
		}
	}
	var enriched []GeminiWebQuotaBucket
	if pool, ok := pools["GXU_FIVE_HOURLY"]; ok {
		remaining := fiveHourRemaining
		if remaining < 0 {
			remaining = int(math.Round(float64(fiveHourTotal) * (1 - pool.PercentageUsed/100)))
		}
		if remaining < 0 {
			remaining = 0
		}
		enriched = append(enriched, GeminiWebQuotaBucket{
			ID:        "5h",
			Label:     "5h Window",
			Used:      fiveHourTotal - remaining,
			Total:     fiveHourTotal,
			Remaining: remaining,
			ResetAt:   pool.RefreshesAt,
		})
	}
	if pool, ok := pools["GXU_WEEKLY"]; ok {
		remaining := weeklyRemaining
		if remaining < 0 {
			remaining = int(math.Round(float64(weeklyTotal) * (1 - pool.PercentageUsed/100)))
		}
		if remaining < 0 {
			remaining = 0
		}
		enriched = append(enriched, GeminiWebQuotaBucket{
			ID:        "weekly",
			Label:     "Weekly Pool",
			Used:      weeklyTotal - remaining,
			Total:     weeklyTotal,
			Remaining: remaining,
			ResetAt:   pool.RefreshesAt,
		})
	}
	if len(enriched) != 2 {
		return buckets
	}
	// The weekly pool is the outer limit: a 5-hour window that promises more
	// than the week has left is a promise the site will not keep.
	if enriched[1].Remaining < enriched[0].Remaining {
		enriched[0].Remaining = enriched[1].Remaining
		enriched[0].Used = enriched[0].Total - enriched[0].Remaining
	}
	// The two windows the GraphQL query reports come first, and the credit
	// buckets the RPC reported follow: the windows are what the account can
	// spend, and the buckets are the per-model detail underneath them.
	return append(enriched, buckets...)
}

type geminiWebUsagePool struct {
	// PoolType is the site's own name: GXU_FIVE_HOURLY or GXU_WEEKLY.
	PoolType string
	// PercentageUsed is how much of the window is spent.
	PercentageUsed float64
	// RefreshesAt is when the window refreshes.
	RefreshesAt string
}

func (s *geminiWebSession) usagePools(ctx context.Context) map[string]geminiWebUsagePool {
	query := url.Values{}
	query.Set("query_signature", geminiWebQuotaQuerySignature)
	query.Set("variables", geminiWebQuotaVariables)
	request, err := fhttp.NewRequestWithContext(ctx, http.MethodGet,
		s.endpoints.origin+geminiWebQuotaGraphQLPath+"?"+query.Encode(), nil)
	if err != nil {
		return nil
	}
	values := geminiWebCORSValues(s.endpoints.origin, s.endpoints.referer())
	values["accept"] = "application/json"
	geminiWebSetOrdered(request.Header, geminiWebCORSOrder, values)
	response, err := s.stealth.do(request)
	if err != nil {
		return nil
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil
	}
	return geminiWebParseUsagePools(string(body))
}

func geminiWebParseUsagePools(body string) map[string]geminiWebUsagePool {
	trimmed := strings.TrimSpace(body)
	if strings.HasPrefix(trimmed, ")]}'") {
		trimmed = strings.TrimSpace(trimmed[4:])
	}
	if trimmed == "" {
		return nil
	}
	var chunks []struct {
		Data struct {
			Viewer struct {
				Rpcs struct {
					GetUsageInfo struct {
						Pools []struct {
							PoolType       string  `json:"poolType"`
							PercentageUsed float64 `json:"percentageUsed"`
							Gxu            struct {
								WindowRefreshesAt string `json:"windowRefreshesAt"`
							} `json:"gxu"`
						} `json:"pools"`
					} `json:"getUsageInfo"`
				} `json:"rpcs"`
			} `json:"viewer"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(trimmed), &chunks); err != nil {
		return nil
	}
	pools := map[string]geminiWebUsagePool{}
	for _, chunk := range chunks {
		for _, pool := range chunk.Data.Viewer.Rpcs.GetUsageInfo.Pools {
			if pool.PoolType == "" {
				continue
			}
			pools[pool.PoolType] = geminiWebUsagePool{
				PoolType:       pool.PoolType,
				PercentageUsed: pool.PercentageUsed,
				RefreshesAt:    geminiWebNormalizeTimestamp(pool.Gxu.WindowRefreshesAt),
			}
		}
	}
	if len(pools) == 0 {
		return nil
	}
	return pools
}

func geminiWebNormalizeTimestamp(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	if seconds, err := time.ParseDuration(trimmed + "s"); err == nil {
		return time.Unix(int64(seconds.Seconds()), 0).UTC().Format(time.RFC3339)
	}
	if _, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return trimmed
	}
	return trimmed
}

func geminiWebSessionForCredential(credential string) *geminiWebSession {
	credential = strings.TrimSpace(credential)
	endpoints := geminiWebEndpointsFor(nil)
	key := credential + "\x00" + endpoints.origin
	geminiWebSessionMu.Lock()
	defer geminiWebSessionMu.Unlock()
	if session, ok := geminiWebSessions[key]; ok {
		return session
	}
	stealth, err := newGeminiWebStealthClient(nil, endpoints.origin, credential)
	if err != nil {
		log.Error("gemini-web", "could not build TLS client", "error", err)
	}
	session := &geminiWebSession{endpoints: endpoints, stealth: stealth, cookie: credential}
	geminiWebSessions[key] = session
	return session
}
