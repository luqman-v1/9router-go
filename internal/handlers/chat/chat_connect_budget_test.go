package chat

import (
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/proxy"
)

type connectBudgetMarker interface{ ConnectBudget() time.Duration }

func findConnectBudget(rt http.RoundTripper) (time.Duration, bool) {
	for rt != nil {
		if m, ok := rt.(connectBudgetMarker); ok {
			return m.ConnectBudget(), true
		}
		switch t := rt.(type) {
		case *proxy.FallbackTransport:
			if d, ok := findConnectBudget(t.Base); ok {
				return d, true
			}
			if d, ok := findConnectBudget(t.Direct); ok {
				return d, true
			}
			return 0, false
		default:
			return 0, false
		}
	}
	return 0, false
}

// TestChatClientBoundsTotalConnectTime is the behavioural pin on the real
// handler: the chat client's connect phases each carry their own bound and
// stack (dial 30s + proxy CONNECT 60s + TLS 10s + response headers 120s, all
// measured on origin/main), so nothing bounded the sum before. The expected
// value is constants.DefaultConnectTimeout, spelled as a literal so this file
// still compiles on a tree that has no such constant.
func TestChatClientBoundsTotalConnectTime(t *testing.T) {
	h := NewChatHandler(nil)
	budget, ok := findConnectBudget(h.Client.Transport)
	if !ok {
		t.Fatal("chat client transport chain carries no total connect bound; the per-phase bounds stack to ~220s per attempt")
	}
	if want := 45 * time.Second; budget != want {
		t.Fatalf("chat client connect budget = %v, want %v", budget, want)
	}
}
