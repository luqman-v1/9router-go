package acp

import (
	"strings"
	"testing"
)

// A subprocess lane resolves its egress through the environment: every proxy
// variable names the same URL, and loopback always bypasses it so the MCP
// bridge on 127.0.0.1 stays reachable direct.
func TestProxyEnv(t *testing.T) {
	t.Setenv("NO_PROXY", "example.internal")
	env := ProxyEnv("http://proxy.local:8080")
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"HTTP_PROXY=http://proxy.local:8080",
		"http_proxy=http://proxy.local:8080",
		"HTTPS_PROXY=http://proxy.local:8080",
		"https_proxy=http://proxy.local:8080",
		"example.internal",
		"127.0.0.1",
		"localhost",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("ProxyEnv missing %q:\n%s", want, joined)
		}
	}
}

func TestProxyEnvEmptyURL(t *testing.T) {
	if env := ProxyEnv(""); len(env) != 0 {
		t.Errorf("ProxyEnv(\"\") = %v, want nothing (ambient env stays in charge)", env)
	}
}
