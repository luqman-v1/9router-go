package outboundproxy

import (
	"testing"
)

func TestApplySchemeAllowlist(t *testing.T) {
	cases := []struct {
		name     string
		settings map[string]any
		wantRT   bool
	}{
		{"disabled", map[string]any{"outboundProxyEnabled": false, "outboundProxyUrl": "http://p:1"}, false},
		{"enabled http", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "http://p:1"}, true},
		{"enabled https", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "https://p:1"}, true},
		{"enabled socks5", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "socks5://p:1"}, true},
		{"enabled socks5h maps to socks5", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "socks5h://p:1"}, true},
		{"socks4 unsupported", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "socks4://p:1"}, false},
		{"socks4a unsupported", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "socks4a://p:1"}, false},
		{"ftp rejected", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "ftp://p:1"}, false},
		{"injection rejected", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "http://p:1`$"}, false},
		{"no host rejected", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "http://"}, false},
		{"unparseable rejected", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": "http://[::1"}, false},
		{"enabled but empty url", map[string]any{"outboundProxyEnabled": true, "outboundProxyUrl": ""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			Apply(tc.settings)
			if got := current.Load() != nil; got != tc.wantRT {
				t.Fatalf("Apply(%v) transport present = %v, want %v", tc.settings, got, tc.wantRT)
			}
		})
	}
	Apply(nil)
}

func TestMatchesNoProxy(t *testing.T) {
	cases := []struct {
		host    string
		entries []string
		want    bool
	}{
		{"api.openai.com", []string{"openai.com"}, true},
		{"openai.com", []string{"openai.com"}, true},
		{"notopenai.com", []string{"openai.com"}, false},
		{"api.openai.com", []string{"api.openai.com", "anthropic.com"}, true},
		{"API.Openai.Com.", []string{"openai.com"}, true},
		{"anything.example", []string{"*"}, true},
		{"api.openai.com", []string{"api.openai.com:443"}, false}, // host-only comparison
		{"api.openai.com", nil, false},
		{"", []string{"*"}, false},
	}
	for _, tc := range cases {
		if got := matchesNoProxy(tc.host, tc.entries); got != tc.want {
			t.Errorf("matchesNoProxy(%q, %v) = %v, want %v", tc.host, tc.entries, got, tc.want)
		}
	}
}

func TestWrapDirectWhenDisabled(t *testing.T) {
	Apply(map[string]any{"outboundProxyEnabled": false})
	if rt := current.Load(); rt != nil {
		t.Fatal("disabled Apply left a transport installed")
	}
	Apply(nil)
}
