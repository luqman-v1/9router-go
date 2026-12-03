package chat

import (
	json "encoding/json/v2"
	"sync"
)

// connDataParseMemo memoizes the decoded connection blob, keyed on the row's raw
// JSON. getBestConnectionWithContext decodes the selected connection's blob on
// every request — 3.5MB of the request path in the measured rig with ONE
// connection, and it scales with the pool the selector walks. This is the same
// pattern db.parseConnData already applies to the selector's field readers.
//
// Every caller treats the decoded value as read-only apart from the scalar
// fields the resolver hydrates (AuthType, ProxyPoolID, BaseURL,
// ResolvedProxyURL), so a hit hands back a COPY of the cached struct and the
// nested maps stay shared. The one contract that must hold: nothing writes into
// ProviderSpecificData or any other nested map, because a copy is shallow.
var connDataParseMemo = struct {
	mu      sync.RWMutex
	entries map[string]ConnectionData
}{entries: make(map[string]ConnectionData, 64)}

// connDataParseMemoMax bounds the memo: connection rows number in the tens, so
// the bound is a crash-safety valve rather than a working parameter.
const connDataParseMemoMax = 512

// parseConnectionData decodes a connection data blob, reporting false when it
// cannot be read at all.
func parseConnectionData(rawData string) (ConnectionData, bool) {
	if rawData == "" {
		return ConnectionData{}, true
	}
	connDataParseMemo.mu.RLock()
	cached, ok := connDataParseMemo.entries[rawData]
	connDataParseMemo.mu.RUnlock()
	if ok {
		return cached, true
	}
	var parsed ConnectionData
	if err := json.Unmarshal([]byte(rawData), &parsed); err != nil {
		return ConnectionData{}, false
	}
	connDataParseMemo.mu.Lock()
	if len(connDataParseMemo.entries) >= connDataParseMemoMax {
		connDataParseMemo.entries = make(map[string]ConnectionData, connDataParseMemoMax)
	}
	connDataParseMemo.entries[rawData] = parsed
	connDataParseMemo.mu.Unlock()
	return parsed, true
}
