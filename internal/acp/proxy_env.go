package acp

import (
	"os"
	"strings"
)

// ProxyEnv returns the environment assignments that route a spawned CLI's
// HTTP(S) traffic through proxyURL, for lanes whose upstream calls happen in
// a subprocess the gateway cannot dial through itself (the ACP executors).
//
// Loopback always bypasses the proxy: the tool bridge lives on 127.0.0.1 and
// must stay reachable direct, so the loopback hosts are merged into NO_PROXY
// alongside whatever bypass list the environment already carries. An empty
// proxyURL returns nothing, leaving the ambient environment in charge.
func ProxyEnv(proxyURL string) []string {
	if proxyURL == "" {
		return nil
	}
	return []string{
		"HTTP_PROXY=" + proxyURL,
		"http_proxy=" + proxyURL,
		"HTTPS_PROXY=" + proxyURL,
		"https_proxy=" + proxyURL,
		"NO_PROXY=" + loopbackNoProxy(os.Getenv("NO_PROXY")),
		"no_proxy=" + loopbackNoProxy(os.Getenv("no_proxy")),
	}
}

// loopbackNoProxy merges the loopback hosts into an existing NO_PROXY value
// without duplicating entries.
func loopbackNoProxy(existing string) string {
	parts := strings.Split(existing, ",")
	seen := make(map[string]bool, len(parts)+3)
	out := make([]string, 0, len(parts)+3)
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || seen[strings.ToLower(p)] {
			continue
		}
		seen[strings.ToLower(p)] = true
		out = append(out, p)
	}
	for _, loopback := range []string{"127.0.0.1", "localhost", "::1"} {
		if !seen[loopback] {
			out = append(out, loopback)
		}
	}
	return strings.Join(out, ",")
}
