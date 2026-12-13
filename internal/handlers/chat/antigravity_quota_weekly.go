package chat

import (
	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/translator"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// Quota-error marker constants backing agQuotaErrorMarkers.
const (
	quotaMarkerRateLimitExceeded = "RATE_LIMIT_EXCEEDED"
	quotaMarkerQuotaExhausted    = "QUOTA_EXHAUSTED"
	quotaMarkerIndividualQuota   = "Individual quota reached"
)

// AntigravityQuotaError bundles the inputs to HandleAntigravityQuotaError.
// Kept as a struct: the handler takes 8 inputs and positional calls proved
// error-prone to extend (see the #4197 port).
type AntigravityQuotaError struct {
	Ctx          context.Context
	Client       *http.Client
	ConnectionID string
	Status       int
	Model        string
	AccessToken  string
	ProjectID    string
	// ErrorMessage is the raw upstream error body/text: strikes require an
	// explicit quota marker in it; generic/content-triggered 429s return nil
	// without striking (#4197 parity).
	ErrorMessage string
}

// isExplicitQuotaError reports whether an upstream error message explicitly
// indicates quota/rate limiting (parity with decolua/9router#4197).
func isExplicitQuotaError(errorMessage string) bool {
	for _, marker := range agQuotaErrorMarkers {
		if strings.Contains(errorMessage, marker) {
			return true
		}
	}
	return false
}

// HandleAntigravityQuotaError handles Antigravity 409/429 errors by refreshing live quota and returning model resetAt.
// Inputs arrive as AntigravityQuotaError: 429s only feed the optimistic
// strike-breaker when ErrorMessage carries an explicit quota marker;
// generic/content-triggered 429s return nil without striking (#4197 parity).
func HandleAntigravityQuotaError(p AntigravityQuotaError) *time.Time {
	if p.Status != http.StatusConflict && p.Status != http.StatusTooManyRequests {
		return nil
	}

	shortConn := shortConnID(p.ConnectionID)
	log.Info("ag_quota", "refreshing quota on error", "connection", shortConn, "status", p.Status, "model", p.Model)

	quotas, err := RefreshAntigravityQuota(p.Ctx, p.Client, p.ConnectionID, p.AccessToken, p.ProjectID)
	if err != nil || len(quotas) == 0 {
		return nil
	}

	checkModels := []string{p.Model}
	if canonical, exists := translator.AntigravityModelSynonyms[p.Model]; exists && canonical != p.Model {
		checkModels = append(checkModels, canonical)
	}

	now := time.Now().UTC()
	for _, m := range checkModels {
		if q, ok := quotas[m]; ok {
			if quotaEntryExhausted(q, now) {
				log.Warn("ag_quota", "quota exhausted; CACHE_BLOCK until reset", "connection", shortConn, "model", m, "resetAt", q.ResetAt.Format(time.RFC3339))
				res := q.ResetAt
				return &res
			}
			// Optimistic quota strike-breaker (PR #3684, gated by #4197):
			// remaining >0 but still 429. Generic/content-triggered 429s
			// (no explicit quota marker) must not contribute strikes.
			if p.Status == http.StatusTooManyRequests && !isExplicitQuotaError(p.ErrorMessage) && q.RemainingPercentage > 0 {
				return nil
			}
			if q.RemainingPercentage > 0 && isExplicitQuotaError(p.ErrorMessage) {
				key := p.ConnectionID + "|" + m
				agStrikeMu.Lock()
				// Prune strikes outside window
				cutoff := now.Add(-agStrikeWindow)
				strikes := agStrikes[key]
				var kept []time.Time
				for _, t := range strikes {
					if t.After(cutoff) {
						kept = append(kept, t)
					}
				}
				kept = append(kept, now)
				agStrikes[key] = kept
				shouldBlock := len(kept) >= agStrikeThreshold
				if shouldBlock {
					blockUntil := now.Add(agStrikeBlockDuration)
					agStrikeBlocks[key] = blockUntil
					agStrikeMu.Unlock()
					// Store blocked quota so IsAntigravityModelBlocked sees it even after optimistic refresh
					agQuotaMu.Lock()
					if _, ok := agQuotaCache[p.ConnectionID]; !ok {
						agQuotaCache[p.ConnectionID] = make(map[string]AntigravityModelQuota)
					}
					agQuotaCache[p.ConnectionID][m] = AntigravityModelQuota{
						RemainingPercentage: 0,
						ResetAt:             blockUntil,
					}
					agQuotaMu.Unlock()
					log.Warn("ag_quota", "optimistic quota strike-break: 3x429 within 60s while quota>0, CACHE_BLOCK 15m", "connection", shortConn, "model", m, "blockUntil", blockUntil.Format(time.RFC3339))
					return &blockUntil
				}
				agStrikeMu.Unlock()
			}
		}
	}

	return nil
}

// ClearAntigravityStrikes clears strike history for a connection/model (called on success).
func ClearAntigravityStrikes(connectionID, model string) {
	if connectionID == "" || model == "" {
		return
	}
	agStrikeMu.Lock()
	defer agStrikeMu.Unlock()
	delete(agStrikes, connectionID+"|"+model)
	delete(agStrikeBlocks, connectionID+"|"+model)
	if canonical, exists := translator.AntigravityModelSynonyms[model]; exists {
		delete(agStrikes, connectionID+"|"+canonical)
		delete(agStrikeBlocks, connectionID+"|"+canonical)
	}
}

// ParseWeeklyQuotaSummary parses retrieveUserQuotaSummary response JSON into family quotas.
func ParseWeeklyQuotaSummary(raw []byte) map[string]AntigravityWeeklyQuota {
	var payload struct {
		Groups []struct {
			DisplayName string `json:"displayName"`
			Buckets     []struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				Disabled          bool     `json:"disabled"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
			} `json:"buckets"`
		} `json:"groups"`
		QuotaSummary *struct {
			Groups []struct {
				DisplayName string `json:"displayName"`
				Buckets     []struct {
					BucketID          string   `json:"bucketId"`
					DisplayName       string   `json:"displayName"`
					Window            string   `json:"window"`
					Disabled          bool     `json:"disabled"`
					RemainingFraction *float64 `json:"remainingFraction"`
					ResetTime         string   `json:"resetTime"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"quotaSummary"`
	}

	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}

	groups := payload.Groups
	if len(groups) == 0 && payload.QuotaSummary != nil {
		groups = payload.QuotaSummary.Groups
	}
	if len(groups) == 0 {
		return nil
	}

	result := make(map[string]AntigravityWeeklyQuota)
	for _, g := range groups {
		gName := g.DisplayName
		isArgon := strings.Contains(strings.ToLower(gName), "argon")
		isGemini := !isArgon && strings.Contains(strings.ToLower(gName), "gemini")
		isClaudeGPT := strings.Contains(strings.ToLower(gName), "claude") || strings.Contains(strings.ToLower(gName), "gpt")
		if !isArgon && !isGemini && !isClaudeGPT {
			continue
		}

		for _, b := range g.Buckets {
			// Classify weekly vs 5h-session buckets (parity with
			// decolua/9router#4209). A disabled session bucket is kept at
			// 0 (upstream marks it disabled when weekly is hit); disabled
			// weekly buckets are truly disabled and skipped.
			windowType := strings.ToLower(b.Window)
			bText := strings.ToLower(b.BucketID + " " + b.DisplayName)
			isWeekly := windowType == "weekly" || strings.Contains(bText, "weekly")
			isSession := windowType == "5h" || windowType == "daily" ||
				strings.Contains(bText, "five hour") ||
				strings.Contains(bText, "5h") ||
				strings.Contains(bText, "daily")
			if !isWeekly && !isSession {
				continue
			}
			if b.Disabled && isWeekly {
				continue
			}
			var frac float64
			if b.Disabled {
				frac = 0
			} else if b.RemainingFraction != nil {
				frac = *b.RemainingFraction
			} else {
				// null or missing: skip the bucket so the quota stays unknown
				// rather than being reported as exhausted.
				continue
			}
			if frac < 0 {
				frac = 0
			}
			if frac > 1 {
				frac = 1
			}
			total := 1000
			remaining := int(math.Round(float64(total) * frac))
			used := total - remaining
			if used < 0 {
				used = 0
			}

			var resetAt time.Time
			if b.ResetTime != "" {
				if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
					resetAt = t.UTC()
				}
			}

			key := "gemini_weekly"
			dName := "Gemini (Weekly)"
			if isArgon {
				key = "gemini_argon_weekly"
				dName = "Gemini 4 Argon (Weekly)"
			} else if isClaudeGPT {
				key = "claude_gpt_weekly"
				dName = "Claude & GPT (Weekly)"
			}
			if !isWeekly {
				if isArgon {
					key = "gemini_argon_session"
					dName = "Gemini 4 Argon (5h)"
				} else if strings.HasPrefix(key, "gemini") {
					key = "gemini_session"
					dName = "Gemini (5h)"
				} else {
					key = "claude_gpt_session"
					dName = "Claude & GPT (5h)"
				}
			}

			// First matching bucket per type wins (no break: one group can
			// yield both a weekly and a session bucket).
			if _, exists := result[key]; !exists {
				entry := AntigravityWeeklyQuota{
					Used:                used,
					Total:               total,
					RemainingPercentage: frac * 100,
					ResetAt:             resetAt,
					DisplayName:         dName,
				}
				result[key] = entry
				switch key {
				case "gemini_argon_weekly":
					result["argon_weekly"] = entry
				case "gemini_argon_session":
					result["argon_session"] = entry
				}
			}
		}
	}
	return result
}

// FetchAntigravityWeeklyQuota fetches the weekly quota summary from Google's retrieveUserQuotaSummary endpoint.
func FetchAntigravityWeeklyQuota(ctx context.Context, client *http.Client, accessToken, projectID string) (map[string]AntigravityWeeklyQuota, error) {
	cacheKey := accessToken + "::" + projectID
	now := time.Now().UTC()

	agWeeklyMu.RLock()
	cached, ok := agWeeklyCache[cacheKey]
	cachedAt := agWeeklyAt[cacheKey]
	agWeeklyMu.RUnlock()
	if ok {
		if now.Sub(cachedAt) < agWeeklyTTL {
			return cached, nil
		}
		// Lazy eviction: token-rotated keys must not accumulate forever
		// (OAuth tokens refresh hourly, minting a fresh key each time).
		agWeeklyMu.Lock()
		if at, ok := agWeeklyAt[cacheKey]; ok && at.Equal(cachedAt) {
			delete(agWeeklyCache, cacheKey)
			delete(agWeeklyAt, cacheKey)
		}
		agWeeklyMu.Unlock()
	}

	url := antigravityQuotaBaseURL + "/v1internal:retrieveUserQuotaSummary"
	reqBody := map[string]any{}
	if projectID != "" {
		reqBody["project"] = projectID
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", providers.AntigravityCLIUserAgent)
	req.Header.Set("X-Client-Name", "antigravity")
	req.Header.Set("X-Client-Version", providers.AntigravityCLIVersion)

	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("retrieveUserQuotaSummary returned %d", resp.StatusCode)
	}

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}

	res := ParseWeeklyQuotaSummary(respBytes)
	if len(res) > 0 {
		agWeeklyMu.Lock()
		agWeeklyCache[cacheKey] = res
		agWeeklyAt[cacheKey] = now
		// Opportunistic sweep: drop entries older than 2x TTL so dead
		// token keys drain without a dedicated goroutine.
		cutoff := now.Add(-2 * agWeeklyTTL)
		for k, at := range agWeeklyAt {
			if at.Before(cutoff) {
				delete(agWeeklyCache, k)
				delete(agWeeklyAt, k)
			}
		}
		agWeeklyMu.Unlock()
	}
	return res, nil
}
