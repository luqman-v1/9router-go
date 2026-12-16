package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"time"

	"9router/proxy/internal/fetchgate"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/headerquota"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// refuseTurnedOffConnection writes the typed refusal for an inactive
// connection and reports whether it refused.
//
// 9router-pro v0.5.109-pro.16 (operator behaviour, not upstream parity): a
// quota endpoint must never refresh a token or call the provider for a
// connection the operator switched off. The old paths either spent the
// upstream call anyway, or answered an empty-quota payload that read as real
// exhaustion.
func refuseTurnedOffConnection(w http.ResponseWriter, conn *models.ProviderConnection) bool {
	if conn == nil || conn.IsActive == 1 {
		return false
	}
	writePlainError(w, http.StatusBadRequest, "Connection is turned off.")
	return true
}

// quotaFetchGate paces every live quota read this handler makes (issue #30).
//
// The quota tracker refreshes every visible connection in one tick, so a user
// with ten accounts behind one office IP fired ten quota reads within a few
// milliseconds. Google answered 429, and the chat path reads a 429 as real
// quota exhaustion — locking accounts whose tokens were still live, and taking
// the paid combos down with them. Upstream decolua/9router has no throttle here
// either, so this is a deliberate gap and not a parity regression.
//
// The floor is 250ms with up to 120ms of jitter on top: enough that a burst
// stops looking like a fleet sharing one egress IP, cheap enough that ten
// accounts still refresh inside a couple of seconds. Only the start of a
// request is paced, so a single account's manual refresh is never delayed.
var quotaFetchGate = fetchgate.New(250*time.Millisecond, 120*time.Millisecond)

// acquireQuotaSlot blocks until this request may talk to the provider. It
// returns false when the client gave up while queued — usually a dashboard
// that navigated away mid-refresh — in which case the caller abandons the
// fetch instead of spending an upstream request on a response nobody reads.
func acquireQuotaSlot(w http.ResponseWriter, r *http.Request) bool {
	if err := quotaFetchGate.Acquire(r.Context()); err != nil {
		if r.Context().Err() == nil {
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		}
		return false
	}
	return true
}

// antigravityUsageToken resolves the Google token and project used by the
// dashboard quota RPCs. agy-acp connections either carry their own token or
// reference an antigravity source connection; both read the same quota API.
func (h *DashboardHandler) antigravityUsageToken(ctx context.Context, provider string, data map[string]any) (string, string) {
	accessToken, _ := data["accessToken"].(string)
	projectID, _ := data["projectId"].(string)
	if provider != "agy-acp" || accessToken != "" || h.Repo == nil {
		return accessToken, projectID
	}

	source := ""
	if psd, ok := data["providerSpecificData"].(map[string]any); ok {
		source, _ = psd["sourceConnection"].(string)
	}
	if source == "" {
		source, _ = data["sourceConnection"].(string)
	}
	if source == "" {
		return accessToken, projectID
	}
	src, err := h.Repo.GetProviderConnectionByID(source)
	if err != nil || src == nil || src.Provider != "antigravity" {
		return accessToken, projectID
	}
	var srcData map[string]any
	if err := json.Unmarshal([]byte(src.Data), &srcData); err != nil {
		return accessToken, projectID
	}
	srcCreds := usageCredentials{raw: srcData, provider: "antigravity"}
	if srcCreds.needsRefresh() {
		h.runUsageRefresh(ctx, src, srcCreds)
	}
	accessToken, _ = srcData["accessToken"].(string)
	projectID, _ = srcData["projectId"].(string)
	return accessToken, projectID
}

// HandleGetConnectionUsage handles GET /api/usage/{connectionId}
//
// Upstream parity (src/app/api/usage/[connectionId]/route.js): an OAuth
// connection inside its expiry window is refreshed before the read, and a
// provider that reports an auth failure as a message rather than a status is
// force-refreshed and read once more. Both halves are what keep a stale token
// from surfacing as "quota API rejected the current token. Chat may still
// work." while chat traffic — refreshing on its own path — keeps working
// (#78 item 4).
func (h *DashboardHandler) HandleGetConnectionUsage(w http.ResponseWriter, r *http.Request) {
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
	// A turned-off connection is never read against upstream (9router-pro
	// v0.5.109-pro.16, operator behaviour): the empty-quota answer it used
	// to fall through to read as real exhaustion, and the token refresh
	// before it spent an upstream call on an account the operator switched
	// off. Refuse with a typed error instead.
	if refuseTurnedOffConnection(w, conn) {
		return
	}

	var data map[string]any
	if conn.Data != "" {
		_ = json.Unmarshal([]byte(conn.Data), &data)
	}
	// A quota captured from an upstream response's headers (issue #2137) is
	// preferred over a live usage call: the numbers arrived on traffic the
	// gateway already served, so serving them costs one cache read instead
	// of an upstream request and a 250ms gate slot. Only a fresh, complete
	// reading qualifies; anything else falls through to the fetcher below.
	if snap, ok := headerquota.SnapshotFor(connID); ok && snap.Fresh(time.Now().UTC()) {
		handlerutil.WriteJSON(w, http.StatusOK, headerQuotaResponse(conn.Provider, snap))
		return
	}

	// Live provider quota fetchers (ports of open-sse/services/usage/*.js).
	// Antigravity keeps its existing dedicated path below.
	if !acquireQuotaSlot(w, r) {
		return
	}

	creds := usageCredentials{raw: data, provider: conn.Provider}
	// A pre-read refresh only makes sense when the token is inside its expiry
	// window. When it is not, the single retry below is the one attempt: a
	// second call would repeat a request whose outcome is already known.
	preRead := usageRefreshOutcome{}
	if creds.needsRefresh() {
		preRead = h.runUsageRefresh(r.Context(), conn, creds)
		if preRead.err != nil {
			log.Warn("usage", "credential refresh failed", "provider", conn.Provider, "conn", connID, "error", preRead.err)
		}
	}

	readStartedAt := time.Now().UTC()
	// A MiniMax Code desktop-lease connection stores no token of its own:
	// borrow the desktop app's sign-in from the broker so the usage fetcher
	// reads the account's quota instead of refusing the connection (upstream
	// decolua/9router@201e81fb). The eligibility gate already accepts lease
	// connections (connections.go); this is the fetch-side half.
	applyMiniMaxLeaseForUsage(r.Context(), conn.Provider, conn.AuthType, data)

	res, ok := fetchProviderUsage(r.Context(), conn.Provider, data)
	// Upstream force-refreshes and retries exactly once here
	// (src/app/api/usage/[connectionId]/route.js): a stored access token can age
	// out while the refresh token is still good. That retry is only worth a call
	// when this request has not already had one and it failed — repeating a
	// rejected exchange just spent the call twice and logged the same failure
	// twice, which is what the double warning per account came from.
	if ok && !preRead.attempted && isAuthExpiredUsageMessage(res) {
		retry := h.runUsageRefresh(r.Context(), conn, creds)
		if retry.err != nil {
			log.Warn("usage", "forced credential refresh failed", "provider", conn.Provider, "conn", connID, "error", retry.err)
		} else if retry.refreshed {
			if retried, retryOK := fetchProviderUsage(r.Context(), conn.Provider, data); retryOK {
				h.recoverClaudeUsageLocks(r.Context(), conn, retried)
				h.releaseRateLimitLocksOnUsage(r.Context(), connID, retried, readStartedAt)
				h.releaseBillingHoldoutOnUsage(r.Context(), connID, retried, readStartedAt)
				handlerutil.WriteJSON(w, http.StatusOK, retried.toResponse())
				return
			}
		}
	}
	if ok {
		h.syncCodexPlanFromUsage(r.Context(), conn, data, res.plan)
		h.recoverClaudeUsageLocks(r.Context(), conn, res)
		h.releaseRateLimitLocksOnUsage(r.Context(), connID, res, readStartedAt)
		h.releaseBillingHoldoutOnUsage(r.Context(), connID, res, readStartedAt)
		handlerutil.WriteJSON(w, http.StatusOK, res.toResponse())
		return
	}

	// Antigravity quota resolution (dashboard presentation with tier check +
	// weekly overlay — parity with open-sse/services/usage/google.js).
	// agy-acp reads the same Google quota RPCs; it used to fall through to
	// the lock-only fallback and never show per-model rows.
	if (conn.Provider == "antigravity" || conn.Provider == "agy-acp") && data != nil {
		accessToken, projectID := h.antigravityUsageToken(r.Context(), conn.Provider, data)
		if accessToken != "" {
			// The slot above is already held; taking a second one made every
			// Antigravity account queue for two consecutive 250ms gaps even
			// though it issues one burst of upstream reads.

			// The gate is paced on the request context, not this deadline, so a
			// long queue cannot expire a fetch that has not started yet; the
			// 30s budget covers the upstream call itself.
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()

			res := fetchAntigravityDashboardUsage(ctx, accessToken, projectID)
			h.releaseRateLimitLocksOnUsage(r.Context(), connID, res, readStartedAt)
			h.releaseBillingHoldoutOnUsage(r.Context(), connID, res, readStartedAt)
			handlerutil.WriteJSON(w, http.StatusOK, res.toResponse())
			return
		}
	}

	// Fallback for connections with rate limit or locks in data
	respQuotas := make(map[string]any)
	if data != nil {
		if rateLimitedUntil, ok := data["rateLimitedUntil"].(string); ok && rateLimitedUntil != "" {
			respQuotas["default"] = map[string]any{
				"remainingPercentage": 0,
				"resetAt":             rateLimitedUntil,
				"displayName":         conn.Provider,
			}
		}
		for k, v := range data {
			if len(k) > 10 && k[:10] == "modelLock_" {
				model := k[10:]
				if lockStr, ok := v.(string); ok && lockStr != "" {
					respQuotas[model] = map[string]any{
						"remainingPercentage": 0,
						"resetAt":             lockStr,
						"displayName":         model,
					}
				}
			}
		}
	}

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"plan":   conn.Provider,
		"quotas": respQuotas,
	})
}

// HandleGetUsageProviders handles GET /api/usage/providers
func (h *DashboardHandler) HandleGetUsageProviders(w http.ResponseWriter, r *http.Request) {
	conns, err := h.Repo.GetProviderConnections("", false)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	seen := make(map[string]bool)
	type ProviderItem struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	var list []ProviderItem
	activeKeys := make(map[string]int)
	for _, c := range conns {
		if c.Provider != "" && !seen[c.Provider] {
			canonical := providers.ResolveAlias(c.Provider)
			if cfg, ok := providers.KnownProviders[canonical]; ok && cfg.Hidden {
				continue
			}
			seen[c.Provider] = true
			list = append(list, ProviderItem{
				ID:   c.Provider,
				Name: c.Provider,
			})
		}
		if c.IsActive == 1 && seen[c.Provider] {
			activeKeys[c.Provider]++
		}
	}
	resp := map[string]any{"providers": list}
	// Additive aggregate (9router-pro v0.5.109-pro.19, opt83): the provider
	// holding the most active keys, with the count. Ties go to the first
	// provider in the list, so the answer is deterministic, and an install
	// with no active keys omits the field entirely — the response is then
	// byte-identical to what this endpoint returned before.
	top, topCount := "", 0
	for _, item := range list {
		if n := activeKeys[item.ID]; n > topCount {
			top, topCount = item.ID, n
		}
	}
	if top != "" {
		resp["mostKeysProvider"] = map[string]any{"provider": top, "activeKeys": topCount}
	}
	handlerutil.WriteJSON(w, http.StatusOK, resp)
}
