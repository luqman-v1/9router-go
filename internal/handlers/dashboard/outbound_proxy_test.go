package dashboard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/codexquota"
)

// outboundProxyStub is a forward proxy: a client pointed at it with an
// absolute-URI request (what http.Transport sends when a Proxy func returns
// a URL) is relayed to the target, and every relay is counted.
type outboundProxyStub struct {
	proxy   *httptest.Server
	relays  atomic.Int32
	target  *httptest.Server
	targets atomic.Int32
}

func newOutboundProxyStub(t *testing.T) *outboundProxyStub {
	t.Helper()
	stub := &outboundProxyStub{}
	stub.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.targets.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"usage":{"credits_remaining":100}}`))
	}))
	stub.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A proxied http request arrives in absolute form. A direct hit on
		// the stub (no proxy configured) arrives host-form instead; refuse
		// it so "went direct" is always visible as a failure.
		if r.URL.Host == "" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		stub.relays.Add(1)
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		w.Header().Set("X-Proxied-By", "outbound-proxy-stub")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	}))
	t.Cleanup(stub.target.Close)
	t.Cleanup(stub.proxy.Close)
	return stub
}

// TestOutboundProxy covers the global outbound proxy (#3120): a settings
// restore that carries outboundProxyEnabled/outboundProxyUrl must put the
// shared usage-fetcher client behind the stub proxy, and a disabled restore
// must leave egress direct. The fetch goes through codexquota.Fetch's shared
// default client — the same construction path the codex quota probe uses.
func TestOutboundProxy(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	stub := newOutboundProxyStub(t)

	restoreSettings := func(t *testing.T, settings map[string]any) {
		t.Helper()
		rec := importDatabasePayload(t, repo, map[string]any{"settings": settings})
		if rec.Code != http.StatusOK {
			t.Fatalf("settings restore failed: %d %s", rec.Code, rec.Body.String())
		}
	}

	fetchUsage := func(t *testing.T) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		usage, err := codexquota.Fetch(ctx, nil, "test-token")
		if err != nil {
			t.Fatalf("codexquota.Fetch through the configured egress: %v", err)
		}
		if usage == nil {
			t.Fatal("codexquota.Fetch returned no usage")
		}
	}

	oldUsageURL := codexquota.UsageURL
	defer func() { codexquota.UsageURL = oldUsageURL }()
	codexquota.UsageURL = stub.target.URL

	// Disabled: the fetch must dial the target directly.
	restoreSettings(t, map[string]any{"outboundProxyEnabled": false})
	beforeRelays := stub.relays.Load()
	fetchUsage(t)
	if got := stub.relays.Load() - beforeRelays; got != 0 {
		t.Fatalf("disabled outbound proxy relayed the usage fetch %d time(s); want direct", got)
	}
	if got := stub.targets.Load(); got != 1 {
		t.Fatalf("target saw %d requests with the proxy disabled; want 1 direct", got)
	}

	// Enabled: the same fetch must be relayed by the stub proxy.
	restoreSettings(t, map[string]any{
		"outboundProxyEnabled": true,
		"outboundProxyUrl":     stub.proxy.URL,
	})
	beforeRelays = stub.relays.Load()
	fetchUsage(t)
	if got := stub.relays.Load() - beforeRelays; got != 1 {
		t.Fatalf("configured outbound proxy relayed the usage fetch %d time(s); want 1", got)
	}
	if got := stub.targets.Load(); got != 2 {
		t.Fatalf("target saw %d requests with the proxy configured; want 2", got)
	}

	// Leave the global state direct for the other tests in this package.
	restoreSettings(t, map[string]any{"outboundProxyEnabled": false})
}
