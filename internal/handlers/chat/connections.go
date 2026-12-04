package chat

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
	internalproxy "9router/proxy/internal/proxy"
	"9router/proxy/internal/proxy/oauth"
	"9router/proxy/internal/translator"
	"9router/proxy/internal/updater"
)

// CredentialFallbacks maps search/tool providers to the primary chat provider whose API key can be reused.
var CredentialFallbacks = map[string]string{
	"ollama-search": "ollama",
	"zai-search":    "glm",
	"cline":         "clinepass",
	"clinepass":     "cline",
}

// errNoUsablePool is the routing verdict for "rotation is configured but every
// active pool is excluded". It is not a client error: the attempt drops its
// pool binding and goes direct, which is what lets the failover loop keep
// going instead of turning the exhausted rotation into a hard failure.
var errNoUsablePool = errors.New("no usable proxy pool")

// excludedFrom reads the exclusion set callers pass as an optional variadic.
func excludedFrom(excludePools []map[string]bool) map[string]bool {
	if len(excludePools) == 0 {
		return nil
	}
	return excludePools[0]
}

// ResolveProviderProxyPoolID returns the provider-level pool one attempt should
// use. excludePools carries the pools already refused during this turn, so a
// rotated attempt never lands back on an egress that just failed.
//
// Callers inside the request path use resolveProviderProxyPoolID with the
// request context, so the settings row is read once per request; this wrapper
// is for callers that hold no context (dashboard probes, tests).
func (h *ChatHandler) ResolveProviderProxyPoolID(provider string, excludePools ...map[string]bool) string {
	id, _ := h.resolveProviderProxyPoolID(context.Background(), provider, excludedFrom(excludePools))
	return id
}

// resolveProviderProxyPoolID is ResolveProviderProxyPoolID with the sentinel:
// errNoUsablePool means the pool binding was dropped on purpose (direct
// attempt), not that the provider is unusable.
func (h *ChatHandler) resolveProviderProxyPoolID(ctx context.Context, provider string, excluded map[string]bool) (string, error) {
	return h.resolveProviderProxyPoolIDFrom(provider, excluded, h.settingsForRequest(ctx))
}

// resolveProviderProxyPoolIDFrom is resolveProviderProxyPoolID against an
// already-read settings row.
//
// The pool walk advances once per egress, and a bulk-imported pool is one
// row per proxy, so re-reading settings per step is 1+N statements over a
// pool that can hold hundreds of entries (AGENTS.md §4.A). The walk reads the
// row once and passes it down.
func (h *ChatHandler) resolveProviderProxyPoolIDFrom(
	provider string,
	excluded map[string]bool,
	settings *db.SettingsData,
) (string, error) {
	if settings == nil || settings.ProviderStrategies == nil {
		return "", nil
	}
	var singleID, rotate string
	for _, p := range providerStrategyKeys(provider) {
		if strat, ok := settings.ProviderStrategies[p]; ok {
			if singleID == "" && strat.ProxyPoolID != "" && strat.ProxyPoolID != "__none__" {
				singleID = strat.ProxyPoolID
			}
			if rotate == "" && db.IsProxyPoolRotation(strat.ProxyRotateStrategy) {
				rotate = strat.ProxyRotateStrategy
			}
		}
	}
	// Pool rotation is a NoAuth-provider feature: the provider card offers it
	// only inside its `isNoAuth` block, and there `rotateStrategy` holds a POOL
	// rotation. On a keyed provider the same key holds ACCOUNT rotation, so
	// honouring it by default would send that provider's egress through pools
	// its operator never configured. The exception is a live exclusion set: the
	// loop only fills it after an OpenCode free-tier refusal, and rotating to
	// the next egress is exactly the fix for that refusal.
	if rotate != "" && (providers.IsNoAuthProvider(provider) || len(excluded) > 0) {
		id, rotErr := h.rotatedActiveProxyPoolWithin(provider, rotate, excluded)
		if rotErr != nil {
			return "", rotErr
		}
		if id != "" {
			return id, nil
		}
	}
	if excluded[singleID] {
		return "", errNoUsablePool
	}
	return singleID, nil
}

// poolRotationCursors holds one round-robin cursor per provider. A single
// shared counter let one provider's traffic advance another's, so a provider
// with a different number of active pools skipped positions.
var poolRotationCursors sync.Map // map[string]*atomic.Uint64

// rotatedActiveProxyPool picks the next pool for a provider under a rotation
// strategy. The cursor is that provider's own round-robin position, so two
// providers rotating at once advance independently.
//
// A pool with no URL is excluded upstream: it cannot serve a request, and
// selecting it would hand a share of the traffic to a pool the resolver then
// refuses.
func (h *ChatHandler) rotatedActiveProxyPool(provider, strategy string, excludePools ...map[string]bool) string {
	id, _ := h.rotatedActiveProxyPoolWithin(provider, strategy, excludedFrom(excludePools))
	return id
}

// rotatedActiveProxyPoolWithin is rotatedActiveProxyPool with the exclusion set
// applied before the cursor moves: an excluded pool is never a candidate, so
// the rotation walks only egresses this turn has not tried yet.
func (h *ChatHandler) rotatedActiveProxyPoolWithin(provider, strategy string, excluded map[string]bool) (string, error) {
	if h.Repo == nil {
		return "", nil
	}
	allIDs := h.Repo.ActivePoolIDs()
	if len(allIDs) == 0 {
		return "", nil
	}

	hasCooling := hasProxyCooldownSupport(provider)
	now := time.Now()

	if strings.ToLower(strings.TrimSpace(strategy)) == "random" {
		usable := make([]string, 0, len(allIDs))
		fresh := make([]string, 0, len(allIDs))
		for _, id := range allIDs {
			if excluded[id] {
				continue
			}
			usable = append(usable, id)
			if !hasCooling || !poolCoolingDown(provider, id, now) {
				fresh = append(fresh, id)
			}
		}
		if len(usable) == 0 {
			return "", errNoUsablePool
		}
		if len(fresh) > 0 {
			return fresh[rand.IntN(len(fresh))], nil
		}
		return usable[rand.IntN(len(usable))], nil
	}

	// Keyed on the resolved alias so `oc` and `opencode` share one cursor: they
	// are the same provider and must advance together.
	//
	// Scan forward over the stable allIDs list from the cursor position rather
	// than indexing into a pre-filtered slice: removing an excluded or cooled
	// entry from a filtered slice shifts every subsequent index by -1 while the
	// cursor also advances by +1, skipping every second pool.
	raw, _ := poolRotationCursors.LoadOrStore(providers.ResolveAlias(provider), new(atomic.Uint64))
	cursor := raw.(*atomic.Uint64)
	n := uint64(len(allIDs))

	// Claim the starting position with Add(1)-1, never Load followed by a later
	// Store: Load/Store is a read-then-write, so two concurrent callers read the
	// same cursor and both hand back the pool that one of them should have
	// taken. Add(1)-1 gives every caller its own index, which is what makes the
	// rotation advance under concurrency at all.
	start := cursor.Add(1) - 1

	// Pass 1: pick the next unexcluded, non-cooling pool in exact 1-by-1 order.
	if hasCooling {
		for offset := uint64(0); offset < n; offset++ {
			id := allIDs[(start+offset)%n]
			if excluded[id] || poolCoolingDown(provider, id, now) {
				continue
			}
			advancePoolCursorPast(cursor, start+offset+1)
			return id, nil
		}
	}

	// Pass 2: either provider has no cooldown tracking or every unexcluded pool
	// is currently cooling — pick the next unexcluded pool in 1-by-1 order.
	for offset := uint64(0); offset < n; offset++ {
		id := allIDs[(start+offset)%n]
		if excluded[id] {
			continue
		}
		advancePoolCursorPast(cursor, start+offset+1)
		return id, nil
	}

	return "", errNoUsablePool
}

// advancePoolCursorPast records that every position below target has been
// considered, so the next request starts at the first pool this one did not
// look at rather than re-scanning a run of parked egresses.
//
// It only ever moves the cursor forward. The claim above already advanced it by
// one, and a slower caller whose scan landed earlier must not pull the cursor
// back over positions a faster caller has since consumed — that would hand the
// same pool out twice, which is the bug this exists to prevent.
func advancePoolCursorPast(cursor *atomic.Uint64, target uint64) {
	for {
		current := cursor.Load()
		if current >= target || cursor.CompareAndSwap(current, target) {
			return
		}
	}
}

// providerStrategyKeys lists the settings keys a provider's pool may be stored
// under, most specific first: the id as given, its dashboard alias, and the
// keys of the provider that shares its upstream account pool.
func providerStrategyKeys(provider string) []string {
	keys := []string{provider}
	seen := map[string]bool{provider: true}
	add := func(key string) {
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	add(providers.GetProviderAlias(provider))
	if canon := providers.ResolveAlias(provider); canon != "" {
		add(canon)
		add(providers.GetProviderAlias(canon))
	}
	// cline and clinepass are one upstream account pool, and the dashboard
	// publishes cline as "cl" while clinepass keeps its own id, so both keys
	// must be reachable from either side.
	if counterpart := proxyPoolCounterpart(provider); counterpart != "" {
		add(counterpart)
		add(providers.GetProviderAlias(counterpart))
	}
	return keys
}

// connRotationStrategy resolves which connection-rotation strategy applies to a
// provider, for the code paths that rotate accounts.
//
// A NoAuth provider is the case that needs care: its card writes pool rotation
// to `rotateStrategy` and account rotation to `fallbackStrategy`, and both land
// in the same stored entry. Reading RotateStrategy there would let the operator
// rotate pools and silently start rotating connections too, so for those
// providers only `fallbackStrategy` is trusted. Keyed providers keep the
// original read, where `rotateStrategy` genuinely is the connection strategy.
func connRotationStrategy(settings *db.SettingsData, provider string) db.ProviderStrategy {
	strat := db.ProviderStrategy{}
	hasStrat := false
	if settings != nil && settings.ProviderStrategies != nil {
		if s, ok := settings.ProviderStrategies[provider]; ok {
			strat, hasStrat = s, true
		}
	}
	if providers.IsNoAuthProvider(provider) {
		strat.RotateStrategy = strat.ConnRotateStrategy
	}
	if settings != nil && (!hasStrat || strat.RotateStrategy == "") {
		if settings.FallbackStrategy != "" && settings.FallbackStrategy != "fill-first" {
			strat.RotateStrategy = settings.FallbackStrategy
			strat.StickyLimit = settings.StickyRoundRobinLimit
		}
	}
	return strat
}

// proxyPoolCounterpart returns the provider that shares a pool with this one
// upstream (cline and clinepass are the same upstream account pool), so an
// assignment made on one applies to the other.
func proxyPoolCounterpart(provider string) string {
	switch provider {
	case "cline":
		return "clinepass"
	case "clinepass":
		return "cline"
	}
	return ""
}

// GetBestConnection retrieves the highest-priority active connection for a provider.
// When connectionID is non-empty, it fetches that specific connection directly.
func (h *ChatHandler) GetBestConnection(provider string, connectionID string, excludeIDs []string, model string, excludePools ...map[string]bool) (*models.ProviderConnection, *ConnectionData, error) {
	return h.getBestConnection(provider, connectionID, excludeIDs, model, excludePools...)
}

// GetBestConnectionWithContext is the context-aware variant of GetBestConnection.
func (h *ChatHandler) GetBestConnectionWithContext(ctx context.Context, provider string, connectionID string, excludeIDs []string, model string, excludePools ...map[string]bool) (*models.ProviderConnection, *ConnectionData, error) {
	return h.getBestConnectionWithContext(ctx, provider, connectionID, excludeIDs, model, excludePools...)
}

func (h *ChatHandler) getBestConnection(provider string, connectionID string, excludeIDs []string, model string, excludePools ...map[string]bool) (*models.ProviderConnection, *ConnectionData, error) {
	return h.getBestConnectionWithContext(context.Background(), provider, connectionID, excludeIDs, model, excludePools...)
}

func (h *ChatHandler) getBestConnectionWithContext(ctx context.Context, provider string, connectionID string, excludeIDs []string, model string, excludePools ...map[string]bool) (*models.ProviderConnection, *ConnectionData, error) {
	// The combo loop health-checks every candidate before dialing here
	// (combo.go "skip unhealthy") and logs the skip; repeating the scan
	// inside the selector doubled the query cost and only re-logged it.

	var conn *models.ProviderConnection
	var err error
	isProbe := handlerutil.IsProbeContext(ctx)
	serviceKind := handlerutil.GetServiceKind(ctx)

	if connectionID != "" {
		conn, err = h.Repo.GetProviderConnectionByID(connectionID)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to fetch connection %s: %w", connectionID, err)
		}
		if conn == nil {
			return nil, nil, fmt.Errorf("connection %s not found", connectionID)
		}
		// A pinned connection must still belong to the requested provider:
		// callers forward x-connection-id straight from the client, so without
		// this check a connection for provider A could serve provider B and
		// send A's credentials to B's upstream (upstream getProviderCredentials
		// always scopes the lookup to the provider).
		if conn.Provider != provider {
			return nil, nil, fmt.Errorf("connection %s belongs to provider %s, not %s", connectionID, conn.Provider, provider)
		}
		// Upstream resolves the pin inside availableConnections
		// (src/sse/services/auth.js:143-148), so a disabled or model-locked
		// row never matches and the request falls through to the configured
		// strategy. Honouring the pin unconditionally made the dashboard's
		// enable/disable toggle a no-op for every pinned request.
		ineligible, reason := h.pinnedConnectionIneligible(ctx, conn, excludeIDs, model, serviceKind)
		if ineligible && isProbe && conn.IsActive == 1 && !slices.Contains(excludeIDs, conn.ID) {
			// A reauth_required account whose park has run out returns as a
			// normal probe candidate; while parked it stays ineligible.
			parked := false
			if db.ConnectionRequiresReauth(conn.Data) {
				if until, ok := db.ConnectionOAuthLockUntil(conn.Data); ok && until.After(time.Now()) {
					parked = true
				}
			}
			if !parked &&
				(strings.HasPrefix(reason, "account cooldown") || strings.HasPrefix(reason, "model lock") || reason == "quota cache") {
				// Probes bypass cooldown / locks to test actual upstream reachability,
				// but must still honor model enablement, disabled accounts, and strict assignment.
				// A parked dead grant stays ineligible even under a probe: the
				// upstream answer is already known (401 invalid access token).
				ineligible = false
			}
		}
		if ineligible && isProbe && reason == "disabled" {
			// A probe is pinned to ONE account on purpose: a scheduled ping exists
			// to start that account's quota window. Dropping the pin let the
			// strategy answer with a different, active connection, so the ping
			// spent a healthy account's window and left the disabled one exactly
			// as closed as it was. Upstream never pings an inactive account at
			// all (quotaAutoPing.js filters isActive: true), so this refuses
			// rather than redirects.
			return nil, nil, fmt.Errorf("connection %s is disabled; a probe is not redirected to another account", connectionID)
		}
		if ineligible {
			log.Warn("connections", "pinned connection ineligible, falling back to strategy",
				"provider", provider, "conn", conn.ID, "reason", reason)
			connectionID = ""
			conn = nil
		}
	}

	if conn == nil {
		connections, queryErr := h.Repo.ProviderConnectionsForRequest(ctx, provider, true)
		if queryErr != nil {
			return nil, nil, fmt.Errorf("failed to query connections for %s: %w", provider, queryErr)
		}
		if len(connections) == 0 {
			if fallbackProvider, ok := CredentialFallbacks[provider]; ok {
				fallbackConns, fallbackErr := h.Repo.ProviderConnectionsForRequest(ctx, fallbackProvider, true)
				if fallbackErr == nil && len(fallbackConns) > 0 {
					connections = fallbackConns
				}
			}
		}
		if len(connections) == 0 {
			if cfg, ok := providers.KnownProviders[provider]; ok && cfg.NoAuth {
				// Inject virtual connection for no-auth provider with optional proxy pool strategy from settings
				connData := &ConnectionData{
					AccessToken: "public",
				}
				connData.ProxyPoolID, _ = h.resolveProviderProxyPoolID(ctx, provider, excludedFrom(excludePools))
				publicName := "Public"
				conn := &models.ProviderConnection{
					ID:       "noauth",
					Provider: provider,
					Name:     &publicName,
					IsActive: 1,
				}
				return conn, connData, nil
			}
			return nil, nil, fmt.Errorf("no active connections for provider: %s", provider)
		}

		settings := h.settingsForRequest(ctx)
		connections = filterConnectionsForModel(provider, connections, model, settings)

		if len(connections) == 0 {
			return nil, nil, fmt.Errorf("no connection assigned to model %s for provider %s under strict assignment", model, provider)
		}

		// A codex account only serves the models it was granted. The pin is
		// read before the rotation so a full strategy sweep cannot land on an
		// account that cannot serve the request (upstream filters
		// availableConnections before the pin and before the strategy —
		// src/sse/services/auth.js:86-89, :100-148).
		connections = filterConnectionsByEnabledModels(provider, connections, model)
		if len(connections) == 0 {
			return nil, nil, fmt.Errorf("no connection for provider %s has model %s enabled", provider, model)
		}

		// Qoder has no refresh grant: an expired device token is terminal, so a
		// credential past its persisted expiresAt must be skipped here rather
		// than handed to the executor to fail upstream. Only qoder/qoder-cn are
		// affected; a legacy row with a null expiry stays usable.
		connections = filterExpiredQoderConnections(provider, connections)
		if len(connections) == 0 {
			return nil, nil, fmt.Errorf("no active connections for provider: %s", provider)
		}

		// Service-kind and media eligibility filter: connections with
		// media disabled are excluded from media requests (image, video,
		// tts, stt, embedding, search, fetch). Text chat requests (empty
		// serviceKind) keep all active connections.
		if serviceKind != "" {
			connections = filterConnectionsForServiceKind(connections, serviceKind)
			if len(connections) == 0 {
				return nil, nil, fmt.Errorf("no active connections for provider: %s", provider)
			}
		}

		// Node state before rotation: a node whose contract has ended, or whose
		// lifetime token quota is spent, must not receive the request at all — and
		// the verdict comes from the same helper the dispatch path asks, so a node
		// skipped here cannot be admitted there (docs/provider-limits-plan.md D7).
		// Only custom providers carry those two fields, so a registry provider
		// passes through untouched.
		nodeState := providerLimitStateFrom(ctx)
		if refusal, blocked := h.providerNodeBlocked(ctx, nodeState, provider, h.providerLimitsFor(ctx, nodeState, provider)); blocked {
			log.Warn("connections", "provider node unusable",
				"provider", provider, "model", model, "axis", refusal.Axis)
			return nil, nil, h.providerLimitError(ctx, provider, refusal)
		}

		excludeSet := make(map[string]bool, len(excludeIDs))
		for _, id := range excludeIDs {
			excludeSet[id] = true
		}

		sessionID := handlerutil.GetSessionID(ctx)
		conn = nil
		var cooldownUntil time.Time
		var inCooldown []*models.ProviderConnection
		now := time.Now()

		var strat db.ProviderStrategy
		hasStrat := false
		affinityEligible := false
		if settings != nil {
			strat = connRotationStrategy(settings, provider)
			hasStrat = strat.RotateStrategy != "" && strat.RotateStrategy != "none"
			affinityEligible = isAffinityEligibleStrategy(strat.RotateStrategy)
		}

		// Check session affinity if rotation is configured and a session is identified
		if !isProbe && sessionID != "" && affinityEligible {
			if boundID, ok := h.getSessionAffinity().Get(provider, model, sessionID); ok && boundID != "" {
				var boundConn *models.ProviderConnection
				for _, c := range connections {
					if c.ID == boundID {
						boundConn = c
						break
					}
				}
				if boundConn != nil && !excludeSet[boundConn.ID] && codexAccountServesModel(boundConn, model) {
					if serviceKind == "" || boundConn.IsMediaActive(serviceKind) {
						if !h.connectionModelBlocked(boundConn, provider, model) {
							// A rejected grant or a banned account is never bypassed, even
							// flagged: waiting the park out cannot repair either one.
							if _, binding := bindingParkBlocked(boundConn, now); !binding {
								if until, ok := accountParkBlocked(boundConn, now); !ok || !until.After(now) {
									conn = boundConn
								}
							}
						}
					}
				}
				// If bound connection is no longer eligible (in cooldown, blocked, or not in candidate list),
				// evict the dead binding so rotation can advance to an eligible account.
				if conn == nil {
					h.getSessionAffinity().Evict(provider, model, sessionID)
				}
			}
		}

		if conn == nil {
			// Rotate only connections eligible for the requested model.
			// New session distribution uses round-robin with effective stickyLimit = 1 across
			// candidate accounts so distinct sessions alternate evenly.
			// Same reason as the failover loop: the strategy stamps the row it
			// picks, so a Codex account parked until its quota reset must not
			// consume the rotation slot before this loop skips it again.
			connections = filterCodexQuotaExhausted(provider, connections)
			// Plan order replaces the strategy sweep for Codex when the
			// operator opted in: round-robin/random/least-busy reorder across
			// tiers and would undo the ranking. Pins and eligible session
			// affinity already ran above, so they still win.
			ranked, planOrdered := h.rankCodexCandidatesByPlan(provider, connections, settings)
			connections = ranked
			if !planOrdered && len(connections) > 1 && hasStrat {
				effectiveStrat := strat
				if sessionID != "" && affinityEligible {
					effectiveStrat.StickyLimit = 1
				}
				connections = h.applyConnectionStrategy(connections, effectiveStrat)
			}

			for _, c := range connections {
				if excludeSet[c.ID] {
					continue
				}
				// The strategy sweep reorders the whole candidate list, so the
				// account filter runs again on the row actually reached.
				if !codexAccountServesModel(c, model) {
					continue
				}
				// Per-model lock and quota cache first: an account parked for
				// this model carries no cooldown to shorten, so it must not enter
				// the forced pool either (h.connectionModelBlocked).
				// A parked dead grant is terminal only while its park is active:
				// once oauthLockedUntil runs out the account returns as a
				// normal candidate (the park is a cooldown, not a disable).
				// While parked even a probe (which otherwise bypasses cooldowns
				// to test live reachability) must not re-pick it — the upstream
				// answer is already known (401 invalid token).
				if db.ConnectionRequiresReauth(c.Data) {
					if until, ok := db.ConnectionOAuthLockUntil(c.Data); ok && until.After(now) {
						inCooldown = append(inCooldown, c)
						if cooldownUntil.IsZero() || until.Before(cooldownUntil) {
							cooldownUntil = until
						}
						continue
					}
				}
				if !isProbe {
					if h.connectionModelBlocked(c, provider, model) {
						continue
					}
					// Account-scoped cooldown. An account whose quota is spent, or
					// whose OAuth grant the provider already rejected, is skipped
					// before it is selected — round-robin otherwise kept handing out
					// dead accounts until a live 429/401 locked them, and a rejected
					// grant cost a token-endpoint call on every request until the IP
					// was rate limited. Upstream parity: filterAvailableAccounts.
					//
					// ignoreRateLimit shortens exactly the quota half of that park:
					// a flagged account is handed out while rateLimitedUntil is
					// still in the future, and the ride-out window is logged so an
					// operator can see the bypass working.
					// The reauth and ban parks the bypass must not lift: a dead
					// grant answers 401 and a banned account answers 403, so
					// waiting either out cannot make the connection usable.
					if until, ok := bindingParkBlocked(c, now); ok {
						inCooldown = append(inCooldown, c)
						if cooldownUntil.IsZero() || until.Before(cooldownUntil) {
							cooldownUntil = until
						}
						continue
					}
					if until, ok := accountParkBlocked(c, now); ok && until.After(now) {
						if ride := ignoredAccountPark(c, now); !ride.IsZero() {
							log.Info("connections", "ignoring rate-limit cooldown on flagged connection",
								"provider", provider, "conn", c.ID, "parkedUntil", ride.UTC().Format(time.RFC3339))
						} else {
							inCooldown = append(inCooldown, c)
							if cooldownUntil.IsZero() || until.Before(cooldownUntil) {
								cooldownUntil = until
							}
							continue
						}
					}
				}
				conn = c
				break
			}
		}

		if conn == nil && forceFallbackEnabled(settings) {
			// The operator asked for traffic to keep flowing while every
			// account is cooling down, so take the account that frees up
			// first instead of failing the client turn outright
			// (upstream decolua/9router PR #130).
			forced, until, ok := h.forceMinCooldownConnection(provider, inCooldown, excludeSet, model, settings)
			if ok {
				conn = forced
				log.Warn("connections", "all accounts in cooldown, forcing the soonest to reset",
					"provider", provider, "conn", forced.ID, "reset", until.UTC().Format(time.RFC3339))
			}
		}

		// Optimistically bind session to the selected connection
		if conn != nil && !isProbe && sessionID != "" && affinityEligible {
			h.getSessionAffinity().Bind(provider, model, sessionID, conn.ID)
		}
		if conn == nil {
			// Every candidate was in cooldown, so say when the first one comes
			// back instead of a bare "all excluded" the caller cannot act on.
			if !cooldownUntil.IsZero() {
				return nil, nil, fmt.Errorf(
					"no available connections for provider: %s (all in cooldown, earliest reset %s)",
					provider, cooldownUntil.UTC().Format(time.RFC3339))
			}
			return nil, nil, fmt.Errorf("no available connections for provider: %s (all excluded)", provider)
		}
	}

	var connData ConnectionData
	if conn.Data != "" {
		parsed, ok := parseConnectionData(conn.Data)
		if !ok {
			return nil, nil, fmt.Errorf("failed to parse connection data: %s", conn.Data)
		}
		connData = parsed
	}
	connData.AuthType = conn.AuthType
	// The dashboard's proxy assignment endpoint (upstream parity) stores the
	// binding in providerSpecificData.proxyPoolId, while the top-level field is
	// what this resolver reads. Accept both so a pool bound from either writer
	// takes effect.
	if connData.ProxyPoolID == "" {
		if poolID, ok := connData.ProviderSpecificData["proxyPoolId"].(string); ok && poolID != "" && poolID != "__none__" {
			connData.ProxyPoolID = poolID
		}
	}

	// providerSpecificData.baseUrl is where the dashboard stores a per-connection
	// endpoint override (the Ollama Local host field, an Azure endpoint, the
	// compatible-node URL). ConnectionData.BaseURL only carries the top-level
	// baseUrl key, so an override written by the newer writer was parsed and then
	// discarded — the request silently fell back to the registry default. Upstream
	// reads the same nested field (open-sse/config/providers.js
	// resolveOllamaLocalHost), so hydrate it here rather than in each caller.
	if connData.BaseURL == "" {
		if override, ok := connData.ProviderSpecificData["baseUrl"].(string); ok {
			if trimmed := strings.TrimSpace(override); trimmed != "" {
				connData.BaseURL = trimmed
			}
		}
	}
	// No per-connection binding: fall back to the pool assigned to the
	// provider itself. It used to be read only for the synthesized no-auth
	// connection, so a stored connection carrying its own key went out
	// directly — the assignment the dashboard shows was never dialled.
	h.applyProviderProxyPool(ctx, &connData, provider, excludePools...)

	return conn, &connData, nil
}

// connectionModelBlocked reports whether a connection is parked for this
// specific model — an active per-model lock or a provider quota cache. An
// empty model means nothing model-scoped applies (upstream parity: the lock
// filter only runs for a model-bearing request).
//
// The lock fields are read from the blob the rotation loop already holds in
// memory: a row fetch per check here ran 2N queries per rotation pass on an
// N-connection pool, each re-reading the same row the loop is iterating.
//
// ignoreRateLimit also lifts the per-model lock and the quota cache for this
// connection: on a custom endpoint the operator knows a model-scoped 429 is
// the same upstream window as everything else, and waiting three lock windows
// out is exactly what the toggle promises not to do. The provider quota cache
// (antigravity/codex) is lifted too — it is the same category of
// wait-the-window-out for this account. The OAuth reauth park stays binding;
// a dead grant answers 401 until re-logged.
func (h *ChatHandler) connectionModelBlocked(c *models.ProviderConnection, provider, model string) bool {
	if model == "" {
		return false
	}
	if ignoresRateLimit(c) {
		return false
	}
	lockKey := canonicalLockModel(provider, model)
	if db.ConnectionModelLockedData(c.Data, lockKey) {
		return true
	}
	if lockKey != model && db.ConnectionModelLockedData(c.Data, model) {
		return true
	}
	return quotaCacheBlocked(provider, c.ID, model)
}

// applyProviderProxyPool binds a provider-level pool to a connection that has
// none of its own. An explicit per-connection binding wins unless that pool is
// in the turn's exclusion set: the bound egress just refused, so retrying it
// would loop. With every pool excluded the binding is dropped and the attempt
// goes direct (errNoUsablePool), which keeps the failover loop moving.
func (h *ChatHandler) applyProviderProxyPool(ctx context.Context, connData *ConnectionData, provider string, excludePools ...map[string]bool) {
	if connData == nil {
		return
	}
	excluded := excludedFrom(excludePools)
	if connData.ProxyPoolID != "" {
		if !excluded[connData.ProxyPoolID] {
			return
		}
		connData.ProxyPoolID = ""
	}
	if poolID, _ := h.resolveProviderProxyPoolID(ctx, provider, excluded); poolID != "" {
		connData.ProxyPoolID = poolID
	}
}

// pinnedConnectionIneligible reports whether a client-pinned connection must
// not serve the request, mirroring the availability filter upstream applies
// before it looks for a preferred connection (src/sse/services/auth.js:100-148):
// disabled rows, explicitly excluded rows, active model locks, and connections
// the provider's strict model assignment does not bind to this model.
func (h *ChatHandler) pinnedConnectionIneligible(ctx context.Context, conn *models.ProviderConnection, excludeIDs []string, model string, serviceKind ...string) (bool, string) {
	if conn == nil {
		return true, "nil connection"
	}
	if conn.IsActive != 1 {
		return true, "disabled"
	}
	if slices.Contains(excludeIDs, conn.ID) {
		return true, "excluded"
	}
	if len(serviceKind) > 0 && serviceKind[0] != "" {
		kind := serviceKind[0]
		if !conn.IsMediaActive(kind) {
			return true, "media disabled for " + kind
		}
	}
	now := time.Now()
	// The reauth and ban parks stay binding even for a flagged
	// connection: neither is repaired by waiting it out.
	if until, ok := bindingParkBlocked(conn, now); ok && until.After(now) {
		return true, "account cooldown until " + until.UTC().Format(time.RFC3339)
	}
	// The quota park is the one ignoreRateLimit lifts.
	if until, ok := accountParkBlocked(conn, now); ok && until.After(now) {
		return true, "account cooldown until " + until.UTC().Format(time.RFC3339)
	}
	if model == "" {
		return false, ""
	}
	lockKey := canonicalLockModel(conn.Provider, model)
	if db.ConnectionModelLockedData(conn.Data, lockKey) {
		return true, "model lock " + lockKey
	}
	if lockKey != model && db.ConnectionModelLockedData(conn.Data, model) {
		return true, "model lock " + model
	}
	if quotaCacheBlocked(conn.Provider, conn.ID, model) {
		return true, "quota cache"
	}

	if !codexAccountServesModel(conn, model) {
		return true, "model not enabled on account"
	}

	settings := h.settingsForRequest(ctx)
	filtered := filterConnectionsForModel(conn.Provider, []*models.ProviderConnection{conn}, model, settings)
	if len(filtered) == 0 {
		return true, "strict model assignment"
	}
	return false, ""
}

// codexAccountServesModel reports whether a codex connection can serve model.
//
// Upstream skips a codex account whose providerSpecificData.enabledModels is a
// non-empty array that does not contain the requested model
// (src/sse/services/auth.js:86-89). The account is subscribed to a subset of
// the catalog, and the ones it is not are rejected by OpenAI with a 400 — so
// this is the one provider the pin gates, never a model-name guess about any
// other provider (AGENTS.md §3.B).
//
// enabledModels is read from providerSpecificData first and from the
// top-level field second, exactly like the /v1/models build
// (models_list.go buildModelsList), because both writers are in the wild.
// An empty or absent list leaves the account unrestricted, and an absent model
// (model == "") skips the check as upstream does.
func codexAccountServesModel(conn *models.ProviderConnection, model string) bool {
	if conn == nil || conn.Provider != "codex" || model == "" {
		return true
	}
	enabled := parseConnectionModelData(conn).EnabledModels()
	if len(enabled) == 0 {
		return true
	}
	return slices.Contains(enabled, model)
}

// filterConnectionsByEnabledModels drops the codex accounts that cannot serve
// the requested model, keeping every other provider's rows untouched.
func filterConnectionsByEnabledModels(provider string, conns []*models.ProviderConnection, model string) []*models.ProviderConnection {
	if provider != "codex" || model == "" {
		return conns
	}
	kept := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if codexAccountServesModel(c, model) {
			kept = append(kept, c)
		}
	}
	return kept
}

// filterExpiredQoderConnections drops qoder/qoder-cn/qoder-team connections
// whose persisted token expiry has passed. Qoder device tokens carry no
// refresh grant, so an expired credential is terminal and must not be selected
// for a request. Rows with no expiry (legacy logins) are kept; every other
// provider is untouched.
func filterExpiredQoderConnections(provider string, conns []*models.ProviderConnection) []*models.ProviderConnection {
	if provider != "qoder" && provider != "qoder-cn" && provider != "qoder-team" {
		return conns
	}
	kept := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if c == nil {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(c.Data), &data); err != nil {
			// Unreadable blob: keep the row rather than drop it on a parse error.
			kept = append(kept, c)
			continue
		}
		if oc := providers.ParseOAuthConnection(data); oc != nil && oc.IsExpired() {
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

// filterConnectionsForServiceKind keeps only connections whose media capability allows serviceKind.
func filterConnectionsForServiceKind(conns []*models.ProviderConnection, serviceKind string) []*models.ProviderConnection {
	if serviceKind == "" {
		return conns
	}
	out := make([]*models.ProviderConnection, 0, len(conns))
	for _, c := range conns {
		if c != nil && c.IsMediaActive(serviceKind) {
			out = append(out, c)
		}
	}
	return out
}

// quotaCacheBlocked reports whether a provider's in-memory quota cache says
// this connection must not serve the request. Each provider keeps its own
// cache, so this dispatches per provider and never crosses them (AGENTS.md
// §3.A strict provider isolation).
//
// Antigravity quota is per model, so it needs the model. Codex quota is
// account-level — one 5h and one 7d window covers every model the account can
// serve — so an exhausted window blocks the whole connection, not one model
// on it.
func quotaCacheBlocked(provider, connectionID, model string) bool {
	switch provider {
	case "antigravity":
		return IsAntigravityModelBlocked(connectionID, model)
	case "codex":
		return IsCodexConnectionExhausted(connectionID)
	}
	return false
}

func (h *ChatHandler) getSessionAffinity() *SessionAffinityStore {
	if h == nil {
		return nil
	}
	h.sessionAffinityMu.Lock()
	defer h.sessionAffinityMu.Unlock()
	if h.SessionAffinity == nil {
		h.SessionAffinity = NewSessionAffinityStore(10000, 2*time.Hour)
	}
	return h.SessionAffinity
}

// GetProviderConfig returns the upstream configuration for a provider.
func (h *ChatHandler) GetProviderConfig(provider string, connData *ConnectionData) (*providers.ProviderConfig, error) {
	return h.getProviderConfigCtx(context.Background(), provider, connData)
}

// getProviderConfig is the context-less twin kept for callers outside the
// request path (and the package's tests); it resolves without a request
// holder, exactly as before.
func (h *ChatHandler) getProviderConfig(provider string, connData *ConnectionData) (*providers.ProviderConfig, error) {
	return h.getProviderConfigCtx(context.Background(), provider, connData)
}

// claudeMessagesRequest reports whether this request travels on a provider's
// Claude Messages lane, judged by the endpoint the caller reached rather than by
// the provider id: the same provider serves both wires on one credential
// (upstream resolveTransport picks the transport matching the client's
// sourceFormat), so the endpoint is what says which lane is in play.
func claudeMessagesRequest(endpoint string) bool {
	return endpoint == "/v1/messages" || endpoint == "/v1/v1/messages"
}

// withClaudeMessagesLane moves a provider that declares a second, Messages-
// shaped endpoint onto it, and stamps the version header that endpoint requires
// (upstream CLAUDE_API_HEADERS). The config and its header map are copied, so
// the shared registry entry is never mutated; the OpenAI lane keeps BaseURL and
// sends no anthropic-version at all.
func withClaudeMessagesLane(cfg *providers.ProviderConfig, connData *ConnectionData) *providers.ProviderConfig {
	if cfg == nil || cfg.ClaudeMessagesURL == "" {
		return cfg
	}
	cloned := *cfg
	// A connection that overrode baseUrl named its own OpenAI route; the
	// provider's Claude endpoint belongs to the registry host, so it is only
	// dialled when the connection did not replace that host.
	if connData == nil || connData.BaseURL == "" {
		cloned.BaseURL = cfg.ClaudeMessagesURL
	}
	cloned.StaticHeaders = providers.WithHeader(cfg.StaticHeaders, "anthropic-version", providers.AnthropicAPIVersion)
	return &cloned
}

// getProviderConfigCtx is getProviderConfig with the request context, so the
// provider-override merge reads the settings row through the request's holder
// instead of paying its own row read.
func (h *ChatHandler) getProviderConfigCtx(ctx context.Context, provider string, connData *ConnectionData) (*providers.ProviderConfig, error) {
	var baseCfg *providers.ProviderConfig

	if connData != nil && connData.BaseURL != "" {
		// The override is completed to a chat-completions route: the dashboard
		// stores a bare host for a self-hosted endpoint (the Ollama Local host
		// field is typed as "http://192.168.1.10:11434"), and a host alone names
		// no route, so the POST used to land on the server root. A URL that
		// already names a route is passed through untouched.
		//
		// A custom node's baseUrl is a PREFIX rather than an endpoint the
		// operator named, so it is completed by a different rule (#768).
		baseURL := CompatibleNodeLaneURL(provider, connectionAPIType(connData), connData.BaseURL)
		if cfg, ok := providers.KnownProviders[provider]; ok {
			cloned := cfg
			cloned.BaseURL = baseURL
			baseCfg = &cloned
		} else {
			baseCfg = &providers.ProviderConfig{
				BaseURL:    baseURL,
				AuthHeader: constants.HeaderAuthorization,
				AuthScheme: constants.AuthSchemeBearer,
			}
		}
	} else if cfg, ok := providers.KnownProviders[provider]; ok {
		// Clone config so per-request headers don't mutate global registry
		cloned := cfg
		baseCfg = &cloned
	} else {
		node, nodeData, err := h.Repo.GetProviderNodeByID(provider)
		if err != nil {
			return nil, fmt.Errorf("failed to look up provider node %s: %w", provider, err)
		}
		if node != nil && nodeData != nil && nodeData.BaseURL != "" {
			baseCfg = &providers.ProviderConfig{
				BaseURL:    CompatibleNodeLaneURL(provider, nodeData.APIType, nodeData.BaseURL),
				AuthHeader: constants.HeaderAuthorization,
				AuthScheme: constants.AuthSchemeBearer,
			}
		}
	}

	// Upstream parity: resolve {accountId} in the transport baseUrl from the
	// connection's providerSpecificData.accountId, with CLOUDFLARE_ACCOUNT_ID
	// as a legacy fallback (open-sse/executors/default.js:181).
	if baseCfg != nil && strings.Contains(baseCfg.BaseURL, "{accountId}") {
		accountID := ""
		if connData != nil {
			if aid, ok := connData.ProviderSpecificData["accountId"].(string); ok && aid != "" {
				accountID = aid
			}
		}
		if accountID == "" {
			accountID = os.Getenv("CLOUDFLARE_ACCOUNT_ID")
		}
		if accountID == "" {
			// Return nil config with a specific error, matching upstream's
			// `${provider} requires accountId in providerSpecificData`.
			// The caller in chat.go reads cfg == nil and produces the user-visible message.
			return nil, fmt.Errorf("cloudflare-ai requires accountId in providerSpecificData (the Account ID field in the dashboard or CLOUDFLARE_ACCOUNT_ID env var)")
		}
		baseCfg.BaseURL = strings.Replace(baseCfg.BaseURL, "{accountId}", accountID, 1)
	}

	if baseCfg == nil {
		return nil, fmt.Errorf("provider %q has no baseUrl in connection data and is not in KnownProviders", provider)
	}

	// A compatible node's wire format comes from the same table its lane comes
	// from (providers.CompatibleNodeWires), so the two cannot drift apart —
	// that drift was the "no choices in OpenAI response" bug: the lane sent
	// the request to /messages while the format machinery still treated the
	// upstream as Chat Completions.
	if format := compatibleNodeFormat(provider); format != "" && baseCfg.Format == "" {
		cloned := *baseCfg
		cloned.Format = format
		baseCfg = &cloned
	}

	// An edge relay pool (vercel/cloudflare/deno/netlify) is not a CONNECT proxy:
	// it forwards on x-relay-target / x-relay-path. It used to be applied here by
	// rewriting BaseURL to the relay host and stamping those headers into
	// StaticHeaders, which made relay support a per-provider convention — every
	// executor that built its own request had to re-apply it by hand, and the
	// ones that did not (trae, zed, windsurf, the embeddings lane) leaked the
	// operator's real IP or sent a provider path to the relay's root.
	//
	// The relay now travels with the connection's client (proxy.RelayTransport),
	// which moves the dial and names the URL the caller actually built. BaseURL
	// therefore stays the real provider endpoint, and this function only records
	// which relay fronts the connection so an executor can opt out of a transport
	// the relay cannot carry.
	if connData != nil {
		relayURL, noProxy := h.resolveEdgeRelay(connData)
		if relayURL != "" && !internalproxy.ShouldBypassNoProxy(baseCfg.BaseURL, noProxy) {
			cloned := *baseCfg
			cloned.RelayURL = relayURL
			baseCfg = &cloned
		}
	}

	// Stamp the pool this connection routed through onto the config, so
	// resilienceProxyKey reads it back and the breaker and semaphore key on
	// provider+pool rather than on the provider alone.
	//
	// Without this the egress component was always "direct": nothing in the
	// production path recorded the pool, only tests fabricated it, so one dead
	// pool still opened the provider's single breaker and took every other
	// egress with it.
	//
	// This is a field on ProviderConfig rather than a HeaderOverrides entry,
	// which is where it used to be expected to live: that map is applied to the
	// outbound request (internal/proxy/openai.go), so an internal key written
	// there is sent to every upstream provider. It follows RelayURL — a
	// gateway-internal value the executors read, never one they forward.
	if connData != nil && connData.ProxyPoolID != "" {
		cloned := *baseCfg
		cloned.ProxyPoolID = connData.ProxyPoolID
		baseCfg = &cloned
	}
	return h.applyProviderOverrides(ctx, provider, h.withClaudeIdentity(provider, h.withClineIdentity(provider, baseCfg))), nil
}

// resolveEdgeRelay returns the edge relay an assigned pool puts in front of a
// connection, plus the pool's noProxy list. An inactive or non-relay pool
// answers "", which leaves the request direct.
func (h *ChatHandler) resolveEdgeRelay(connData *ConnectionData) (relayURL, noProxy string) {
	if connData.ProxyPoolID != "" && h.Repo != nil {
		if pool, err := h.Repo.GetProxyPool(connData.ProxyPoolID); err == nil && pool != nil && pool.IsActive {
			if pool.IsEdgeRelay() {
				relayURL = pool.NextURL()
				noProxy = pool.NoProxy
				logProxyOnce(connData.ProxyPoolID, relayURL, pool.Type)
			}
		}
	}
	if relayURL == "" && connData.ProviderSpecificData != nil {
		if u, ok := connData.ProviderSpecificData["vercelRelayUrl"].(string); ok && u != "" {
			relayURL = u
			if np, ok := connData.ProviderSpecificData["connectionNoProxy"].(string); ok {
				noProxy = np
			}
		}
	}
	return relayURL, noProxy
}

// withClineIdentity stamps the 9Router client identity onto cline/clinepass
// configs (upstream buildClineHeaders). The version comes from the linked
// binary; the registry literal cannot carry it (import cycle), so it is
// applied here per request on the already-cloned config.
func (h *ChatHandler) withClineIdentity(provider string, cfg *providers.ProviderConfig) *providers.ProviderConfig {
	if cfg == nil || (provider != "cline" && provider != "clinepass") {
		return cfg
	}
	cloned := *cfg
	cloned.StaticHeaders = providers.ClineIdentityHeaders(updater.CurrentVersion, cfg.StaticHeaders)
	return &cloned
}

// compatibleNodeLaneURL completes a custom provider node's baseUrl into the
// lane its node type and apiType name, and leaves a URL that already names a
// lane untouched.
//
// Upstream treats a node's baseUrl as a PREFIX and appends the lane
// unconditionally (open-sse/executors/base.js buildUrl: `${normalized}${path}`,
// with the path chosen by resolveOpenAICompatibleApiType). A node pointed at
// https://developer.amd.com.cn/radeon/api/v1 therefore reaches
// /radeon/api/v1/chat/completions there, while this port dialled the base URL
// itself and the upstream answered 404 (#768).
//
// chatCompletionsURL cannot serve this case: it leaves a multi-segment path
// alone, which is correct for the Ollama Local host field — an endpoint the
// operator typed — and wrong for a node, whose baseUrl is a prefix by contract.
// The two rules stay separate for that reason. The bare-host and /v1 shapes
// resolve exactly as they did through chatCompletionsURL, so a node that
// already worked keeps the URL it had.
func CompatibleNodeLaneURL(provider, apiType, baseURL string) string {
	if !isCompatibleNodeProvider(provider) {
		return ChatCompletionsURL(baseURL)
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return baseURL
	}
	// A base URL that already names a lane is used as-is: appending a second
	// one would produce the same 404 this function exists to remove, and a node
	// created before this rule may store the full route.
	for _, lane := range compatibleNodeLanes {
		if strings.HasSuffix(base, lane) {
			return base
		}
	}
	lane := compatibleNodeLane(provider, apiType)
	// A URL naming no path, or only a version prefix, still needs the /v1 that
	// makes the prefix an API root — the same completion chatCompletionsURL
	// applies to the Ollama Local host field.
	if compatibleNodeNeedsVersionPrefix(base) {
		return base + "/v1" + lane
	}
	return base + lane
}

// compatibleNodeNeedsVersionPrefix reports whether a base URL carries no path
// beyond its authority, so the /v1 prefix is still missing.
func compatibleNodeNeedsVersionPrefix(base string) bool {
	_, rest, found := strings.Cut(base, "://")
	if !found {
		return true
	}
	_, path, _ := strings.Cut(rest, "/")
	return strings.Trim(path, "/") == ""
}

// compatibleNodeLanes are the routes a custom node baseUrl may already name.
// A base ending in one of them is an endpoint, not a prefix. The list is the
// parent's chatCompletionsURL route table rather than only the three lanes this
// function appends: a node that already stored /v1/chat, /v1/completions or an
// Ollama-shaped /api/chat was dialled as configured before this rule existed,
// and appending a lane behind one of those would turn a working node into a
// doubled path.
var compatibleNodeLanes = []string{
	"/chat/completions", "/messages", "/responses", "/completions",
	"/chat", "/embeddings", "/api/chat", "/api/generate",
}

// compatibleNodeLane is the route a node of this type and apiType serves,
// read from providers.CompatibleNodeWires — the same table getProviderConfig
// stamps the wire format from, so the lane a request dials and the format the
// translators speak can never disagree again. An openai-compatible node picks
// between Chat Completions and Responses from its apiType — the same mapping
// upstream's buildUrl applies, including its fallback: when no apiType is
// stored, upstream reads the node id (resolveOpenAICompatibleApiType returns
// "responses" for a provider id containing "responses"). A connection row
// written before the apiType sync landed carries no apiType, and a responses
// node created then has only its id to say so.
//
// A custom-embedding node's declared lane is the chat route: the embeddings
// handler derives its own URL from this one (buildEmbeddingsURL swaps
// /chat/completions for /embeddings), so producing /embeddings here would
// append it twice.
func compatibleNodeLane(provider, apiType string) string {
	wire, ok := nodeWireOf(provider)
	if !ok {
		// Not a node id: the caller (compatibleNodeLaneURL) guards this, and
		// chatCompletionsURL's shape rule is the historical default.
		return "/chat/completions"
	}
	if compatibleNodeFormat(provider) == "" {
		switch {
		case apiType == compatibleAPITypeResponses:
			return "/responses"
		case apiType == "" && strings.Contains(provider, compatibleAPITypeResponses):
			return "/responses"
		}
	}
	return wire.Lane
}

// compatibleAPITypeResponses is the stored apiType of an openai-compatible node
// whose upstream speaks the Responses API (upstream resolveOpenAICompatibleApiType).
const compatibleAPITypeResponses = "responses"

// nodeWireOf returns the wire contract of the custom node type behind a
// provider id ("anthropic-compatible-<id>" → the "anthropic-compatible"
// entry) and whether the id is a compatible node at all. The map's keys are
// mutually exclusive prefixes, so the match is deterministic.
func nodeWireOf(provider string) (providers.NodeWire, bool) {
	for nodeType, wire := range providers.CompatibleNodeWires {
		if strings.HasPrefix(provider, nodeType+"-") {
			return wire, true
		}
	}
	return providers.NodeWire{}, false
}

// isCompatibleNodeProvider reports whether a provider id belongs to a custom
// endpoint the operator registered, matching the node shapes the create
// handler composes (provider_node_id.go) — derived from
// providers.CompatibleNodeWires so detection cannot outgrow the wire table.
func isCompatibleNodeProvider(provider string) bool {
	_, ok := nodeWireOf(provider)
	return ok
}

// compatibleNodeFormat reports the format a custom node's upstream speaks
// ("" = OpenAI Chat Completions).
func compatibleNodeFormat(provider string) string {
	wire, ok := nodeWireOf(provider)
	if !ok {
		return ""
	}
	return wire.Format
}

// connectionAPIType reads the apiType the dashboard stores on a compatible
// node's connection, which is kept in sync with the node on create and update.
// An absent value means Chat Completions, the same default upstream applies.
func connectionAPIType(connData *ConnectionData) string {
	if connData == nil || connData.ProviderSpecificData == nil {
		return ""
	}
	apiType, _ := connData.ProviderSpecificData["apiType"].(string)
	return apiType
}

// ChatCompletionsURL completes a configured endpoint into the chat-completions
// route, and leaves one that already names a route untouched.
//
// Exported because the dashboard's node/key probes run the same request the
// chat path will run, and a probe that completes the base URL differently
// reports a working node as broken (or the reverse).
//
// A configured endpoint arrives in one of two shapes: the full route, or a bare
// host — the compatible-node baseUrl and the Ollama Local host field both take
// this form, and a dotted IP is the common case ("http://192.168.1.10:11434").
// A bare host names no route upstream, so the gateway's /v1 is what makes it a
// chat endpoint.
//
// Detection is by shape, not by guessing whether the last path segment looks
// like a filename: an early version did that and exempted exactly the dotted-IP
// host it existed to fix. A URL whose path ends in a version prefix (/v1, and
// the /v1beta Google uses) is that prefix plus the route. The version may sit
// behind a vendor segment — an OpenAI-compatible provider publishes its base as
// "https://anyrouter.dev/api/v1" — so the trailing segment decides, not the
// whole path; a path that ends in any other segment is taken to be an endpoint
// the operator chose, and is left alone rather than having /v1 appended behind
// it.
func ChatCompletionsURL(baseURL string) string {
	url := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if url == "" {
		return baseURL
	}
	for _, route := range []string{
		"/chat/completions", "/messages", "/responses", "/completions",
		"/chat", "/embeddings", "/api/chat", "/api/generate",
	} {
		if strings.HasSuffix(url, route) {
			return url
		}
	}
	// Split off the scheme and authority, then decide from the path's last
	// segment: no path at all, or a path ending in a version prefix, means
	// nothing named an endpoint and the route is appended behind the prefix
	// that is there.
	_, rest, found := strings.Cut(url, "://")
	if !found {
		return url + "/v1/chat/completions"
	}
	_, path, _ := strings.Cut(rest, "/")
	trimmed := strings.Trim(path, "/")
	last := ""
	if trimmed != "" {
		last = trimmed[strings.LastIndex(trimmed, "/")+1:]
	}
	switch {
	case trimmed == "":
		return url + "/v1/chat/completions"
	case isVersionPrefix(last):
		// Already versioned ("https://host/v1", "https://host/api/v1"): the
		// lane is the prefix plus the route, not a second prefix.
		return url + "/chat/completions"
	default:
		// A path ending in a named segment is an endpoint the operator chose;
		// appending behind it would only produce a 404.
		return url
	}
}

// isVersionPrefix reports whether a path segment is only an API version, as in
// "/v1", "/v2", or Gemini's "/v1beta". Anything else names an endpoint of its
// own and must not be treated as a prefix.
func isVersionPrefix(segment string) bool {
	rest, ok := strings.CutPrefix(segment, "v")
	if !ok {
		return false
	}
	digits, _ := strings.CutSuffix(rest, "beta")
	return isDigits(digits)
}

// isDigits reports whether s is non-empty and every character is an ASCII digit.
func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// applyProviderOverrides merges the operator's stored header overrides for a
// provider into a per-request config.
//
// This is the single injection point: every executor builds its outbound
// headers from cfg, so merging here reaches all of them without each one
// learning the feature. It is also after the relay rewrite, so a relay's own
// headers are on the table the override wins over — which is what upstream's
// executor-level merge does too.
//
// The overrides are recorded twice, on purpose. Folding them into
// StaticHeaders is what every forwarder already reads, so nothing that builds
// its own header map from that field changes behaviour. Carrying them in
// HeaderOverrides as well lets a forwarder that assembles the map itself
// (CodeBuddy rebuilds the full channel-verification set) re-apply them after
// its own values, which is the order upstream uses
// (open-sse/executors/base.js:132). Without the second copy such an executor
// silently replaces an override the dashboard accepted.
func (h *ChatHandler) applyProviderOverrides(ctx context.Context, provider string, cfg *providers.ProviderConfig) *providers.ProviderConfig {
	if cfg == nil || h.Repo == nil {
		return cfg
	}
	stored, err := h.Repo.GetProviderOverrideForRequest(ctx, ProviderOverrideKey(provider))
	if err != nil || stored == nil || len(stored.Headers) == 0 {
		return cfg
	}
	merged := *cfg
	merged.StaticHeaders = providers.MergeHeaderOverrides(cfg.StaticHeaders, stored.Headers)
	merged.HeaderOverrides = stored.Headers
	return &merged
}

// ProviderOverrideKey resolves the settings key one provider's overrides are
// stored under. The dashboard writes the canonical registry id (upstream keys
// everything by `resolveProviderAlias(id)`), while the request path knows a
// connection's provider as the alias a model id carries — `cc/claude-opus-4-5`
// arrives as `claude`, the alias, not the canonical id. Both sides therefore
// canonicalize, which is what makes one entry answer for both spellings.
//
// A custom provider node's id has no alias mapping, so it resolves to itself.
func ProviderOverrideKey(provider string) string {
	if provider == "" {
		return provider
	}
	return providers.ResolveAlias(provider)
}

// ExtractAPIKey gets the API key from a connection's data.
func ExtractAPIKey(connData *ConnectionData) string {
	return extractAPIKey(connData)
}

func extractAPIKey(connData *ConnectionData) string {
	if connData.APIKey != "" {
		return connData.APIKey
	}
	return connData.AccessToken
}

// resolveProviderAuthToken picks which credential a provider must actually send.
// Kiro is the only provider where both fields can be present and the right one
// is not the API key: upstream (open-sse/executors/kiro.js buildHeaders) uses the
// apiKey solely for `authMethod: "api_key"` connections and the OAuth
// accessToken everywhere else. Sending the wrong one makes CodeWhisperer answer
// 403 "The bearer token included in the request is invalid." even though the
// access token is perfectly valid.
func resolveProviderAuthToken(provider string, connData *ConnectionData, current string) string {
	if connData == nil {
		return current
	}
	// Antigravity / gemini-cli authenticate with the OAuth access token only;
	// apiKey there is a copy written at login that a refresh may not have
	// rotated. Preferring it sent a stale token on every request, so each turn
	// answered 401 and forced a refresh (oauth.SyncMirroredAPIKey heals the row).
	if oauth.IsAccessTokenOnlyProvider(provider) {
		if connData.AccessToken != "" {
			return connData.AccessToken
		}
		return current
	}
	if provider != "kiro" {
		return current
	}
	authMethod, _ := connData.ProviderSpecificData["authMethod"].(string)
	if authMethod == "api_key" && connData.APIKey != "" {
		return connData.APIKey
	}
	if connData.AccessToken != "" {
		return connData.AccessToken
	}
	if connData.APIKey != "" {
		return connData.APIKey
	}
	return current
}

// NormalizeProviderToken normalizes credentials for providers with specific token requirements.
// Only Cline OAuth tokens — WorkOS JWTs (base64url "eyJ…" with a dot) — take
// the "workos:" prefix; ClinePass API keys (e.g. "clp_…") ride plain Bearer
// (upstream parity: open-sse/shared/clineAuth.js getClineAccessToken).
func NormalizeProviderToken(provider, token string) string {
	if (provider == "cline" || provider == "clinepass") && token != "" {
		t := strings.TrimSpace(token)
		if isClineWorkOSJWT(t) {
			return "workos:" + t
		}
		return t
	}
	return token
}

// isClineWorkOSJWT reports whether token looks like a Cline OAuth WorkOS JWT:
// base64url "eyJ…" header followed by a dot (upstream parity:
// open-sse/shared/clineAuth.js getClineAccessToken). Non-JWT ClinePass API
// keys (e.g. "clp_…") fail this check and ride plain Bearer.
func isClineWorkOSJWT(token string) bool {
	if strings.HasPrefix(token, "workos:") || !strings.HasPrefix(token, "eyJ") {
		return false
	}
	dot := strings.IndexByte(token, '.')
	if dot <= 3 {
		return false
	}
	for i := 0; i < dot; i++ {
		c := token[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func extractAssignedModel(dataStr string) string {
	if dataStr == "" {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(dataStr), &m); err != nil {
		return ""
	}
	if am, ok := m["assignedModel"].(string); ok && am != "" {
		return am
	}
	if fm, ok := m["freebuffModel"].(string); ok && fm != "" {
		return fm
	}
	if psd, ok := m["providerSpecificData"].(map[string]any); ok {
		if am, ok := psd["assignedModel"].(string); ok && am != "" {
			return am
		}
		if fm, ok := psd["freebuffModel"].(string); ok && fm != "" {
			return fm
		}
	}
	return ""
}

func filterConnectionsForModel(provider string, connections []*models.ProviderConnection, model string, settings *db.SettingsData) []*models.ProviderConnection {
	if settings == nil || settings.ProviderStrategies == nil || model == "" {
		return connections
	}
	strat, ok := settings.ProviderStrategies[provider]
	if !ok || !strat.StrictModelAssignment {
		return connections
	}

	var filtered []*models.ProviderConnection
	for _, c := range connections {
		if c == nil {
			continue
		}
		if extractAssignedModel(c.Data) == model {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

// canonicalLockModel normalizes model names for providers sharing a backend
// quota/capacity pool (such as Antigravity gemini-3.8-flash-low/high -> gemini-3.8-flash-tiered).
func canonicalLockModel(provider, model string) string {
	if model == "" {
		return ""
	}
	if provider == "antigravity" {
		return translator.NormalizeAntigravityModel(model)
	}
	return model
}

// ApplyConnectionStrategy rotates candidate connections according to the provider's configured strategy.
func (h *ChatHandler) ApplyConnectionStrategy(conns []*models.ProviderConnection, strat db.ProviderStrategy) []*models.ProviderConnection {
	return h.applyConnectionStrategy(conns, strat)
}

func (h *ChatHandler) applyConnectionStrategy(conns []*models.ProviderConnection, strat db.ProviderStrategy) []*models.ProviderConnection {
	if len(conns) <= 1 {
		return conns
	}

	switch strings.ToLower(strings.TrimSpace(strat.RotateStrategy)) {
	case "round-robin", "roundrobin", "sticky":
		stickyLimit := strat.StickyLimit
		if stickyLimit <= 0 {
			stickyLimit = 1
		}
		return h.selectByRecency(conns, stickyLimit)

	case "random":
		offset := rand.IntN(len(conns))
		rotated := make([]*models.ProviderConnection, len(conns))
		for i := range conns {
			rotated[i] = conns[(offset+i)%len(conns)]
		}
		return rotated

	case "least-busy", "leastbusy":
		// Spread a burst across keys by current load instead of by position:
		// the in-flight counts are the ones the forward path noted for turns
		// still running, so a long streaming reply keeps its key out of the
		// next pick (see leastbusy.go).
		return leastBusy.order(conns)

	default:
		// "none", "fallback", or empty: keep DB priority order
		return conns
	}
}

// selectByRecency implements persistent round-robin, ported from upstream
// getProviderCredentials (src/sse/services/auth.js:151-189). Upstream keeps no
// in-memory rotation index: it picks the most recently used row, holds it while
// its consecutive-use count is below the sticky limit, otherwise moves to the
// least recently used one, and writes the winner's stamp back. The Go port
// instead held a positional index keyed only by provider, which reset to the
// top account on every restart and advanced on every internal selection rather
// than once per request.
func (h *ChatHandler) selectByRecency(conns []*models.ProviderConnection, stickyLimit int) []*models.ProviderConnection {
	// Most recently used wins the tie-break by list order, which is priority
	// order, so two rows stamped in the same second rotate deterministically.
	currentIdx := -1
	for i, c := range conns {
		if c == nil || c.LastUsedAt == nil {
			continue
		}
		if currentIdx < 0 || *conns[currentIdx].LastUsedAt <= *c.LastUsedAt {
			currentIdx = i
		}
	}

	winner := -1
	consecutive := 1
	if currentIdx >= 0 {
		count := 0
		if conns[currentIdx].ConsecutiveUseCount != nil {
			count = *conns[currentIdx].ConsecutiveUseCount
		}
		if count < stickyLimit {
			// Still inside the sticky window: keep serving the same account.
			winner = currentIdx
			consecutive = count + 1
		}
	}

	if winner < 0 {
		// Least recently used; a row that has never served sorts first, and
		// rows stamped in the same pass keep priority order.
		var oldest *string
		for i, c := range conns {
			if c == nil {
				continue
			}
			if c.LastUsedAt == nil {
				winner = i
				oldest = nil
				break
			}
			if oldest == nil || *c.LastUsedAt < *oldest {
				winner = i
				oldest = c.LastUsedAt
			}
		}
		consecutive = 1
	}

	// Fall back to the largest stamp already in the pool rather than a bare
	// clock read: if the write fails, the in-memory row still has to advance
	// past its neighbours, or this same request's rotation would repeat on the
	// next pick.
	highest := ""
	for _, c := range conns {
		if c != nil && c.LastUsedAt != nil && *c.LastUsedAt > highest {
			highest = *c.LastUsedAt
		}
	}
	stamp := db.NextRotationStamp(highest)
	if h.Repo != nil {
		persisted, err := h.Repo.TouchConnectionRotation(conns[winner].ID, consecutive)
		if err != nil {
			log.Warn("connections", "persist round-robin stamp failed", "conn", conns[winner].ID, "error", err)
		} else {
			stamp = persisted
		}
	}
	conns[winner].LastUsedAt = &stamp
	conns[winner].ConsecutiveUseCount = &consecutive

	rotated := make([]*models.ProviderConnection, 0, len(conns))
	rotated = append(rotated, conns[winner])
	for i, c := range conns {
		if i != winner {
			rotated = append(rotated, c)
		}
	}
	return rotated
}
