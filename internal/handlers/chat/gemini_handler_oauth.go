package chat

import (
	"9router/proxy/internal/log"
	"context"
	json "encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/oauth"
)

type oauthTokenResult struct {
	token     string
	projectID string
	// passthrough marks a result carrying no new token — the connection was
	// healthy or unreadable. A waiter sharing the leader's flight must keep
	// its own token rather than adopting the leader's.
	passthrough bool
}

type oauthConnectionProbe struct {
	AccessToken  string  `json:"accessToken"`
	RefreshToken string  `json:"refreshToken"`
	ExpiresAt    string  `json:"expiresAt"`
	ProjectID    string  `json:"projectId"`
	APIKey       *string `json:"apiKey"`
}

func probeOAuthConnection(raw string) (*oauthConnectionProbe, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed[0] != '{' {
		return nil, false
	}
	var probe oauthConnectionProbe
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return nil, false
	}
	return &probe, true
}

func (p *oauthConnectionProbe) oauthConnectionData() *providers.OAuthConnectionData {
	return &providers.OAuthConnectionData{
		AccessToken:  p.AccessToken,
		RefreshToken: p.RefreshToken,
		ExpiresAt:    p.ExpiresAt,
		ProjectID:    p.ProjectID,
	}
}

// RefreshOAuthTokenIfExpired checks and refreshes OAuth token for any provider with refreshToken.
func (h *ChatHandler) RefreshOAuthTokenIfExpired(connectionID, currentToken string) (string, string, error) {
	return h.refreshOAuthTokenIfExpired(connectionID, currentToken)
}

// ForceRefreshOAuthToken refreshes unconditionally, for a media lane whose
// upstream answered 401 on a token the lazy check considered valid.
func (h *ChatHandler) ForceRefreshOAuthToken(connectionID string) (string, string, error) {
	return h.forceRefreshOAuthToken(connectionID)
}

func (h *ChatHandler) refreshOAuthTokenIfExpired(connectionID, currentToken string) (string, string, error) {
	if connectionID == "" {
		return currentToken, "", nil
	}
	if h.Repo == nil || h.Repo.RawDB() == nil {
		return currentToken, "", nil
	}

	// The per-connection slot serialises the whole read → refresh → persist
	// sequence, so N concurrent callers produce exactly one exchange. A caller
	// that queued learns from the slot state that the winner already refreshed
	// and adopts the fresh token instead of issuing a second exchange with the
	// same single-use refresh token.
	//
	// The iFlow/Kiro special case (caller's apiKey must not be replaced by the
	// stored accessToken) is handled inside refreshOAuthLocked: when no
	// refresh turns out to be needed the passthrough flag keeps the caller's
	// own credential, and on failure each caller keeps the token it arrived
	// with.
	projectID := ""
	outcome := oauth.RunRefresh(connectionID,
		func() (bool, error) {
			needs, pid, rerr := h.oauthRefreshNeeded(connectionID)
			projectID = pid
			return needs, rerr
		},
		func() (string, error) {
			res, rerr := h.refreshOAuthLocked(connectionID, currentToken)
			if rerr != nil {
				return "", rerr
			}
			if res.passthrough {
				return "", nil
			}
			return res.token, nil
		},
	)
	if outcome.Err != nil {
		// A failed refresh is not a reason to hand one caller's credential to
		// another: each caller keeps the token it arrived with.
		return currentToken, projectID, outcome.Err
	}
	if outcome.Token != "" {
		return outcome.Token, projectID, nil
	}
	// RunRefresh returned empty token because needsFn reported false inside
	// the lock. That happens in two distinct situations:
	//
	//   1. The winner refreshed while we queued — the DB now holds a fresh
	//      token that differs from the one this caller arrived with, so the
	//      caller must adopt it. Returning the caller's own stale token here
	//      is the "33/33 active but nothing connects" bug in miniature.
	//   2. The token was already valid when the caller arrived — iFlow and
	//      Kiro store an HMAC platform key in apiKey and sign requests with
	//      it, so substituting the stored accessToken would sign every
	//      healthy connection with the wrong secret.
	//
	// The two are told apart by comparing the stored accessToken against the
	// caller's own credential: a difference means someone refreshed while we
	// queued, an identical value means the caller already holds the current
	// credential.
	// The two are told apart by comparing the stored accessToken against the
	// caller's own credential: a difference means someone refreshed while we
	// queued, an identical value means the caller already holds the current
	// credential.
	//
	// iFlow and Kiro are the exception that makes the comparison necessary
	// rather than merely an optimisation: they store an HMAC platform key in
	// apiKey and sign requests with it, so a caller whose own credential is
	// NOT the stored accessToken must never have it substituted. Those
	// providers are excluded by checking whether the caller's token is the
	// stored accessToken before adopting anything.
	stored, _, readErr := h.oauthRefreshNeeded(connectionID)
	if readErr == nil && !stored {
		if conn, getErr := h.Repo.GetProviderConnectionByID(connectionID); getErr == nil && conn != nil {
			var at string
			var hasStoredAPIKey bool
			if probe, ok := probeOAuthConnection(conn.Data); ok {
				at = probe.AccessToken
				hasStoredAPIKey = probe.APIKey != nil
			} else {
				var connMap map[string]any
				if json.Unmarshal([]byte(conn.Data), &connMap) == nil {
					at, _ = connMap["accessToken"].(string)
					_, hasStoredAPIKey = connMap["apiKey"].(string)
				}
			}
			// Adopt the stored token only when it differs from the
			// caller's own credential AND the caller's credential is not
			// an apiKey-style secret (iFlow/Kiro). A caller that arrived
			// with the stored accessToken already holds the current
			// credential and keeps it.
			if at != "" && at != currentToken && currentToken != "" {
				// The caller arrived with a credential that is neither
				// the stored accessToken nor an apiKey. That is the
				// iFlow/Kiro shape: keep the caller's own secret.
				if !hasStoredAPIKey {
					return at, projectID, nil
				}
			}
		}
	}
	// No exchange happened and the caller already holds the current
	// credential (or the DB read failed): the caller keeps its own token.
	return currentToken, projectID, nil
}

// oauthRefreshNeeded reports whether the stored connection's token is expired
// and a refresher exists for its provider. It also returns the project id the
// connection carries, so a caller that skips the refresh still propagates it.
func (h *ChatHandler) oauthRefreshNeeded(connectionID string) (needs bool, projectID string, err error) {
	conn, getErr := h.Repo.GetProviderConnectionByID(connectionID)
	if getErr != nil || conn == nil {
		return false, "", nil
	}
	provider := conn.Provider
	rawData := conn.Data
	var oauthData *providers.OAuthConnectionData
	if probe, ok := probeOAuthConnection(rawData); ok {
		oauthData = probe.oauthConnectionData()
	} else {
		var connMap map[string]any
		if jsonErr := json.Unmarshal([]byte(rawData), &connMap); jsonErr != nil {
			return false, "", nil
		}
		oauthData = providers.ParseOAuthConnection(connMap)
	}
	if oauthData == nil {
		return false, "", nil
	}
	projectID = oauthData.ProjectID
	if oauthData.RefreshToken == "" || !oauthData.IsExpired() {
		return false, projectID, nil
	}
	if oauth.Get(provider) == nil {
		return false, projectID, nil
	}
	return true, projectID, nil
}

// refreshOAuthLocked performs the exchange and persists the result. The caller
// must hold the connection's refresh lock.
func (h *ChatHandler) refreshOAuthLocked(connectionID, currentToken string) (oauthTokenResult, error) {
	conn, getErr := h.Repo.GetProviderConnectionByID(connectionID)
	if getErr != nil || conn == nil {
		return oauthTokenResult{token: currentToken, passthrough: true}, nil
	}
	provider := conn.Provider
	rawData := conn.Data
	var connMap map[string]any
	if err := json.Unmarshal([]byte(rawData), &connMap); err != nil {
		return oauthTokenResult{token: currentToken, passthrough: true}, nil
	}
	oauthData := providers.ParseOAuthConnection(connMap)
	if oauthData == nil || oauthData.RefreshToken == "" {
		return oauthTokenResult{token: currentToken, passthrough: true}, nil
	}
	projectID := oauthData.ProjectID

	log.Info("oauth", "token expired, refreshing", "provider", provider, "project", projectID)
	var connPSD map[string]any
	if raw, ok := connMap["providerSpecificData"].(map[string]any); ok {
		connPSD = raw
	}
	refreshResult, err := oauth.Refresh(context.Background(), &oauth.Params{
		Client:               h.Client,
		Provider:             provider,
		RefreshToken:         oauthData.RefreshToken,
		AccessToken:          currentToken,
		ProviderSpecificData: oauth.StringMap(connPSD),
	})
	if err != nil {
		h.parkRejectedOAuthAccount(connectionID, err)
		return oauthTokenResult{token: currentToken, projectID: projectID, passthrough: true},
			fmt.Errorf("OAuth refresh for %s: %w", provider, err)
	}
	if refreshResult == nil {
		log.Error("oauth", "refresh returned no result", "provider", provider, "connection", connectionID)
		return oauthTokenResult{token: currentToken, projectID: projectID, passthrough: true},
			fmt.Errorf("OAuth refresh for %s: refresher returned no token", provider)
	}
	update := oauth.BuildConnectionUpdate(refreshResult)
	var existing map[string]any
	if err := json.Unmarshal([]byte(rawData), &existing); err != nil {
		log.Error("oauth", "unmarshal connection data failed", "conn", connectionID, "error", err)
		existing = make(map[string]any)
	}
	prevAccess, _ := existing["accessToken"].(string)
	oauth.SyncMirroredAPIKey(existing, provider, prevAccess, refreshResult.AccessToken)
	for k, v := range update {
		existing[k] = v
	}
	if refreshResult.ProjectID != "" {
		existing["projectId"] = refreshResult.ProjectID
	}
	mergedJSON, err := json.Marshal(existing)
	if err != nil {
		log.Error("oauth", "marshal connection data failed", "conn", connectionID, "error", err)
	} else if uerr := h.Repo.UpdateConnectionData(context.Background(), connectionID, string(mergedJSON)); uerr != nil {
		log.Error("oauth", "persist connection data failed", "conn", connectionID, "error", uerr)
	}
	newPID := projectID
	if refreshResult.ProjectID != "" {
		newPID = refreshResult.ProjectID
	}
	log.Info("oauth", "token refreshed", "provider", provider, "project", newPID)
	h.clearOAuthAccountPark(connectionID)
	closeAntigravityState(connectionID)
	return oauthTokenResult{token: refreshResult.AccessToken, projectID: newPID}, nil
}

// forceRefreshOAuthToken unconditionally refreshes the OAuth token for a connection ID.
func (h *ChatHandler) forceRefreshOAuthToken(connectionID string) (string, string, error) {
	if connectionID == "" {
		return "", "", nil
	}
	if h.Repo == nil || h.Repo.RawDB() == nil {
		return "", "", fmt.Errorf("no database repository available")
	}

	// The same per-connection lock the lazy path uses: a forced refresh must
	// not race an in-flight lazy one on the same single-use refresh token.
	var forced oauthTokenResult
	err := oauth.WithRefreshLock(connectionID, func() error {
		res, ferr := h.forceRefreshLocked(connectionID)
		forced = res
		return ferr
	})
	if err != nil {
		return "", "", err
	}
	return forced.token, forced.projectID, nil
}

// forceRefreshLocked is the body of a forced refresh, run while the caller
// holds the connection's refresh lock.
func (h *ChatHandler) forceRefreshLocked(connectionID string) (oauthTokenResult, error) {
	conn, err := h.Repo.GetProviderConnectionByID(connectionID)
	if err != nil {
		return oauthTokenResult{}, err
	}
	if conn == nil {
		return oauthTokenResult{}, fmt.Errorf("connection not found: %s", connectionID)
	}
	provider := conn.Provider
	rawData := conn.Data

	var connMap map[string]any
	if err := json.Unmarshal([]byte(rawData), &connMap); err != nil {
		return oauthTokenResult{}, err
	}

	oauthData := providers.ParseOAuthConnection(connMap)
	if oauthData == nil || oauthData.RefreshToken == "" {
		return oauthTokenResult{}, fmt.Errorf("no refresh token available")
	}

	// Use global OAuth refresh with deduplication and caching
	log.Info("oauth", "force refresh via global dedup", "provider", provider)
	var forcePSD map[string]any
	if raw, ok := connMap["providerSpecificData"].(map[string]any); ok {
		forcePSD = raw
	}
	result, err := oauth.Refresh(context.Background(), &oauth.Params{
		Client:               h.Client,
		Provider:             provider,
		RefreshToken:         oauthData.RefreshToken,
		Force:                true,
		ProviderSpecificData: oauth.StringMap(forcePSD),
	})
	if err == nil && result != nil {
		var existing map[string]any
		if err := json.Unmarshal([]byte(rawData), &existing); err != nil {
			log.Error("oauth", "unmarshal conn data failed", "conn", connectionID, "error", err)
			existing = make(map[string]any)
		}
		prevAccess, _ := existing["accessToken"].(string)
		oauth.SyncMirroredAPIKey(existing, provider, prevAccess, result.AccessToken)
		existing["accessToken"] = result.AccessToken
		if result.RefreshToken != "" {
			existing["refreshToken"] = result.RefreshToken
		}
		if result.ProjectID != "" {
			existing["projectId"] = result.ProjectID
		}
		existing["expiresAt"] = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second).Format(time.RFC3339)
		mergedJSON, err := json.Marshal(existing)
		if err != nil {
			log.Error("oauth", "marshal conn data failed", "conn", connectionID, "error", err)
		} else if uerr := h.Repo.UpdateConnectionData(context.Background(), connectionID, string(mergedJSON)); uerr != nil {
			log.Error("oauth", "persist connection data failed", "conn", connectionID, "error", uerr)
		}
		newPID := oauthData.ProjectID
		if result.ProjectID != "" {
			newPID = result.ProjectID
		}
		h.clearOAuthAccountPark(connectionID)
		return oauthTokenResult{token: result.AccessToken, projectID: newPID}, nil
	}
	if err != nil {
		if h.parkRejectedOAuthAccount(connectionID, err) {
			return oauthTokenResult{}, fmt.Errorf("OAuth refresh for %s: %w", provider, err)
		}
		log.Warn("oauth", "custom refresh failed, trying standard", "provider", provider, "conn", connectionID, "error", err)
	}

	// Fall back to standard OAuth2
	cfg, ok := providers.KnownOAuthConfigs[provider]
	if !ok {
		return oauthTokenResult{}, fmt.Errorf("no OAuth config for %s", provider)
	}

	log.Info("oauth", "force refresh (standard)", "provider", provider)
	tokenResp, err := providers.RefreshToken(cfg, oauthData.RefreshToken)
	if err != nil {
		h.parkRejectedOAuthAccount(connectionID, err)
		return oauthTokenResult{}, fmt.Errorf("OAuth refresh for %s: %w", provider, err)
	}

	update := tokenResp.BuildConnectionUpdate()
	var existing map[string]any
	if err := json.Unmarshal([]byte(rawData), &existing); err != nil {
		log.Error("oauth", "unmarshal conn data failed", "conn", connectionID, "error", err)
		existing = make(map[string]any)
	}
	prevAccess, _ := existing["accessToken"].(string)
	oauth.SyncMirroredAPIKey(existing, provider, prevAccess, tokenResp.AccessToken)
	for k, v := range update {
		existing[k] = v
	}
	mergedJSON, err := json.Marshal(existing)
	if err != nil {
		log.Error("oauth", "marshal conn data failed", "conn", connectionID, "error", err)
	} else if uerr := h.Repo.UpdateConnectionData(context.Background(), connectionID, string(mergedJSON)); uerr != nil {
		log.Error("oauth", "persist connection data failed", "conn", connectionID, "error", uerr)
	}

	h.clearOAuthAccountPark(connectionID)

	pid := ""
	if v, ok := existing["projectId"].(string); ok {
		pid = v
	}
	log.Info("oauth", "token refreshed", "provider", provider, "project", pid)
	return oauthTokenResult{token: tokenResp.AccessToken, projectID: pid}, nil
}
