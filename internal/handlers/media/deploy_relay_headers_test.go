package media

import (
	"strings"
	"testing"
)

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
