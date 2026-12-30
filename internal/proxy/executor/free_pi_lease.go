package executor

import (
	"fmt"
	"sync/atomic"

	"9router/proxy/internal/db"
)

func freePiAcquireLease(store LeaseStore, accountKey string) bool {
	if store == nil {
		// Single-process mode: memory only, and there is no sibling to
		// coordinate with, so we are trivially the holder.
		return true
	}
	ok, err := store.AcquireLease(freePiLeaseScope, db.LeaseKey(accountKey), freePiProcessEpoch, freePiLeaseTTL)
	if err != nil {
		// A lease backend failure must never break a completion; fall back to
		// assuming we hold it, which at worst re-enables the pre-lease
		// behaviour of resetting on 409.
		return true
	}
	return ok
}

func freePiLeaseHolder(store LeaseStore, accountKey string) string {
	if store == nil {
		return ""
	}
	lease, err := store.ReadLease(freePiLeaseScope, db.LeaseKey(accountKey))
	if err != nil || lease == nil {
		return ""
	}
	return lease.Value
}

func freePiReleaseLease(store LeaseStore, accountKey string) {
	if store == nil {
		return
	}
	_ = store.ReleaseLease(freePiLeaseScope, db.LeaseKey(accountKey), freePiProcessEpoch)
}

func freePiMayReset(store LeaseStore, accountKey string) bool {
	holder := freePiLeaseHolder(store, accountKey)
	if holder == "" {
		return true
	}
	return holder == freePiProcessEpoch
}

type freePiSessionState struct {
	AccountKey    string
	SessionID     string
	ClientVersion string
	AutoReset     bool
	HeldLease     bool
	RotationStep  uint64
	// ConversationKey identifies the logical conversation this request belongs
	// to (handlerutil session id: client header/metadata session, or the
	// first-user-message fingerprint the chat handler stamps for
	// conversation-bound providers). Empty for stateless callers.
	ConversationKey string
}

func newFreePiSessionState(apiKey string, connData map[string]any) freePiSessionState {
	return newFreePiSessionStateForConversation(apiKey, connData, "")
}

// newFreePiSessionStateForConversation is newFreePiSessionState scoped to one
// logical conversation: SessionID derives from (account, conversationKey) so
// upstream sees one session per conversation like the official CLI, instead
// of one permanent per-account session that accumulates unofficial strikes.
func newFreePiSessionStateForConversation(apiKey string, connData map[string]any, conversationKey string) freePiSessionState {
	accountKey := freePiAccountKey(apiKey)
	return freePiSessionState{
		AccountKey:      accountKey,
		SessionID:       freePiSessionIDForConversation(apiKey, conversationKey),
		ClientVersion:   freePiClientVersionFor(connData),
		AutoReset:       freePiAutoResetEnabled(connData),
		RotationStep:    freePiNextRotationStep(),
		ConversationKey: conversationKey,
	}
}

// freePiNextRotationStep hands out the next rotation step for this process.
//
// A counter rather than a per-connection stored value: the step only has to
// differ from the previous one, and a monotonic counter guarantees that without a
// write to the connection row on the request path. The session id derived from
// (account, step) is stable, so a request that has to be replayed after a
// restart lands on a session id that still exists upstream rather than a fresh
// slot it would have to re-open.
//
// The counter is process-local and monotonic, so a step is never reused within a
// process. That is the whole requirement: reusing a step is what reopens the
// conversation the refusal just locked.
func freePiNextRotationStep() uint64 {
	return atomic.AddUint64(&freePiRotationCounter, 1)
}

var freePiRotationCounter uint64

func (s freePiSessionState) String() string {
	return fmt.Sprintf("account=%s session=%s version=%s", s.AccountKey, s.SessionID, s.ClientVersion)
}
