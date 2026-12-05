package chat

import (
	"context"
	"strings"
	"time"
)

// getSmartStickyModel returns the session's pinned model when it is still
// live (TTL) and still a member of the combo. Upstream getStickyComboModel.
func (h *ChatHandler) getSmartStickyModel(comboName, sessionID string, models []string) string {
	if comboName == "" || sessionID == "" || len(models) == 0 {
		return ""
	}
	h.smartStickyMu.Lock()
	defer h.smartStickyMu.Unlock()
	entry, ok := h.smartSticky[smartStickyKey(comboName, sessionID)]
	if !ok {
		return ""
	}
	if time.Since(entry.LastUsed) > smartStickyTTL || !containsString(models, entry.Model) {
		delete(h.smartSticky, smartStickyKey(comboName, sessionID))
		return ""
	}
	entry.LastUsed = time.Now()
	h.smartSticky[smartStickyKey(comboName, sessionID)] = entry
	return entry.Model
}

// setSmartStickyModel pins a session's model. Upstream setStickyComboModel.
func (h *ChatHandler) setSmartStickyModel(comboName, sessionID, model string) {
	if comboName == "" || sessionID == "" || model == "" {
		return
	}
	h.pruneSmartSticky()
	h.smartStickyMu.Lock()
	defer h.smartStickyMu.Unlock()
	if h.smartSticky == nil {
		h.smartSticky = make(map[string]smartStickyEntry)
	}
	h.smartSticky[smartStickyKey(comboName, sessionID)] = smartStickyEntry{Model: model, LastUsed: time.Now()}
}

// clearSmartStickySession drops one session's pin, or every pin of a combo
// when sessionID is empty. Upstream clearStickyComboSession.
func (h *ChatHandler) clearSmartStickySession(comboName, sessionID string) {
	h.smartStickyMu.Lock()
	defer h.smartStickyMu.Unlock()
	if comboName == "" {
		h.smartSticky = nil
		return
	}
	if sessionID != "" {
		delete(h.smartSticky, smartStickyKey(comboName, sessionID))
		return
	}
	prefix := comboName + ":"
	for k := range h.smartSticky {
		if strings.HasPrefix(k, prefix) {
			delete(h.smartSticky, k)
		}
	}
}

// pruneSmartSticky bounds the store: expired entries go first, then the
// oldest quarter once the ceiling is still exceeded.
func (h *ChatHandler) pruneSmartSticky() {
	h.smartStickyMu.Lock()
	defer h.smartStickyMu.Unlock()
	if len(h.smartSticky) < smartMaxStickySessions {
		return
	}
	now := time.Now()
	for k, v := range h.smartSticky {
		if now.Sub(v.LastUsed) > smartStickyTTL {
			delete(h.smartSticky, k)
		}
	}
	if len(h.smartSticky) < smartMaxStickySessions {
		return
	}
	type aged struct {
		key string
		at  time.Time
	}
	entries := make([]aged, 0, len(h.smartSticky))
	for k, v := range h.smartSticky {
		entries = append(entries, aged{k, v.LastUsed})
	}
	// Selection by repeated min-scan: stable and allocation-light for a
	// once-per-5000-sessions prune.
	drop := len(entries) / 4
	for drop > 0 && len(entries) > 0 {
		oldest := 0
		for i := range entries {
			if entries[i].at.Before(entries[oldest].at) {
				oldest = i
			}
		}
		delete(h.smartSticky, entries[oldest].key)
		entries = append(entries[:oldest], entries[oldest+1:]...)
		drop--
	}
}

func smartStickyKey(comboName, sessionID string) string {
	return comboName + ":" + sessionID
}

// clearFailedSmartSticky drops a session's pin when the model it was pinned to
// just failed, so the next turn re-evaluates instead of returning to a dead
// model. Upstream clears the pin at every combo failure site.
func (h *ChatHandler) clearFailedSmartSticky(ctx context.Context, failedModel string) {
	state, _ := ctx.Value(smartRouteStateKey{}).(*smartRouteState)
	if state == nil || state.sessionID == "" || state.activeModel == "" || failedModel != state.activeModel {
		return
	}
	h.clearSmartStickySession(state.comboName, state.sessionID)
}
