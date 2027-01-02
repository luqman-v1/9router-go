package chat

import (
	json "9router/proxy/internal/fastjson"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/quota"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"time"
)

// RefreshAntigravityQuota fetches live quota for a connection from v1internal:fetchAvailableModels.
func RefreshAntigravityQuota(ctx context.Context, client *http.Client, connectionID, accessToken, projectID string) (map[string]AntigravityModelQuota, error) {
	if connectionID == "" || accessToken == "" {
		return nil, fmt.Errorf("missing connectionID or accessToken")
	}

	now := time.Now().UTC()

	// In-flight refresh coalescing
	agInflightMu.Lock()
	if ch, ok := agInflight[connectionID]; ok {
		agInflightMu.Unlock()
		// Wait for existing in-flight call to finish
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		agQuotaMu.RLock()
		res := maps.Clone(agQuotaCache[connectionID])
		agQuotaMu.RUnlock()
		return res, nil
	}

	// Check 30s throttle
	agQuotaMu.RLock()
	lastRef := agLastRefreshAt[connectionID]
	cached := maps.Clone(agQuotaCache[connectionID])
	agQuotaMu.RUnlock()

	if now.Sub(lastRef) < MinAntigravityQuotaRefreshInterval && cached != nil {
		agInflightMu.Unlock()
		return cached, nil
	}

	barrier := make(chan struct{})
	agInflight[connectionID] = barrier
	agInflightMu.Unlock()

	defer func() {
		agInflightMu.Lock()
		delete(agInflight, connectionID)
		close(barrier)
		agInflightMu.Unlock()
	}()

	agQuotaMu.Lock()
	agLastRefreshAt[connectionID] = now
	agQuotaMu.Unlock()

	quotaURL := antigravityQuotaBaseURL + "/v1internal:fetchAvailableModels"

	reqBodyMap := map[string]any{}
	if projectID != "" {
		reqBodyMap["project"] = projectID
	}
	bodyBytes, _ := json.Marshal(reqBodyMap)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, quotaURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create quota request: %w", err)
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
		log.Warn("ag_quota", "refresh failed", "connection", connectionID[:min(8, len(connectionID))], "error", err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		log.Warn("ag_quota", "quota API auth error", "connection", connectionID[:min(8, len(connectionID))], "status", resp.StatusCode)
		return nil, nil
	}

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		log.Warn("ag_quota", "quota API non-200", "connection", connectionID[:min(8, len(connectionID))], "status", resp.StatusCode, "body", string(respBody))
		return nil, fmt.Errorf("quota API returned status %d", resp.StatusCode)
	}

	var data struct {
		Models map[string]struct {
			IsInternal bool `json:"isInternal"`
			QuotaInfo  *struct {
				RemainingFraction float64 `json:"remainingFraction"`
				ResetTime         string  `json:"resetTime"`
			} `json:"quotaInfo"`
		} `json:"models"`
	}

	if err := json.UnmarshalRead(resp.Body, &data); err != nil {
		return nil, fmt.Errorf("decode quota response: %w", err)
	}

	quotas := make(map[string]AntigravityModelQuota)
	for modelKey, modelData := range data.Models {
		if modelData.QuotaInfo == nil || modelData.IsInternal {
			continue
		}
		var resetAt time.Time
		if modelData.QuotaInfo.ResetTime != "" {
			if t, err := time.Parse(time.RFC3339, modelData.QuotaInfo.ResetTime); err == nil {
				resetAt = t.UTC()
			}
		}
		quotas[modelKey] = AntigravityModelQuota{
			RemainingPercentage: modelData.QuotaInfo.RemainingFraction * 100,
			ResetAt:             resetAt,
		}
	}

	// If no model quotas found (e.g. Free-tier accounts have weekly quotas only),
	// best-effort fetch weekly quota summary (parity with Next.js open-sse/services/usage/google.js #3892)
	if len(quotas) == 0 {
		if weekly, err := FetchAntigravityWeeklyQuota(ctx, client, accessToken, projectID); err == nil && len(weekly) > 0 {
			for k, wq := range weekly {
				quotas[k] = AntigravityModelQuota{
					RemainingPercentage: wq.RemainingPercentage,
					ResetAt:             wq.ResetAt,
				}
			}
		}
	}

	// Burn-rate observations ride the parse (issue #2680): the remaining
	// percentages are already in hand, so the estimator costs one map update
	// per model. The synthetic strike blocks re-asserted below are not
	// telemetry and must not read as a burn spike.
	for modelKey, q := range quotas {
		quota.Observe(connectionID+"/"+modelKey, q.RemainingPercentage, q.ResetAt, now)
	}

	// Re-assert active strike blocks so optimistic quota cannot resurrect blocked pair
	quotas = applyActiveStrikeBlocks(connectionID, quotas)

	// Roster-authoritative: the discovery RPC lists what this account is
	// actually served; bundled rows absent from it are dropped from the
	// cache so routing never sends a request Cloud Code will 404.
	roster := make(map[string]struct{}, len(data.Models))
	for modelKey := range data.Models {
		roster[modelKey] = struct{}{}
	}
	if len(roster) > 0 {
		agRosterMu.Lock()
		agRosterCache[connectionID] = roster
		agRosterMu.Unlock()
	}

	agQuotaMu.Lock()
	agQuotaCache[connectionID] = quotas
	out := maps.Clone(quotas)
	agQuotaMu.Unlock()

	return out, nil
}
