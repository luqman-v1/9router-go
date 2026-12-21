package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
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

// getBestConnectionWithContext runs the exclusive-lease fence around the
// selection: a fenced request must hold the lease it presents and is pinned
// to it, and the connection the selection settles on is claimed for the
// lease's TTL before the request may use it.
func (h *ChatHandler) getBestConnectionWithContext(ctx context.Context, provider string, connectionID string, excludeIDs []string, model string, excludePools ...map[string]bool) (*models.ProviderConnection, *ConnectionData, error) {
	connectionID, leaseErr := applyExclusiveLeaseFence(ctx, connectionID)
	if leaseErr != nil {
		return nil, nil, leaseErr
	}
	conn, connData, err := h.selectConnection(ctx, provider, connectionID, excludeIDs, model, excludePools...)
	if err != nil {
		return nil, nil, err
	}
	if leaseErr := claimForRequest(exclusiveLeaseFromContext(ctx), conn.ID); leaseErr != nil {
		return nil, nil, leaseErr
	}
	return conn, connData, nil
}

func (h *ChatHandler) selectConnection(ctx context.Context, provider string, connectionID string, excludeIDs []string, model string, excludePools ...map[string]bool) (*models.ProviderConnection, *ConnectionData, error) {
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
		// Auxiliary activity fails closed on a leased connection. A probe, a
		// ping or an unmanaged client pin must not spend the lessee's account:
		// the boundary is exactly the leased check, no eligibility carve-out
		// (spec: isConnectionUnavailableToAuxiliaryActivity). The owner's own
		// lease passes through to the fence below.
		if holder := exclusiveLeases.holderOf(connectionID); holder != nil && !leaseOwns(exclusiveLeaseFromContext(ctx), holder) {
			return nil, nil, leaseRefusal(http.StatusConflict, leaseReasonCapUnavail,
				"connection "+connectionID+" is exclusively leased")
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
			invalidateLeaseForPinDrop(ctx, reason)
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

		// A pooled Azure deployment routes to the connection that owns it;
		// unlisted models keep every connection (upstream auth.js, 0641ab75).
		connections = filterAzureDeploymentPools(provider, connections, model)
		if len(connections) == 0 {
			return nil, nil, fmt.Errorf("no azure connection owns deployment %s", model)
		}

		// Qoder has no refresh grant: an expired device token is terminal, so a
		// credential past its persisted expiresAt must be skipped here rather
		// than handed to the executor to fail upstream. Only qoder/qoder-cn are
		// affected; a legacy row with a null expiry stays usable.
		connections = filterExpiredQoderConnections(provider, connections)
		if len(connections) == 0 {
			return nil, nil, fmt.Errorf("no active connections for provider: %s", provider)
		}

		// Tag-based routing (issue #2677, upstream tagRouter.ts): a request
		// carrying metadata.tags narrows the eligible pool before the strategy
		// orders it. Untagged requests keep every connection; a tagged request
		// that matches nothing is a real refusal, not a silent broadening.
		if rt := routingTagsFromContext(ctx); rt.armed() {
			connections = filterConnectionsByRoutingTags(connections, rt)
			if len(connections) == 0 {
				return nil, nil, fmt.Errorf("no connection for provider %s matches routing tags %s", provider, strings.Join(rt.tags, ","))
			}
		}

		// A leased connection is invisible to everyone but its owner. The
		// occupancy filter sits before the strategy so no rotation step — and no
		// session-affinity pin — can spend the lessee's account (spec:
		// getExclusiveLeaseOccupancy filtering the candidate list).
		connections = exclusiveLeases.filterCandidates(connections, leaseOwnerOf(ctx))
		if len(connections) == 0 {
			// Every candidate is leased by someone else: the capacity
			// refusal names the lease, because "no active connections"
			// would read as an empty provider (spec:
			// LEASE_CAPACITY_UNAVAILABLE with the soonest expiry).
			return nil, nil, leaseErrorWithRetry(leaseRefusal(http.StatusTooManyRequests, leaseReasonCapUnavail,
				"exclusive managed session capacity is temporarily unavailable"),
				exclusiveLeases.retryAfter())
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
		var rateLimitCooldownUntil time.Time
		var inCooldown []*models.ProviderConnection
		now := time.Now()

		var strat db.ProviderStrategy
		hasStrat := false
		affinityEligible := false
		// A provider that binds conversations to accounts (free-pi) must pin
		// the conversation to its opening account regardless of the rotation
		// strategy: with affinity gated on round-robin/sticky only, an unset
		// or "none" strategy let turn 2 land on another account, which
		// upstream refuses as an ownership 403 no session rotation can repair.
		bindsConversations := providers.BindsConversations(provider)
		if settings != nil {
			strat = connRotationStrategy(settings, provider)
			hasStrat = strat.RotateStrategy != "" && strat.RotateStrategy != "none"
			affinityEligible = isAffinityEligibleStrategy(strat.RotateStrategy) || bindsConversations
		} else {
			affinityEligible = bindsConversations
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
				// A conversation-bound provider's binding is exempt: the bound
				// account still owns the conversation while it cools down, and
				// evicting here handed the next turn to an account upstream
				// refuses. The binding survives; this turn rotates without it
				// and the pinned owner takes the conversation back when its
				// park expires.
				if conn == nil && !bindsConversations {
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
			connections = filterCodexQuotaExhausted(ctx, provider, connections)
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
					if until, locked := connectionModelLockUntil(c, provider, model); locked {
						cooldownUntil = earliestNonZeroTime(cooldownUntil, until)
						rateLimitCooldownUntil = earliestNonZeroTime(rateLimitCooldownUntil, until)
						continue
					}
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
							cooldownUntil = earliestNonZeroTime(cooldownUntil, until)
							rateLimitCooldownUntil = earliestNonZeroTime(rateLimitCooldownUntil, until)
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

		// Optimistically bind session to the selected connection. A
		// conversation-bound provider records the opener as a pinned
		// ownership fact (see BindPinned); every other provider keeps the
		// ordinary, evictable cache hint.
		if conn != nil && !isProbe && sessionID != "" && affinityEligible {
			if bindsConversations {
				h.getSessionAffinity().BindPinned(provider, model, sessionID, conn.ID)
			} else {
				h.getSessionAffinity().Bind(provider, model, sessionID, conn.ID)
			}
		}
		if conn == nil {
			// Every candidate was in cooldown, so say when the first one comes
			// back instead of a bare "all excluded" the caller cannot act on.
			if !cooldownUntil.IsZero() {
				return nil, nil, &connectionsInCooldownError{
					Provider:       provider,
					ResetAt:        cooldownUntil,
					RateLimitReset: rateLimitCooldownUntil,
				}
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
// connectionsInCooldownError reports that every candidate connection for a
// provider is parked until at least ResetAt. Its Error string matches the
// pre-existing plain error verbatim. RateLimitReset is non-zero when at
// least one candidate was skipped for a rate-limit or per-model cooldown
// (as opposed to an OAuth reauth or account-ban park).
type connectionsInCooldownError struct {
	Provider       string
	ResetAt        time.Time
	RateLimitReset time.Time
}

func (e *connectionsInCooldownError) Error() string {
	return fmt.Sprintf(
		"no available connections for provider: %s (all in cooldown, earliest reset %s)",
		e.Provider, e.ResetAt.UTC().Format(time.RFC3339))
}

func earliestNonZeroTime(cur, candidate time.Time) time.Time {
	if candidate.IsZero() {
		return cur
	}
	if cur.IsZero() || candidate.Before(cur) {
		return candidate
	}
	return cur
}

func cooldownUpstreamError(resetAt time.Time) *upstreamError {
	ue := &upstreamError{
		StatusCode: http.StatusTooManyRequests,
		Body:       []byte(`{"error":{"message":"all connections for this provider are rate-limited","type":"rate_limit_error","code":429}}`),
		Local:      true,
	}
	if wait := time.Until(resetAt); wait > 0 {
		sec := max(ceilSeconds(wait), 1)
		ue.Header = http.Header{"Retry-After": []string{strconv.Itoa(sec)}}
	}
	return ue
}

func recordComboConnPickError(err error, provider, model string, retry *passRetry, lastErr **upstreamError) {
	if refusal, blocked := providerLimitRefusal(err); blocked {
		log.Info("combo", "provider node unusable, next candidate",
			"provider", provider, "model", model, "axis", refusal.Axis)
		var refusedErr *upstreamError
		if errors.As(err, &refusedErr) && refusedErr != nil {
			*lastErr = refusedErr
		}
		return
	}
	var cooldownErr *connectionsInCooldownError
	if errors.As(err, &cooldownErr) && !cooldownErr.RateLimitReset.IsZero() {
		ue := cooldownUpstreamError(cooldownErr.RateLimitReset)
		retry.note(ue)
		if *lastErr == nil {
			*lastErr = ue
		}
		return
	}
	var ue *upstreamError
	if errors.As(err, &ue) && ue != nil {
		retry.note(ue)
		if *lastErr == nil {
			*lastErr = ue
		}
	}
}

func connectionModelLockUntil(c *models.ProviderConnection, provider, model string) (time.Time, bool) {
	if c == nil || model == "" || ignoresRateLimit(c) {
		return time.Time{}, false
	}
	lockKey := canonicalLockModel(provider, model)
	if until, locked := db.ConnectionModelLockUntilData(c.Data, lockKey); locked {
		return until, true
	}
	if lockKey != model {
		if until, locked := db.ConnectionModelLockUntilData(c.Data, model); locked {
			return until, true
		}
	}
	return time.Time{}, false
}

func (h *ChatHandler) connectionModelBlocked(c *models.ProviderConnection, provider, model string) bool {
	if _, locked := connectionModelLockUntil(c, provider, model); locked {
		return true
	}
	if model == "" || ignoresRateLimit(c) {
		return false
	}
	return quotaCacheBlocked(provider, c.ID, model)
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

	// Tag-based routing (issue #2677, upstream tagRouter.ts): a request
	// carrying metadata.tags must not be served by a connection the steer
	// excludes — the per-candidate gate keeps every dispatch path that pins
	// a candidate (the account-fallback loop, the combo loops) behind the
	// same filter the strategy pool applies.
	if rt := routingTagsFromContext(ctx); rt.armed() && !matchesRoutingTags(connectionRoutingTags(conn), rt.tags, rt.matchMode) {
		return true, "routing tags " + strings.Join(rt.tags, ",")
	}

	settings := h.settingsForRequest(ctx)
	filtered := filterConnectionsForModel(conn.Provider, []*models.ProviderConnection{conn}, model, settings)
	if len(filtered) == 0 {
		return true, "strict model assignment"
	}
	return false, ""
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
