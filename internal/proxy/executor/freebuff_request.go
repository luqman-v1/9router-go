package executor

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/proxy"
	"github.com/google/uuid"
)

func newModelLockedError(w http.ResponseWriter, currentModel, requestedModel string) *proxy.UpstreamError {
	errMsg := fmt.Sprintf(`Freebuff session is locked to "%s" — it cannot serve %s. Use "%s" or wait for the session to expire (~1h).`, currentModel, requestedModel, currentModel)
	errBody, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message":      errMsg,
			"type":         "model_locked",
			"code":         "model_locked",
			"currentModel": currentModel,
		},
	})
	if w != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write(errBody)
	}
	return &proxy.UpstreamError{
		StatusCode: http.StatusConflict,
		Body:       errBody,
	}
}

// freebuffCountryRefusal reports whether an upstream refusal is about the
// caller's region rather than their credential or their model.
//
// Freebuff still admits a session for a blocked region, so this only ever shows
// up on the turn — and as a bare 403 beside the model_locked handling it reads
// like a bad token, which sends the user to re-authenticate for nothing.
func freebuffCountryRefusal(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, marker := range []string{
		"country_blocked",
		"country_not_allowed",
		"country not allowed",
		"not available in your country",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// freebuffThirdPartyRefusal reports the anti-abuse answer Freebuff now gives
// anything that is not its own CLI, Desktop app or site. Upstream counts each
// such attempt as a strike against the account (five suspend it), so the answer
// is terminal here: it is surfaced, never retried.
func freebuffThirdPartyRefusal(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, marker := range []string{"third_party_client_warning", "third-party client"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// newThirdPartyClientError reports that Freebuff refuses this client on
// anti-abuse grounds and records the attempt against the account.
func newThirdPartyClientError(w http.ResponseWriter, strikes, limit int) *proxy.UpstreamError {
	msg := "Freebuff refuses third-party clients: its free mode only serves the official Freebuff CLI, Freebuff Desktop and freebuff.com."
	if strikes > 0 {
		msg += fmt.Sprintf(" This attempt was recorded as strike %d", strikes)
		if limit > 0 {
			msg += fmt.Sprintf(" of %d", limit)
		}
		msg += " against the account."
	}
	msg += " 9router stops here rather than retrying."
	errBody, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "third_party_client_warning",
			"code":    "third_party_client_warning",
			"strikes": strikes,
		},
	})
	if w != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(errBody)
	}
	return &proxy.UpstreamError{
		StatusCode: http.StatusForbidden,
		Body:       errBody,
	}
}

// newCountryBlockedError reports that Freebuff refuses this region.
func newCountryBlockedError(w http.ResponseWriter, countryCode, reason string) *proxy.UpstreamError {
	msg := "Freebuff refuses this region for this account."
	if reason != "" {
		msg += " Reason: " + reason + "."
	}
	if countryCode != "" {
		msg += " Detected country: " + countryCode + "."
	}
	msg += " Route through another region or use a different account."

	errBody, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message":     msg,
			"type":        "country_blocked",
			"code":        "country_blocked",
			"countryCode": countryCode,
			"blockReason": reason,
		},
	})
	if w != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(errBody)
	}
	return &proxy.UpstreamError{
		StatusCode: http.StatusForbidden,
		Body:       errBody,
	}
}

func requestFreebuffSession(ctx context.Context, client *http.Client, baseURL, token, model string, headers map[string]string) (*freebuffSession, error) {
	return requestFreebuffSessionWithStore(ctx, nil, client, baseURL, token, model, headers)
}

// requestFreebuffSessionWithStore admits exactly one session per token+model
// across all processes sharing the lease store:
//
//  1. Re-read the lease inside the claim mutex: a sibling process may have
//     admitted while we waited — then follow its instanceId, POST nothing.
//  2. Otherwise POST one admission, then Acquire the lease. Losing the
//     acquire race means a sibling won concurrently: drop our admission?
//     No — the server keeps the LAST admitted instance, so the loser must
//     re-read and follow the winner instead of using its own instanceId.
//  3. With a nil store the lease steps are skipped (single-process mode).
func requestFreebuffSessionWithStore(ctx context.Context, store LeaseStore, client *http.Client, baseURL, token, model string, headers map[string]string) (*freebuffSession, error) {
	if store != nil {
		freebuffClaimMu.Lock()
		defer freebuffClaimMu.Unlock()
		if sess, ok := getFreebuffSessionWithStore(store, token, model); ok {
			return sess, nil
		}
	}
	sess, err := postFreebuffSession(ctx, client, baseURL, token, model, headers)
	if err != nil {
		return nil, err
	}
	setFreebuffSession(token, model, sess)
	if store != nil {
		held, aerr := store.AcquireLease(freebuffLeaseScope, freebuffLeaseKey(token, model), sess.InstanceID, leaseTTLFor(sess.ExpiresAt))
		if aerr == nil && !held {
			// Lost the race: a sibling admitted concurrently and the
			// server honors the latest admission. Follow the winner.
			if winner, ok := getFreebuffSessionWithStore(store, token, model); ok {
				return winner, nil
			}
		}
	}
	return sess, nil
}

// newFreebuffInstanceID mints the id an admission carries: the CLI builds
// `cli:` + a uuid v4 per attempt, and the server binds the purchase to it.
func newFreebuffInstanceID() string {
	return freebuffInstancePrefix + uuid.NewString()
}

func postFreebuffSession(ctx context.Context, client *http.Client, baseURL, token, model string, headers map[string]string) (*freebuffSession, error) {
	origin := freebuffOrigin(baseURL)
	reqURL := origin + freebuffAdmissionPath

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create freebuff session request: %w", err)
	}
	// The instance id is minted here rather than read out of the response: the
	// admission call is what binds the purchase, and it refuses a multi-session
	// POST that arrives without one. The attempt header carries the bare uuid —
	// the server rejects the prefixed form with invalid_attempt_id — while the
	// instance header carries the whole `cli:`-tagged id.
	instanceID := newFreebuffInstanceID()
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", freebuffCLIUserAgent)
	req.Header.Set(freebuffClientVersionHeader, freebuffCLIVersion)
	// The CLI tags itself as the CLI and ships its environment fingerprint and
	// timezone on the admission call, which is the first request upstream sees
	// for an account.
	applyFreebuffIdentityHeaders(req)
	req.Header.Set(freebuffInstanceHeader, instanceID)
	req.Header.Set(freebuffDesktopAttemptHeader, strings.TrimPrefix(instanceID, freebuffInstancePrefix))
	req.Header.Set("x-freebuff-model", model)
	req.Header.Set("x-freebuff-wallet-spend-limit", "session")
	req.Header.Set("x-freebuff-multi-session", "1")
	req.Header.Set("x-freebuff-purchase-continuity", "1")
	// Operator Custom Headers last, so an override wins over the CLI defaults
	// above. The admission call is the first request Freebuff sees, so a header
	// that only reached the chat request was useless.
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := DoFreebuffHTTP(ctx, client, req)
	if err != nil {
		return nil, fmt.Errorf("freebuff session request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return nil, fmt.Errorf("read freebuff session response: %w", err)
	}

	var data struct {
		Status             string `json:"status"`
		InstanceID         string `json:"instanceId"`
		ExpiresAt          string `json:"expiresAt"`
		CurrentModel       string `json:"currentModel"`
		RequestedModel     string `json:"requestedModel"`
		Message            string `json:"message"`
		Error              string `json:"error"`
		CountryCode        string `json:"countryCode"`
		CountryBlockReason string `json:"countryBlockReason"`
		Strikes            int    `json:"strikes"`
		StrikeLimit        int    `json:"strikeLimit"`
	}
	_ = json.Unmarshal(respBytes, &data)

	// Handle model_locked response
	if data.Status == "model_locked" || data.Error == "model_locked" || (resp.StatusCode == http.StatusConflict && (data.CurrentModel != "" || strings.Contains(string(respBytes), "model_locked"))) {
		currentModel := data.CurrentModel
		requestedModel := data.RequestedModel
		if requestedModel == "" {
			requestedModel = model
		}

		// If requestedModel matches currentModel and instanceId is present, accept session!
		if requestedModel == currentModel && data.InstanceID != "" {
			expiresAt := time.Now().Add(freebuffSessionTTL)
			if data.ExpiresAt != "" {
				if t, err := time.Parse(time.RFC3339, data.ExpiresAt); err == nil {
					expiresAt = t
				}
			}
			return &freebuffSession{
				InstanceID: data.InstanceID,
				ExpiresAt:  expiresAt,
			}, nil
		}

		return nil, newModelLockedError(nil, currentModel, model)
	}

	if freebuffThirdPartyRefusal(respBytes) {
		return nil, newThirdPartyClientError(nil, data.Strikes, data.StrikeLimit)
	}
	if resp.StatusCode != http.StatusOK {
		// Only a refusal counts here: a successful admission also carries
		// countryBlockReason, and failing on that would break every turn.
		if freebuffCountryRefusal(respBytes) {
			return nil, newCountryBlockedError(nil, data.CountryCode, data.CountryBlockReason)
		}
		return nil, &proxy.UpstreamError{
			StatusCode: resp.StatusCode,
			Body:       respBytes,
		}
	}

	if data.InstanceID == "" {
		return nil, errors.New("freebuff session returned empty instanceId")
	}

	expiresAt := time.Now().Add(freebuffSessionTTL)
	if data.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, data.ExpiresAt); err == nil {
			expiresAt = t
		}
	}

	return &freebuffSession{
		InstanceID: data.InstanceID,
		ExpiresAt:  expiresAt,
	}, nil
}
