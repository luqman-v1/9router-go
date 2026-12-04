package chat

import (
	"strings"
	"time"

	"9router/proxy/internal/providers"
)

// ResetComboState clears the sticky state for combos
func (h *ChatHandler) ResetComboState(comboName string) {
	h.stickyMu.Lock()
	defer h.stickyMu.Unlock()
	if h.stickyState == nil {
		h.stickyState = make(map[string]*comboStickyState)
	}
	if comboName != "" {
		delete(h.stickyState, comboName)
	} else {
		h.stickyState = make(map[string]*comboStickyState)
	}
}

// comboBindsConversations reports whether any seat of a combo is served by a
// provider that ties a conversation to the account that opened it.
//
// Registry-driven on purpose (AGENTS.md §3.B/§3.C): the capability is declared on
// the provider, never matched by a string comparison against a provider id here.
func comboBindsConversations(seats []string) bool {
	for _, seat := range seats {
		prefix, _, ok := strings.Cut(seat, "/")
		if !ok {
			continue
		}
		if providers.BindsConversations(providers.ResolveAlias(prefix)) {
			return true
		}
	}
	return false
}

// comboStickyMaxConversations bounds the conversation-keyed rotation state. The
// key is derived from a client-supplied conversation, so the map would otherwise
// grow without limit (AGENTS.md §4.G). Sits above smartMaxStickySessions because
// every conversation of every combo lands here, not one entry per session.
const comboStickyMaxConversations = 8192

// comboStickyConversationTTL drops a conversation's cursor once it goes idle.
// Long enough that a conversation paused over lunch keeps its account; short
// enough that abandoned conversations do not hold the map open.
const comboStickyConversationTTL = 6 * time.Hour

// pruneComboStickyLocked evicts idle conversation state. The caller holds
// stickyMu.
//
// A conversation's cursor is only needed while the conversation is live: once it
// has gone quiet, a returning client starting a fresh turn can safely be placed
// on any seat. Deleting the oldest quarter when still at the cap keeps the cost
// amortised instead of pruning on every request.
func (h *ChatHandler) pruneComboStickyLocked() {
	if len(h.stickyState) < comboStickyMaxConversations {
		return
	}
	now := time.Now()
	for k, v := range h.stickyState {
		if !v.LastUsed.IsZero() && now.Sub(v.LastUsed) > comboStickyConversationTTL {
			delete(h.stickyState, k)
		}
	}
	if len(h.stickyState) < comboStickyMaxConversations {
		return
	}
	type aged struct {
		key string
		at  time.Time
	}
	entries := make([]aged, 0, len(h.stickyState))
	for k, v := range h.stickyState {
		entries = append(entries, aged{k, v.LastUsed})
	}
	drop := len(entries) / 4
	for drop > 0 && len(entries) > 0 {
		oldest := 0
		for i := range entries {
			if entries[i].at.Before(entries[oldest].at) {
				oldest = i
			}
		}
		delete(h.stickyState, entries[oldest].key)
		entries = append(entries[:oldest], entries[oldest+1:]...)
		drop--
	}
}
