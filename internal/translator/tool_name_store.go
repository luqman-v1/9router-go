package translator

import (
	"sync"
	"time"
)

type toolNameStore struct {
	mu      sync.RWMutex
	entries map[string]toolNameEntry
	order   []string // FIFO / LRU approximation
}

type toolNameEntry struct {
	name      string
	expiresAt time.Time
}

var globalToolNameStore = &toolNameStore{
	entries: make(map[string]toolNameEntry),
	order:   make([]string, 0, maxMemorySignatures),
}

func (s *toolNameStore) pruneLocked(now time.Time) {
	pruned := false
	for k, v := range s.entries {
		if now.After(v.expiresAt) {
			delete(s.entries, k)
			pruned = true
		}
	}
	if !pruned && len(s.entries) <= maxMemorySignatures {
		return
	}
	newOrder := make([]string, 0, len(s.entries))
	for _, k := range s.order {
		if _, ok := s.entries[k]; ok {
			newOrder = append(newOrder, k)
		}
	}
	for len(newOrder) > maxMemorySignatures {
		oldest := newOrder[0]
		newOrder = newOrder[1:]
		delete(s.entries, oldest)
	}
	s.order = newOrder
}

func toolCallStoreKeys(toolCallID, sessionID string) []string {
	cleanID := geminiCleanToolCallID(toolCallID)

	keys := []string{toolCallID}
	if cleanID != toolCallID {
		keys = append(keys, cleanID)
	}
	if sessionID != "" {
		keys = append(keys, sessionID+":"+toolCallID)
		if cleanID != toolCallID {
			keys = append(keys, sessionID+":"+cleanID)
		}
	}
	return keys
}

// StoreGeminiToolCallName records which tool a tool_call id belongs to, so a
// later tool result can be answered without parsing the id.
func StoreGeminiToolCallName(toolCallID, name, sessionID string) {
	if toolCallID == "" || name == "" {
		return
	}

	now := time.Now()
	exp := now.Add(memoryTTL)

	globalToolNameStore.mu.Lock()
	defer globalToolNameStore.mu.Unlock()

	globalToolNameStore.pruneLocked(now)

	for _, k := range toolCallStoreKeys(toolCallID, sessionID) {
		if _, exists := globalToolNameStore.entries[k]; !exists {
			globalToolNameStore.order = append(globalToolNameStore.order, k)
		}
		globalToolNameStore.entries[k] = toolNameEntry{name: name, expiresAt: exp}
	}
}

// GetGeminiToolCallName returns the tool a tool_call id was minted for, or ""
// when the id is unknown to this gateway.
func GetGeminiToolCallName(toolCallID, sessionID string) string {
	if toolCallID == "" {
		return ""
	}

	now := time.Now()

	globalToolNameStore.mu.RLock()
	defer globalToolNameStore.mu.RUnlock()

	for _, k := range toolCallStoreKeys(toolCallID, sessionID) {
		if entry, ok := globalToolNameStore.entries[k]; ok && now.Before(entry.expiresAt) {
			return entry.name
		}
	}
	return ""
}

// ClearGeminiToolCallNames resets the store (useful for tests).
func ClearGeminiToolCallNames() {
	globalToolNameStore.mu.Lock()
	defer globalToolNameStore.mu.Unlock()
	clear(globalToolNameStore.entries)
	globalToolNameStore.order = globalToolNameStore.order[:0]
}
