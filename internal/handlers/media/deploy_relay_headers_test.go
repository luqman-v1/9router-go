package media

import (
	"strings"
	"testing"
)

// TestCloudflareRelayWorkerStripsForwardedHeaders pins the upstream
// decolua/9router@037ca8f97 shape for the embedded Cloudflare worker: the
// forwarded header set is REBUILT from a drop-list (routing headers, static
// hop-by-hop set, and the cf-*/x-forwarded-* prefixes) instead of copying
// request.headers wholesale and deleting three names — a wholesale copy relays
// client-supplied forwarding headers to the relay target.
func TestCloudflareRelayWorkerStripsForwardedHeaders(t *testing.T) {
	if !strings.Contains(cloudflareRelayCode, "DROP_HEADERS") {
		t.Fatal("cloudflareRelayCode has no DROP_HEADERS set; it still copies request headers wholesale")
	}
	for _, name := range []string{
		"host", "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"proxy-connection", "te", "trailer", "transfer-encoding", "upgrade",
		"content-length", "x-relay-target", "x-relay-path", "x-real-ip",
	} {
		if !strings.Contains(cloudflareRelayCode, `"`+name+`"`) {
			t.Errorf("DROP_HEADERS is missing %q", name)
		}
	}
	for _, prefix := range []string{"cf-", "x-forwarded-"} {
		if !strings.Contains(cloudflareRelayCode, `"`+prefix+`"`) {
			t.Errorf("cloudflareRelayCode does not skip the %q header prefix", prefix)
		}
	}
	if strings.Contains(cloudflareRelayCode, "new Headers(request.headers)") {
		t.Error("cloudflareRelayCode still copies request.headers wholesale")
	}
}
