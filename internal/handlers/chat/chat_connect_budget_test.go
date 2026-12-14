package chat

import (
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/proxy"
)

// connectBudgetMarker is what WithConnectBudget's wrapper answers with,
// wherever it sits in a client's transport chain. It is declared here, in the
// consumer package, so this test compiles against a tree that has no such
// wrapper: on that tree the walk finds no budget and the failure is a plain
// assertion, not a build error.
type connectBudgetMarker interface{ ConnectBudget() time.Duration }

// findConnectBudget walks a transport chain and reports the total connect
// bound it carries. Only the shapes this handler's own clients are built from
// are walked.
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
