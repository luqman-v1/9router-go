package guardrails

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

type restoreKey struct{ session, placeholder string }

type restoreEntry struct {
	value    string
	seenUnix int64
}

const (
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
	mac := hmac.New(sha256.New, placeholderKey)
	mac.Write([]byte(value))
	sum := mac.Sum(nil)
	return PlaceholderPrefix + normaliseKind(kind) + "_" + hex.EncodeToString(sum[:4]) + PlaceholderSuffix
}

// placeholderKey is process-local so the suffix cannot be brute-forced back to
// the value offline (short values like usernames would fall to a plain hash);
// the restore table is per-process anyway, so within-process stability — the
// property the prompt cache and thinking signatures need — is preserved.
var placeholderKey = func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
}()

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
		if now-e.seenUnix > ttl {
			delete(restoreTable, k)
		}
	}
	for placeholder, value := range pairs {
		if placeholder == "" || value == "" {
			continue
		}
		if len(restoreTable) >= restoreMaxEntries && !evictOldestRestore() {
			return
		}
		restoreTable[restoreKey{sessionID, placeholder}] = restoreEntry{value: value, seenUnix: now}
	}
}

func evictOldestRestore() bool {
	oldest, found := int64(1<<62), false
	var oldestKey restoreKey
	for k, e := range restoreTable {
		if e.seenUnix < oldest {
			oldest, oldestKey, found = e.seenUnix, k, true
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
		if e.seenUnix < cutoff {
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

func allowUnion(allow map[string]struct{}, values []string) map[string]struct{} {
	if len(values) == 0 {
		return allow
	}
	out := make(map[string]struct{})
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
