package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/models"
)

// Exclusive connection leases.
//
// Port of the OmniRoute isolation contract (src/lib/exclusiveLeaseIsolation.ts,
// src/lib/db/exclusiveConnectionLeases.ts,
// src/sse/services/exclusiveConnectionLeasePolicy.ts and
// src/sse/services/leaseContext.ts — a sanctioned operator-behavior reference
// per AGENTS.md, not upstream parity). An API key carrying the
// `lease:exclusive` scope leases one connection at a time:
//
//   - The leased connection is unavailable to every other caller: unmanaged
//     requests rotate past it and auxiliary activity (probes, pings, media
//     pins) refuses it fail-closed instead of spending the lessee's account.
//   - The owner's own requests stay pinned to its leased connection for the
//     lease TTL, which is what makes a managed session sticky.
//   - A request that presents a lease generation is fenced: it must hold the
//     lease it claims, on the connection it asks for.
//
// State is per-process, like the sticky and least-busy tables beside it
// (single-process assumption: two processes serving one provider each keep
// their own leases). A lease never outlives its TTL, so a crashed holder
// stops blocking others without manual cleanup; each request releases its
// own lease when it ends.

const (
	leaseOwnerHeader      = "X-OmniRoute-Lease-Owner"
	leaseGenerationHeader = "X-OmniRoute-Lease-Generation"

	// leaseExclusiveScope is the key-metadata scope that puts a key in the
	// leasing class. Every other key is unmanaged traffic: it never holds a
	// lease and simply skips connections someone else leased.
	leaseExclusiveScope = "lease:exclusive"

	// Lease TTL bounds, mirrored from the spec so a lease held by a live
	// session still outlives a slow turn, and a dead one frees the account
	// within minutes.
	defaultLeaseTTL = 120 * time.Second
	minLeaseTTL     = time.Second
	maxLeaseTTL     = 30 * time.Minute
)

// leaseOwnerPattern is the canonical owner-id shape the spec defines: a
// client-generated id, never a secret.
var leaseOwnerPattern = regexp.MustCompile(`^vlo_[A-Za-z0-9_-]{43}$`)

// Lease end reasons from the spec. The reason rides on the record so a lease
// that ended mid-session is legible in the logs.
const (
	leaseReasonCancelled  = "CLIENT_CANCELLED"
	leaseReasonIneligible = "CONNECTION_INELIGIBLE"
	leaseReasonHealth     = "HEALTH_OR_COOLDOWN"
	leaseReasonOwnerExit  = "OWNER_EXIT"
	leaseReasonTTLExpired = "TTL_EXPIRED"
)

// Refusal codes the spec answers lease failures with.
const (
	leaseReasonCapUnavail  = "LEASE_CAPACITY_UNAVAILABLE"
	leaseReasonRequired    = "LEASE_REQUIRED"
	leaseReasonFenceStale  = "LEASE_FENCE_STALE"
	leaseReasonMismatch    = "LEASE_CONNECTION_MISMATCH"
	leaseReasonConfig      = "LEASE_KEY_CONFIGURATION_INVALID"
	leaseReasonContextBad  = "LEASE_CONTEXT_INVALID"
	leaseReasonContextNeed = "LEASE_CONTEXT_REQUIRED"
	leaseReasonNotAllowed  = "LEASE_CONNECTION_NOT_ALLOWED"
)

// exclusiveLease is one active holder record: the owner identity, the
// connection it holds, the generation the claim was minted at and the TTL
// deadline. Held in memory only.
type exclusiveLease struct {
	ownerID    string
	apiKeyID   string
	generation int
	connID     string
	expiresAt  time.Time
	endReason  string
}

// exclusiveLeaseTracker is the process-wide lease table.
type exclusiveLeaseTracker struct {
	mu      sync.Mutex
	byConn  map[string]*exclusiveLease
	byOwner map[string]*exclusiveLease
	genSeq  map[string]int
	now     func() time.Time // swapped by tests
}

var exclusiveLeases = newExclusiveLeaseTracker()

func newExclusiveLeaseTracker() *exclusiveLeaseTracker {
	return &exclusiveLeaseTracker{
		byConn:  make(map[string]*exclusiveLease),
		byOwner: make(map[string]*exclusiveLease),
		genSeq:  make(map[string]int),
		now:     time.Now,
	}
}

func resetExclusiveLeasesForTest() {
	exclusiveLeases = newExclusiveLeaseTracker()
}

// pruneLocked drops expired leases. A lease past its TTL reads as absent, so
// a crashed holder never wedges an account.
func (t *exclusiveLeaseTracker) pruneLocked(now time.Time) {
	for id, l := range t.byConn {
		if !l.expiresAt.After(now) {
			l.endReason = leaseReasonTTLExpired
			delete(t.byConn, id)
			if t.byOwner[l.ownerID] == l {
				delete(t.byOwner, l.ownerID)
			}
		}
	}
}

// holderOf returns the live lease on a connection, or nil.
func (t *exclusiveLeaseTracker) holderOf(connID string) *exclusiveLease {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(t.now())
	return t.byConn[connID]
}

// activeFor returns the owner's live lease, or nil.
func (t *exclusiveLeaseTracker) activeFor(ownerID string) *exclusiveLease {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(t.now())
	return t.byOwner[ownerID]
}

// generationForTest exposes the generation minted for an owner's lease.
func exclusiveLeaseGenerationForTest(ownerID string) string {
	l := exclusiveLeases.activeFor(ownerID)
	if l == nil {
		return ""
	}
	return leaseGenerationString(l.generation)
}

func leaseGenerationString(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// retryAfterLocked is the earliest live expiry: the soonest any leased
// account frees up. Caller holds the lock.
func (t *exclusiveLeaseTracker) retryAfterLocked() string {
	var soonest time.Time
	for _, l := range t.byConn {
		if soonest.IsZero() || l.expiresAt.Before(soonest) {
			soonest = l.expiresAt
		}
	}
	if soonest.IsZero() {
		return ""
	}
	return soonest.UTC().Format(time.RFC3339)
}

// claim result kinds, mirroring the spec's acquire outcomes.
const (
	leaseClaimAcquired = "ACQUIRED"
	leaseClaimReused   = "REUSED"
	leaseClaimBusy     = "CONNECTION_BUSY"
)

// claim binds (or re-binds) a connection to an owner for the lease TTL.
// An owner already holding a different connection transitions: the old lease
// ends (conndition-ineligible by default) and the new one takes its place.
func (t *exclusiveLeaseTracker) claim(ownerID, apiKeyID, connID, reason string) (string, *exclusiveLease) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.pruneLocked(now)
	expires := now.Add(clampLeaseTTL(defaultLeaseTTL))
	if active := t.byOwner[ownerID]; active != nil {
		if active.connID == connID {
			active.expiresAt = expires
			return leaseClaimReused, active
		}
		// The old lease ends first: an owner holds exactly one connection.
		active.endReason = reason
		delete(t.byConn, active.connID)
		delete(t.byOwner, ownerID)
	}
	if holder := t.byConn[connID]; holder != nil {
		return leaseClaimBusy, holder
	}
	t.genSeq[ownerID]++
	l := &exclusiveLease{
		ownerID:    ownerID,
		apiKeyID:   apiKeyID,
		generation: t.genSeq[ownerID],
		connID:     connID,
		expiresAt:  expires,
	}
	t.byConn[connID] = l
	t.byOwner[ownerID] = l
	return leaseClaimAcquired, l
}

// end closes an owner's live lease only when its generation still matches, so
// a request that already lost or never held the lease can never close the
// newer one. Minted generations start at 1, so a release that captured no
// generation (the request never claimed) matches nothing.
func (t *exclusiveLeaseTracker) end(ownerID string, generation int, reason string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	active := t.byOwner[ownerID]
	if active == nil {
		return false
	}
	if active.generation != generation {
		return false
	}
	active.endReason = reason
	delete(t.byConn, active.connID)
	delete(t.byOwner, ownerID)
	return true
}

func clampLeaseTTL(ttl time.Duration) time.Duration {
	if ttl < minLeaseTTL {
		return minLeaseTTL
	}
	if ttl > maxLeaseTTL {
		return maxLeaseTTL
	}
	return ttl
}

// filterCandidates drops connections leased by anyone other than this
// request's owner. The owner's own lease stays in the list so its pin (and
// its failover fallback) can still see it.
func (t *exclusiveLeaseTracker) filterCandidates(conns []*models.ProviderConnection, ownerID string) []*models.ProviderConnection {
	if len(conns) == 0 {
		return conns
	}
	t.mu.Lock()
	now := t.now()
	t.pruneLocked(now)
	out := conns[:0:0]
	for _, c := range conns {
		if c == nil {
			continue
		}
		holder := t.byConn[c.ID]
		if holder != nil && holder.ownerID != ownerID {
			continue
		}
		out = append(out, c)
	}
	t.mu.Unlock()
	return out
}

// exclusiveLeaseCtx is the request-scoped lease state: the parsed owner, the
// key that presented it and the key's allowed connections. A nil value means
// unmanaged traffic.
type exclusiveLeaseCtx struct {
	ownerID    string
	apiKeyID   string
	generation int // 0 = acquire mode; >0 = request mode (fenced)
	allowed    []string
}

type exclusiveLeaseCtxKey struct{}

func withExclusiveLease(ctx context.Context, lease *exclusiveLeaseCtx) context.Context {
	return context.WithValue(ctx, exclusiveLeaseCtxKey{}, lease)
}

func exclusiveLeaseFromContext(ctx context.Context) *exclusiveLeaseCtx {
	if ctx == nil {
		return nil
	}
	l, _ := ctx.Value(exclusiveLeaseCtxKey{}).(*exclusiveLeaseCtx)
	return l
}

// withExclusiveLeaseRequest reads the lease headers off a request and, when
// the authenticated key belongs to the leasing class, puts the lease state on
// the context. It returns a typed refusal (400/403) for a malformed owner id
// or a scoped key configured without allowed connections; headers on an
// unscoped key are ignored, which leaves the request unmanaged. The key is
// the one the API-key middleware resolved for the request.
func withExclusiveLeaseRequest(ctx context.Context, r *http.Request, key *models.APIKey) (context.Context, *upstreamError) {
	if r == nil {
		return ctx, nil
	}
	owner := strings.TrimSpace(r.Header.Get(leaseOwnerHeader))
	generation := strings.TrimSpace(r.Header.Get(leaseGenerationHeader))
	if owner == "" && generation == "" {
		return ctx, nil
	}
	scoped, allowed := exclusiveLeaseKeyScope(key)
	if !scoped {
		// Unmanaged key: the lease protocol does not apply, and the headers
		// must not silently lease anything.
		return ctx, nil
	}
	if len(allowed) == 0 {
		return ctx, leaseRefusal(http.StatusForbidden, leaseReasonConfig,
			"exclusive lease keys require explicit allowed connections")
	}
	if owner == "" {
		return ctx, leaseRefusal(http.StatusBadRequest, leaseReasonContextNeed,
			"explicit lease owner required")
	}
	if !leaseOwnerPattern.MatchString(owner) {
		return ctx, leaseRefusal(http.StatusBadRequest, leaseReasonContextBad,
			"malformed lease owner")
	}
	if generation != "" && !leaseGenerationPattern.MatchString(generation) {
		return ctx, leaseRefusal(http.StatusBadRequest, leaseReasonContextBad,
			"positive lease generation required")
	}
	l := &exclusiveLeaseCtx{
		ownerID:  owner,
		apiKeyID: keyID(key),
		allowed:  allowed,
	}
	if generation != "" {
		l.generation = atoi(generation)
	}
	return withExclusiveLease(ctx, l), nil
}

var leaseGenerationPattern = regexp.MustCompile(`^[1-9][0-9]*$`)

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func keyID(key *models.APIKey) string {
	if key == nil {
		return ""
	}
	return key.ID
}

// exclusiveLeaseKeyScope reads the lease class off a key's metadata blob:
// the `lease:exclusive` scope plus the connection allowlist the lease may
// bind. A malformed blob reads as unscoped (fail-closed to unmanaged), never
// as a crash on the request path.
func exclusiveLeaseKeyScope(key *models.APIKey) (bool, []string) {
	if key == nil || key.Metadata == nil || strings.TrimSpace(*key.Metadata) == "" {
		return false, nil
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(*key.Metadata), &meta); err != nil {
		return false, nil
	}
	scopes, _ := meta["scopes"].([]any)
	scoped := false
	for _, s := range scopes {
		if str, ok := s.(string); ok && str == leaseExclusiveScope {
			scoped = true
		}
	}
	if !scoped {
		return false, nil
	}
	var allowed []string
	if raw, ok := meta["allowedConnections"].([]any); ok {
		for _, c := range raw {
			if str, ok := c.(string); ok && str != "" {
				allowed = append(allowed, str)
			}
		}
	}
	return true, allowed
}

// leaseRefusal builds the typed error a lease failure answers with. It is a
// local refusal (the credential was never exercised), so failover must not
// cool the account over it.
func leaseRefusal(status int, code, message string) *upstreamError {
	body, err := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "lease_error",
			"code":    code,
		},
	})
	if err != nil {
		body = []byte(`{"error":{"message":"lease refused","type":"lease_error","code":"LEASE_REFUSED"}}`)
	}
	return &upstreamError{StatusCode: status, Body: body, Local: true}
}

// leaseErrorWithRetry adds the Retry-After carrier a capacity refusal needs.
func leaseErrorWithRetry(ue *upstreamError, retryAfter string) *upstreamError {
	if retryAfter == "" {
		return ue
	}
	ue.Header = http.Header{"Retry-After": []string{retryAfterSeconds(retryAfter)}}
	return ue
}

func retryAfterSeconds(expiresAt string) string {
	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return "1"
	}
	secs := int(time.Until(exp).Seconds())
	if secs < 1 {
		secs = 1
	}
	if secs > 3600 {
		secs = 3600
	}
	return leaseGenerationString(secs)
}

// writeLeaseRefusal answers an entry-point lease refusal with the contract's
// status and code.
func writeLeaseRefusal(w http.ResponseWriter, ue *upstreamError) {
	handlerutil.WriteJSONErrorCode(w, ue.StatusCode, leaseCodeOf(ue), leaseMessageOf(ue))
}

func leaseCodeOf(ue *upstreamError) string {
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(ue.Body, &body); err == nil && body.Error.Code != "" {
		return body.Error.Code
	}
	return "LEASE_REFUSED"
}

func leaseMessageOf(ue *upstreamError) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(ue.Body, &body); err == nil && body.Error.Message != "" {
		return body.Error.Message
	}
	return "lease refused"
}

// applyExclusiveLeaseFence enforces the request-mode fence: an owner that
// presents a generation must hold that lease, the presented generation must
// match, and the pick is pinned to the leased connection unless the caller
// pinned exactly it.
func applyExclusiveLeaseFence(ctx context.Context, connectionID string) (string, *upstreamError) {
	lease := exclusiveLeaseFromContext(ctx)
	if lease == nil || lease.generation == 0 {
		return connectionID, nil
	}
	active := exclusiveLeases.activeFor(lease.ownerID)
	switch {
	case active == nil:
		return connectionID, leaseRefusal(http.StatusConflict, leaseReasonRequired,
			"exclusive lease required")
	case active.generation != lease.generation || active.apiKeyID != lease.apiKeyID:
		return connectionID, leaseRefusal(http.StatusConflict, leaseReasonFenceStale,
			"exclusive lease fence stale")
	case connectionID == "":
		return active.connID, nil
	case connectionID != active.connID:
		return connectionID, leaseRefusal(http.StatusConflict, leaseReasonMismatch,
			"exclusive lease connection mismatch")
	}
	return connectionID, nil
}

// leaseOwns reports whether a lease record belongs to the request's owner.
func leaseOwns(lease *exclusiveLeaseCtx, holder *exclusiveLease) bool {
	return lease != nil && holder != nil && lease.ownerID == holder.ownerID
}

// leaseOwnerOf returns the request's lease owner id, or "" for unmanaged
// traffic (which must see every leased connection as occupied).
func leaseOwnerOf(ctx context.Context) string {
	if lease := exclusiveLeaseFromContext(ctx); lease != nil {
		return lease.ownerID
	}
	return ""
}

// releaseExclusiveLeaseFromContext ends the request's lease. A client that
// hung up ends it as a cancellation; anything else is an owner exit.
func releaseExclusiveLeaseFromContext(ctx context.Context) {
	lease := exclusiveLeaseFromContext(ctx)
	if lease == nil {
		return
	}
	reason := leaseReasonOwnerExit
	if ctx.Err() == context.Canceled {
		reason = leaseReasonCancelled
	}
	exclusiveLeases.end(lease.ownerID, lease.generation, reason)
}

// claimForRequest records the pick under the request's lease. Request-mode
// calls renew the fenced lease; acquire-mode calls claim the picked
// connection, and a connection outside the key's allowlist is refused.
func claimForRequest(lease *exclusiveLeaseCtx, connID string) *upstreamError {
	if lease == nil || connID == "" {
		return nil
	}
	if lease.generation > 0 {
		exclusiveLeases.claim(lease.ownerID, lease.apiKeyID, connID, leaseReasonOwnerExit)
		return nil
	}
	if len(lease.allowed) > 0 && !leaseAllowed(lease.allowed, connID) {
		return leaseRefusal(http.StatusForbidden, leaseReasonNotAllowed,
			"leased connection is outside this key's allowed connections")
	}
	kind, held := exclusiveLeases.claim(lease.ownerID, lease.apiKeyID, connID, leaseReasonIneligible)
	if kind == leaseClaimBusy {
		return leaseErrorWithRetry(leaseRefusal(http.StatusTooManyRequests, leaseReasonCapUnavail,
			"exclusive managed session capacity is temporarily unavailable"),
			exclusiveLeases.retryAfter())
	}
	if held != nil {
		// The acquire-mode request now holds this generation: its deferred
		// release must fence on it instead of bypassing with 0.
		lease.generation = held.generation
	}
	return nil
}

func leaseAllowed(allowed []string, connID string) bool {
	for _, a := range allowed {
		if a == connID {
			return true
		}
	}
	return false
}

func (t *exclusiveLeaseTracker) retryAfter() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.retryAfterLocked()
}

// invalidateLeaseForPinDrop ends an owner's lease when its pinned connection
// turned out ineligible, so the fallback to another account does not leave a
// stale lease pointing at an account this request just abandoned. The
// picker's reason decides the end reason: a cooldown or quota verdict says
// the account is unhealthy, anything else says the connection cannot serve.
func invalidateLeaseForPinDrop(ctx context.Context, reason string) {
	lease := exclusiveLeaseFromContext(ctx)
	if lease == nil {
		return
	}
	exclusiveLeases.end(lease.ownerID, lease.generation, leaseInvalidationReasonFor(reason))
}

// leaseInvalidationReasonFor maps the picker's ineligibility reason onto the
// spec's end reasons: a cooldown or quota verdict says the account is
// unhealthy; anything else says the connection itself cannot serve.
func leaseInvalidationReasonFor(reason string) string {
	switch {
	case strings.HasPrefix(reason, "account cooldown"),
		strings.HasPrefix(reason, "model lock"),
		reason == "quota cache":
		return leaseReasonHealth
	default:
		return leaseReasonIneligible
	}
}
