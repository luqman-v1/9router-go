package chat

import (
	"strings"

	"9router/proxy/internal/providers"
)

// Egress describes the path a request actually left the host by, in a form a log
// line can carry.
//
// "Did this request use the proxy?" had no answer in the logs. The only proxy
// line was logProxyOnce, which uses sync.Map.LoadOrStore — once per pool per
// process — and only at debug level, while LOG_LEVEL defaults to info. A second
// request through the same pool printed nothing, and the [usage] rows carried no
// proxy field at all.
type Egress struct {
	// Kind is "direct", "http", or "relay".
	Kind string
	// PoolID is the assigned pool, empty for a direct request or the legacy
	// per-connection proxy.
	PoolID string
	// PoolName is the operator's name for that pool. Preferred in a log line:
	// "Vercel Relay" answers the question a bare UUID leaves open, and the
	// dashboard lists pools by name.
	PoolName string
	// Target is the relay deployment or proxy URL the request was sent through.
	Target string
}

func (e Egress) LogValue() string {
	switch {
	case e.PoolName != "":
		return logLabel(e.PoolName)
	case e.PoolID != "":
		return e.PoolID
	case e.Target != "":
		return logLabel(e.Target)
	default:
		return "direct"
	}
}

func logLabel(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '\t'
	}), " ")
}

func resolveEgress(connData *ConnectionData, cfg *providers.ProviderConfig) Egress {
	poolID, poolName := assignedPool(connData)

	if cfg != nil && cfg.RelayURL != "" {
		return Egress{Kind: "relay", PoolID: poolID, PoolName: poolName, Target: cfg.RelayURL}
	}
	if connData == nil {
		return Egress{Kind: "direct"}
	}
	if poolID != "" {
		return Egress{Kind: "http", PoolID: poolID, PoolName: poolName}
	}
	if enabled, proxyURL := legacyProxyFields(connData); enabled {
		return Egress{Kind: "http", PoolID: poolID, PoolName: poolName, Target: proxyURL}
	}
	return Egress{Kind: "direct"}
}

func assignedPool(connData *ConnectionData) (poolID, poolName string) {
	if connData == nil {
		return "", ""
	}
	return connData.ProxyPoolID, connData.ResolvedProxyPool
}

func subprocessProxyURL(connData *ConnectionData) string {
	if connData == nil || connData.ResolvedProxyIsRelay {
		return ""
	}
	return connData.ResolvedProxyURL
}

func legacyProxyFields(connData *ConnectionData) (enabled bool, proxyURL string) {
	enabled = connData.ConnectionProxyEnabled
	proxyURL = connData.ConnectionProxyURL
	if !enabled && connData.ProviderSpecificData != nil {
		if en, ok := connData.ProviderSpecificData["connectionProxyEnabled"].(bool); ok {
			enabled = en
		}
		if u, ok := connData.ProviderSpecificData["connectionProxyUrl"].(string); ok {
			proxyURL = u
		}
	}
	proxyURL = strings.TrimSpace(proxyURL)
	return enabled && proxyURL != "", proxyURL
}
