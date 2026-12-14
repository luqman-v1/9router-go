package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"9router/proxy/internal/autoclawcheckin"
	"9router/proxy/internal/config"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy/oauth"
)

// AutoClaw daily sign-in (每日签到), ported from the installed desktop client
// (v2.7.1): jEt.readToday GETs the card at /asset-operation/api/v1/checkin/card
// and jEt.claim POSTs /asset-operation/api/v1/checkin/claim with a fresh
// client_request_id, then re-reads the card. The renderer's auto-popup fires
// that claim with no click when the experiment group resolves to "on_login"
// (group C) and the card is unclaimed — which is why opening the app grants
// the daily credits by itself. Dlo.claim separately POSTs
// /userapi/v1/user-info on every login transition; the desktop client fires
// it from the account subscribe, so this port fires it best-effort on each
// tick too: it is the trigger for the server-side daily grant on accounts
// the card flow does not cover, and a refusal here never fails the check-in.
//
// Both calls ride the same signed identity_gateway envelope as the wallet
// reads (autoclawHeaders) plus the client's X-Request-ID per call. A 401/403
// spends one guarded refresh — persisted the way the chat executor persists
// it (apiKey triple + refreshToken + accessToken together, so the next chat
// turn and the next quota read both spend the rotated pair) — and the
// account is asked once more, the shape MiniMax Code's check-in uses.

const (
	autoclawCheckinCardPath  = "/asset-operation/api/v1/checkin/card"
	autoclawCheckinClaimPath = "/asset-operation/api/v1/checkin/claim"
	autoclawUserInfoPath     = "/userapi/v1/user-info"
	autoclawCodeUnauth       = 41004
	autoclawCodeNotEligible  = 650301
	autoclawCodeProcessing   = 650302
	autoclawCodeIdentity     = 650303
	autoclawCodeAlreadyClaim = 650304
)

// CheckAutoClaw claims one AutoClaw account's daily sign-in credits for the
// operator-triggered manual claim (Quota Tracker button). The signed account
// call and credential refresh live here; the outcome types and ledger live in
// internal/autoclawcheckin.
func (h *DashboardHandler) CheckAutoClaw(ctx context.Context, a autoclawcheckin.Account) autoclawcheckin.Result {
	now := time.Now()
	failed := func(msg string) autoclawcheckin.Result {
		return autoclawcheckin.Result{
			Outcome: autoclawcheckin.OutcomeFailed, Message: msg,
			Provider: a.Provider, Account: a.Name, AccountID: a.ID, CheckedAt: now,
		}
	}
	if strings.TrimSpace(a.Token) == "" {
		return failed("not signed in")
	}

	attempt := func(access string) (autoclawcheckin.Result, int, error) {
		return h.autoclawCheckinAttempt(ctx, a, access)
	}

	out, status, err := attempt(a.Token)
	if err != nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		newToken, refreshErr := h.refreshAutoClawCheckinToken(ctx, a)
		if newToken != "" {
			// The retry's status decided nothing further: only its error
			// (or parsed outcome) reaches the caller.
			out, _, err = attempt(newToken)
		} else if refreshErr != nil {
			err = refreshErr
		}
	}
	if err != nil {
		return failed(err.Error())
	}
	out.Provider, out.Account, out.AccountID, out.CheckedAt = a.Provider, a.Name, a.ID, now
	return out
}

// autoclawCheckinAttempt runs one full pass for an access token: best-effort
// user-info trigger, card read, claim when claimable, card re-read. The
// returned status is the HTTP status that decided a refresh retry.
func (h *DashboardHandler) autoclawCheckinAttempt(ctx context.Context, a autoclawcheckin.Account, access string) (autoclawcheckin.Result, int, error) {
	appKey := a.AppKey
	if strings.TrimSpace(appKey) == "" {
		appKey = autoclawAppKey
	}
	headers := func(reqID string) map[string]string {
		h := autoclawHeaders(access, appKey)
		h["X-Request-ID"] = reqID
		return h
	}

	// The login-trigger grant. Fire-and-forget exactly as the desktop client
	// does (it catches and returns true); a dead token still fails the card
	// read below with the status that drives the refresh retry.
	if a.DeviceID != "" {
		_, _, _ = usagePost(ctx, autoclawUsageOrigin+autoclawUserInfoPath, map[string]any{
			"source_id": autoclawSourceID,
			"device_id": a.DeviceID,
		}, autoclawHeaders(access, appKey))
	}

	card, status, err := h.autoclawReadCard(ctx, headers(autoclawRequestID()))
	if err != nil {
		return autoclawcheckin.Result{}, status, err
	}
	if card == nil {
		return autoclawcheckin.Result{Outcome: autoclawcheckin.OutcomeInactive}, status, nil
	}
	switch card.ClaimStatus {
	case "claimed":
		return autoclawcheckin.Result{Outcome: autoclawcheckin.OutcomeDone, Credit: card.ClaimedAmount}, status, nil
	case "processing":
		// The desktop renderer retries a processing claim once after a short
		// wait; the loop's next tick is the retry here. Report it as done for
		// today rather than claiming again in a tight loop.
		return autoclawcheckin.Result{Outcome: autoclawcheckin.OutcomeDone, Credit: card.ClaimedAmount, Message: "claim processing"}, status, nil
	}
	if card.ClaimableAmount <= 0 && card.DailyAmount <= 0 {
		return autoclawcheckin.Result{Outcome: autoclawcheckin.OutcomeIneligible}, status, nil
	}
	// card_visible=false arrives as a disabled card above; a visible,
	// unclaimed card is claimed even when the experiment group would only
	// show the popup after a manual claim — server-side the claim is the
	// same, and the loop exists so the operator never has to click.
	claimStatus, claimBody, err := usagePost(ctx, autoclawUsageOrigin+autoclawCheckinClaimPath, map[string]any{
		"client_request_id": autoclawRequestID(),
	}, headers(autoclawRequestID()))
	if err != nil {
		return autoclawcheckin.Result{}, claimStatus, fmt.Errorf("check-in claim: %w", err)
	}
	outcome, credit, cerr := evaluateAutoClawCheckinClaim(claimBody, claimStatus)
	if cerr != nil {
		return autoclawcheckin.Result{}, claimStatus, cerr
	}
	if outcome == autoclawcheckin.OutcomeIneligible || outcome == autoclawcheckin.OutcomeDone {
		return autoclawcheckin.Result{Outcome: outcome, Credit: credit}, claimStatus, nil
	}
	// The desktop client re-reads the card after a claim settles; its
	// claimedAmount is the settled figure. A failed re-read keeps the
	// claim's own amount.
	if settled, _, serr := h.autoclawReadCard(ctx, headers(autoclawRequestID())); serr == nil && settled != nil && settled.ClaimedAmount > 0 {
		credit = settled.ClaimedAmount
	}
	return autoclawcheckin.Result{Outcome: outcome, Credit: credit}, claimStatus, nil
}

func autoclawRequestID() string {
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), time.Now().Unix())
}

// autoclawCheckinCard is the settled view of one card read: the fields the
// claim decision needs, nothing more.
type autoclawCheckinCard struct {
	CardVisible     bool
	ClaimStatus     string
	ClaimableAmount float64
	ClaimedAmount   float64
	DailyAmount     float64
}

func (h *DashboardHandler) autoclawReadCard(ctx context.Context, headers map[string]string) (*autoclawCheckinCard, int, error) {
	status, _, out, err := usageGet(ctx, autoclawUsageOrigin+autoclawCheckinCardPath, headers)
	if err != nil {
		return nil, status, fmt.Errorf("check-in status: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, status, fmt.Errorf("check-in status: HTTP %d", status)
	}
	if status < 200 || status >= 300 {
		return nil, status, fmt.Errorf("check-in status: HTTP %d", status)
	}
	var env struct {
		Code int               `json:"code"`
		Data *autoclawCardData `json:"data"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, status, fmt.Errorf("check-in status: malformed reply: %w", err)
	}
	if env.Data == nil {
		return nil, status, fmt.Errorf("check-in status: no card in the reply")
	}
	if env.Code == autoclawCodeUnauth {
		return nil, http.StatusUnauthorized, fmt.Errorf("check-in status: not signed in")
	}
	if env.Code != 0 {
		return nil, status, fmt.Errorf("check-in status: code %d", env.Code)
	}
	return parseAutoClawCard(env.Data), status, nil
}

type autoclawCardData struct {
	BizDate        string  `json:"biz_date"`
	CardVisible    bool    `json:"card_visible"`
	ClaimStatus    string  `json:"claim_status"`
	TotalClaimable float64 `json:"total_claimable_amount"`
	ClaimedAmount  float64 `json:"claimed_amount"`
	Daily          *struct {
		Amount float64 `json:"amount"`
	} `json:"daily"`
}

// parseAutoClawCard mirrors the desktop client's card normalisation for the
// fields the claim decision uses: a hidden card is no card, an unknown
// claim_status is unclaimed.
func parseAutoClawCard(d *autoclawCardData) *autoclawCheckinCard {
	if d == nil || !d.CardVisible {
		return nil
	}
	card := &autoclawCheckinCard{
		CardVisible:     true,
		ClaimStatus:     "unclaimed",
		ClaimableAmount: d.TotalClaimable,
		ClaimedAmount:   d.ClaimedAmount,
	}
	if d.ClaimStatus == "claimed" || d.ClaimStatus == "processing" {
		card.ClaimStatus = d.ClaimStatus
	}
	if d.Daily != nil {
		card.DailyAmount = d.Daily.Amount
	}
	return card
}

// evaluateAutoClawCheckinClaim reads the claim answer: code 0 with
// data.result success/partial_success claimed now, the 6503xx codes mapped
// the way the desktop client's y5r maps them.
func evaluateAutoClawCheckinClaim(body map[string]any, status int) (autoclawcheckin.Outcome, float64, error) {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "", 0, fmt.Errorf("check-in claim: HTTP %d", status)
	}
	if body == nil {
		return "", 0, fmt.Errorf("check-in claim: HTTP %d", status)
	}
	code := usageNum(body["code"], -1)
	switch int(code) {
	case 0:
		data := nestedMap(body, "data")
		result, _ := data["result"].(string)
		if result != "success" && result != "partial_success" {
			return "", 0, fmt.Errorf("check-in claim: malformed reply")
		}
		return autoclawcheckin.OutcomeClaimed, usageNum(data["claimed_amount"], 0), nil
	case autoclawCodeAlreadyClaim:
		return autoclawcheckin.OutcomeDone, usageNum(nestedMap(body, "data")["claimed_amount"], 0), nil
	case autoclawCodeNotEligible, autoclawCodeIdentity:
		return autoclawcheckin.OutcomeIneligible, 0, nil
	case autoclawCodeProcessing:
		return autoclawcheckin.OutcomeDone, 0, nil
	default:
		return "", 0, fmt.Errorf("check-in claim: code %v", body["code"])
	}
}

// refreshAutoClawCheckinToken spends one guarded refresh for the account and
// returns the new access token, or "" when there was nothing to refresh with
// or the grant is dead. The rotated pair is persisted the way the chat
// executor persists it — apiKey triple, refreshToken and accessToken in one
// write — so the refresh token the executor spends next is the token this
// refresh just rotated to. persistUsageTokens alone would rotate only the
// loose fields and leave the executor spending the revoked refresh token.
func (h *DashboardHandler) refreshAutoClawCheckinToken(ctx context.Context, a autoclawcheckin.Account) (string, error) {
	if h.Repo == nil || a.ID == "" {
		return "", nil
	}
	conn, err := h.Repo.GetProviderConnectionByID(a.ID)
	if err != nil || conn == nil {
		return "", err
	}
	if db.ConnectionRequiresReauth(conn.Data) {
		// The shared refresh path parks a dead grant instead of re-spending
		// its single-use token every tick; the loop keeps the stored token
		// and the card read fails the same way, without burning refreshes.
		return "", nil
	}
	acc := autoclawcheckin.AccountFromConnection(conn.Provider, conn)
	if acc.DeviceID != "" {
		a.DeviceID = acc.DeviceID
	}
	if acc.AppKey != "" {
		a.AppKey = acc.AppKey
	}
	var raw map[string]any
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &raw); err != nil {
			return "", fmt.Errorf("autoclawcheckin: decode connection: %w", err)
		}
	}
	creds := usageCredentials{raw: raw, provider: conn.Provider}
	creds = h.adoptStoredUsageCredentials(ctx, conn, creds)
	if creds.refreshTokenFor() == "" {
		// Older rows may carry the pair only inside apiKey.
		if rt, _, _ := autoclawSplitCredential(stringField(raw, "apiKey")); rt != "" {
			creds.adoptedRefreshToken = rt
		}
	}
	psd := oauth.StringMap(mapFromAny(raw["providerSpecificData"]))
	if psd == nil {
		psd = map[string]string{}
	}
	// The stored blob keys the device id as "deviceId"; the refresher reads
	// "device_id" first. Bridge it (and the apiKey triple's copy) so a
	// check-in refresh never spends an empty device_id.
	if strings.TrimSpace(psd["device_id"]) == "" {
		if d := strings.TrimSpace(psd["deviceId"]); d != "" {
			psd["device_id"] = d
		} else if a.DeviceID != "" {
			psd["device_id"] = a.DeviceID
		}
	}
	result, err := oauth.Refresh(ctx, &oauth.Params{
		Client:               &http.Client{Timeout: usageHTTPTimeout},
		Provider:             providers.ResolveAlias(conn.Provider),
		RefreshToken:         creds.refreshTokenFor(),
		AccessToken:          creds.accessToken(),
		ProviderSpecificData: psd,
		Force:                true,
	})
	if err != nil {
		h.markDeadGrant(conn, err)
		return "", fmt.Errorf("autoclawcheckin: refresh: %w", err)
	}
	if result == nil || result.AccessToken == "" {
		return "", nil
	}
	h.persistAutoClawCheckinTokens(ctx, conn, raw, result, a)
	return result.AccessToken, nil
}

// persistAutoClawCheckinTokens writes the rotated pair back in the executor's
// triple format. Device id and app key come from the stored credential (or
// the client's constant), never from the refresh result.
func (h *DashboardHandler) persistAutoClawCheckinTokens(ctx context.Context, conn *models.ProviderConnection, raw map[string]any, result *oauth.TokenResult, a autoclawcheckin.Account) {
	deviceID := a.DeviceID
	appKey := a.AppKey
	if _, d, k := autoclawSplitCredential(stringField(raw, "apiKey")); d != "" || k != "" {
		if deviceID == "" {
			deviceID = d
		}
		if appKey == "" {
			appKey = k
		}
	}
	if appKey == "" {
		appKey = autoclawAppKey
	}
	bare := strings.TrimPrefix(result.RefreshToken, "Bearer ")
	if bare != "" {
		raw["apiKey"] = bare + "|" + deviceID + "|" + appKey
		raw["refreshToken"] = bare
	}
	raw["accessToken"] = result.AccessToken
	if result.ExpiresIn > 0 {
		raw["expiresAt"] = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}
	if encoded, err := json.Marshal(raw); err == nil {
		_ = h.Repo.UpdateConnectionData(ctx, conn.ID, string(encoded))
	}
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func mapFromAny(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// HandleGetAutoClawCheckins returns the last daily check-in outcome per
// AutoClaw account, keyed by connection id so the quota tracker can look up
// each row directly. The loop writes one file under DATA_DIR; reading it here
// keeps the dashboard in sync with the background worker without a network
// call.
func (h *DashboardHandler) HandleGetAutoClawCheckins(w http.ResponseWriter, r *http.Request) {
	ledger, err := autoclawcheckin.NewLedger(filepath.Join(config.ResolveDataDir(), "autoclaw-checkin.json"))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	byAccount := make(map[string]autoclawcheckin.Result)
	for _, r := range ledger.Results() {
		key := r.AccountID
		if key == "" {
			key = r.Account
		}
		byAccount[key] = r
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"checkins": byAccount})
}

// HandleAutoClawCheckinNow claims today's check-in for one connection right
// away (magpie's "Check in now" button), records the outcome and returns it.
func (h *DashboardHandler) HandleAutoClawCheckinNow(w http.ResponseWriter, r *http.Request) {
	connID := getURLParam(r, "connectionId")
	if connID == "" {
		connID = getURLParam(r, "id")
	}
	if connID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing connectionId")
		return
	}
	conn, err := h.Repo.GetProviderConnectionByID(connID)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conn == nil {
		handlerutil.WriteJSONError(w, http.StatusNotFound, "connection not found")
		return
	}
	if conn.Provider != "autoclaw" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "not an AutoClaw connection")
		return
	}
	if conn.AuthType != "oauth" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "check-in needs an OAuth sign-in")
		return
	}
	a := autoclawcheckin.AccountFromConnection(conn.Provider, conn)
	if a.Token == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "not signed in")
		return
	}
	result := h.CheckAutoClaw(r.Context(), a)
	if ledger, lerr := autoclawcheckin.NewLedger(filepath.Join(config.ResolveDataDir(), "autoclaw-checkin.json")); lerr == nil {
		_ = ledger.Record(result)
	}
	handlerutil.WriteJSON(w, http.StatusOK, result)
}
