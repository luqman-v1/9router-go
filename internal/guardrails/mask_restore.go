package guardrails

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

// Reversible masking (#3038). The inbound tap replaces a masked value with a
// placeholder derived from the value itself and files placeholder -> original
// under the session the mask happened in. The outbound tap restores a
// placeholder only for the session it was recorded in: a different session's
// request never sees the value, and a request with no session never restores.

type restoreKey struct{ session, placeholder string }

type restoreEntry struct {
	value string
	seen  int64 // unix seconds of the write, for TTL and eviction
}

const (
	// The table is bounded: one agent loop accumulates a handful of values,
	// so a few thousand live entries cover every concurrent session an
	// install can plausibly run.
	restoreMaxEntries = 4096
	restoreTTL        = time.Hour
)

var (
	restoreMu    sync.Mutex
	restoreTable = map[restoreKey]restoreEntry{}
)

// valuePlaceholder is the stable, value-specific placeholder: the kind names
// what was found and the suffix is the first 8 hex chars of the value's
// sha256, so different values get different placeholders and the same value
// gets the same placeholder across turns — conversation, prompt cache and
// thinking signatures stay valid — while the placeholder itself carries none
// of the value.
func valuePlaceholder(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	return PlaceholderPrefix + normaliseKind(kind) + "_" + hex.EncodeToString(sum[:4]) + PlaceholderSuffix
}

func isPlaceholder(s string) bool {
	return len(s) > len(PlaceholderPrefix)+len(PlaceholderSuffix) &&
		strings.HasPrefix(s, PlaceholderPrefix) && strings.HasSuffix(s, PlaceholderSuffix)
}

// RecordMaskRestore stores the placeholder -> original pairs the inbound tap
// just masked, scoped to the session. An empty session records nothing: with
// no session identity there is no way to restore safely, and the placeholder
// stays opaque.
func RecordMaskRestore(sessionID string, pairs map[string]string) {
	if sessionID == "" || len(pairs) == 0 {
		return
	}
	now := time.Now().Unix()
	ttl := int64(restoreTTL / time.Second)
	restoreMu.Lock()
	defer restoreMu.Unlock()
	for k, e := range restoreTable {
		if now-e.seen > ttl {
			delete(restoreTable, k)
		}
	}
	for placeholder, value := range pairs {
		if placeholder == "" || value == "" {
			continue
		}
		if len(restoreTable) >= restoreMaxEntries && !evictOldestRestore() {
			// Full of live entries: dropping the new pair only costs a
			// restore on a later turn, never a leak.
			return
		}
		restoreTable[restoreKey{sessionID, placeholder}] = restoreEntry{value: value, seen: now}
	}
}

func evictOldestRestore() bool {
	oldest, found := int64(1<<62), false
	var oldestKey restoreKey
	for k, e := range restoreTable {
		if e.seen < oldest {
			oldest, oldestKey, found = e.seen, k, true
		}
	}
	if found {
		delete(restoreTable, oldestKey)
	}
	return found
}

// MaskRestoreFor returns the pairs recorded for exactly this session, or nil.
// An empty session never restores: there is nothing to match a record
// against, and returning entries would leak them across sessions.
func MaskRestoreFor(sessionID string) map[string]string {
	if sessionID == "" {
		return nil
	}
	cutoff := time.Now().Add(-restoreTTL).Unix()
	restoreMu.Lock()
	defer restoreMu.Unlock()
	var out map[string]string
	for k, e := range restoreTable {
		if k.session != sessionID {
			continue
		}
		if e.seen < cutoff {
			delete(restoreTable, k)
			continue
		}
		if out == nil {
			out = make(map[string]string, 2)
		}
		out[k.placeholder] = e.value
	}
	return out
}

// restoreText substitutes every recorded placeholder in text with the value it
// stands for and returns the restored text with the values that were put back,
// so the caller can keep the scan from masking them straight again.
func restoreText(text string, restore map[string]string) (string, []string, bool) {
	if text == "" || len(restore) == 0 {
		return text, nil, false
	}
	restored := text
	var values []string
	for placeholder, value := range restore {
		if !strings.Contains(restored, placeholder) {
			continue
		}
		restored = strings.ReplaceAll(restored, placeholder, value)
		values = append(values, value)
	}
	return restored, values, restored != text
}

// allowUnion returns allow with values added, so a value the gateway just
// restored passes the mask pass unchanged (#3038: inbound mask and outbound
// restore compose as one policy, never mask twice).
func allowUnion(allow map[string]struct{}, values []string) map[string]struct{} {
	if len(values) == 0 {
		return allow
	}
	out := make(map[string]struct{}, len(allow)+len(values))
	for k := range allow {
		out[k] = struct{}{}
	}
	for _, v := range values {
		out[v] = struct{}{}
	}
	return out
}

func restoreValues(restore map[string]string) []string {
	if len(restore) == 0 {
		return nil
	}
	out := make([]string, 0, len(restore))
	for _, v := range restore {
		out = append(out, v)
	}
	return out
}

func mergeRestorePairs(dst, pairs map[string]string) map[string]string {
	if len(pairs) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]string, len(pairs))
	}
	for k, v := range pairs {
		dst[k] = v
	}
	return dst
}
