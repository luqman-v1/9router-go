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

var leaseOwnerPattern = regexp.MustCompile(`^vlo_[A-Za-z0-9_-]{43}$`)

const (
	leaseReasonCancelled  = "CLIENT_CANCELLED"
	leaseReasonIneligible = "CONNECTION_INELIGIBLE"
	leaseReasonHealth     = "HEALTH_OR_COOLDOWN"
	leaseReasonOwnerExit  = "OWNER_EXIT"
	leaseReasonTTLExpired = "TTL_EXPIRED"
)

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

type exclusiveLease struct {
	ownerID    string
	apiKeyID   string
	generation int
	connID     string
	expiresAt  time.Time
	endReason  string
}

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

func (t *exclusiveLeaseTracker) holderOf(connID string) *exclusiveLease {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(t.now())
	return t.byConn[connID]
}

func (t *exclusiveLeaseTracker) activeFor(ownerID string) *exclusiveLease {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(t.now())
	return t.byOwner[ownerID]
}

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

const (
	leaseClaimAcquired = "ACQUIRED"
	leaseClaimReused   = "REUSED"
	leaseClaimBusy     = "CONNECTION_BUSY"
)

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

func leaseOwns(lease *exclusiveLeaseCtx, holder *exclusiveLease) bool {
	return lease != nil && holder != nil && lease.ownerID == holder.ownerID
}

func leaseOwnerOf(ctx context.Context) string {
	if lease := exclusiveLeaseFromContext(ctx); lease != nil {
		return lease.ownerID
	}
	return ""
}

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

func invalidateLeaseForPinDrop(ctx context.Context, reason string) {
	lease := exclusiveLeaseFromContext(ctx)
	if lease == nil {
		return
	}
	exclusiveLeases.end(lease.ownerID, lease.generation, leaseInvalidationReasonFor(reason))
}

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
