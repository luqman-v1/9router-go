package chat

import (
	"net/http"
	"net/url"
	"testing"

	internalproxy "9router/proxy/internal/proxy"
)

func TestGetClientForConnection_PoolsAndReusesClient(t *testing.T) {
	h := &ChatHandler{
		Client: &http.Client{},
	}

	connData := &ConnectionData{
		ConnectionProxyEnabled: true,
		ConnectionProxyURL:     "http://127.0.0.1:8888",
	}

	client1, err1 := h.getClientForConnection(connData)
	if err1 != nil {
		t.Fatalf("first client: %v", err1)
	}
	if client1 == nil {
		t.Fatal("expected non-nil client")
	}

	client2, err2 := h.getClientForConnection(connData)
	if err2 != nil {
		t.Fatalf("second client: %v", err2)
	}
	if client1 != client2 {
		t.Errorf("expected client instance to be reused and identical (pooled), but got different pointers")
	}

	// Transport identity is the pool-sharing assertion: the same cached
	// client hands back the same transport (and its idle sockets). Compared
	// through the RoundTripper interface because the router's own wrappers
	// may sit in front of the transport.
	if client1.Transport != client2.Transport {
		t.Errorf("expected one shared transport (connection pool), but got different transports")
	}
}

func TestGetClientForConnection_Socks5ProxyPool(t *testing.T) {
	h := &ChatHandler{
		Client: &http.Client{},
	}

	tests := []struct {
		name      string
		proxyURL  string
		proxyType string
	}{
		{
			name:      "socks5h scheme with socks5 type",
			proxyURL:  "socks5h://192.168.22.206:1080",
			proxyType: "socks5",
		},
		{
			name:      "socks5 scheme with socks type",
			proxyURL:  "socks5://192.168.22.206:1080",
			proxyType: "socks",
		},
		{
			name:      "socks5 scheme with default type",
			proxyURL:  "socks5://10.0.0.1:1080",
			proxyType: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			connData := &ConnectionData{
				ConnectionProxyEnabled: true,
				ConnectionProxyURL:     tt.proxyURL,
				ProviderSpecificData: map[string]any{
					"connectionProxyEnabled": true,
					"connectionProxyUrl":     tt.proxyURL,
				},
			}

			client, err := h.getClientForConnection(connData)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if client == nil {
				t.Fatal("expected non-nil client")
			}
			if client == h.Client {
				t.Errorf("expected SOCKS5 proxy client, but got direct fallback client h.Client")
			}

			// The router's own proxy discovery, which unwraps the transport
			// wrappers this gateway installs instead of asserting the
			// chain's outer shape.
			resolvedProxy := internalproxy.ProxyURLForTarget(client, &url.URL{Scheme: "https", Host: "api.openai.com"})
			if resolvedProxy != tt.proxyURL {
				t.Errorf("resolved proxy = %q, want %s", resolvedProxy, tt.proxyURL)
			}
		})
	}
}
