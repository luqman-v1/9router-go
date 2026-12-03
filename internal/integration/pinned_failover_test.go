//go:build integration

package integration

import (
	"net/http"
	"testing"
)

// seedPinnedNode creates a custom provider node whose prefix pins a request to
// one of its two accounts: the account at priority 1 answers first, and the
// priority-2 account is the rest of the node's rotation.
func seedPinnedNode(t *testing.T, env *Env, prefix string, pinned, healthy *Upstream) string {
	t.Helper()
	nodeID := "openai-compatible-chat-" + prefix
	if _, err := env.Repo.CreateProviderNode(nodeID, "openai-compatible", "Pinned "+prefix,
		`{"prefix":"`+prefix+`","apiType":"chat"}`); err != nil {
		t.Fatalf("create provider node %s: %v", nodeID, err)
	}
	env.AddConnectionWithPriority(t, "conn-pinned-"+prefix, nodeID, "Pinned Account", pinned, "sk-pinned", 1)
	env.AddConnectionWithPriority(t, "conn-healthy-"+prefix, nodeID, "Healthy Account", healthy, "sk-healthy", 2)
	return nodeID
}

// TestProviderNodePrefixFailureWalksRotation pins the fix for the reported
// failover gap through the real router: a provider-node prefix resolves to one
// connection, and that pin used to be a one-shot attempt. A 429 or an
// unclassified 500 on the pinned account ended the turn even though the node
// fronted a second account. The prefix must remain the first candidate, not the
// only one.
func TestProviderNodePrefixFailureWalksRotation(t *testing.T) {
	tests := []struct {
		name   string
		status int
	}{
		{name: "429 rate limit", status: http.StatusTooManyRequests},
		{name: "500 upstream fault", status: http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newEnv(t)

			pinned := env.NewUpstream(t, JSONResponder(tt.status,
				`{"error":{"message":"upstream refused","type":"upstream_error"}}`))
			healthy := env.NewUpstream(t, chatCompletionResponder())
			nodeID := seedPinnedNode(t, env, "pin", pinned, healthy)

			res := env.Post(t, "/v1/chat/completions", ChatBody("pin/deepseek-chat", false))
			if res.Status != http.StatusOK {
				t.Fatalf("POST /v1/chat/completions through %s = %d, want 200 after rotating to the node's "+
					"next account (body: %s)", nodeID, res.Status, truncate(res.Body))
			}
			if got := pinned.Count(); got != 1 {
				t.Errorf("pinned upstream received %d requests, want 1", got)
			}
			if got := healthy.Count(); got != 1 {
				t.Errorf("healthy upstream received %d requests, want 1: the pin must not end the turn", got)
			}
			// The node prefix routes the request; the upstream only knows the
			// bare model id.
			if got := healthy.Last(t).Model(t); got != "deepseek-chat" {
				t.Errorf("upstream model = %q, want \"deepseek-chat\" behind the node prefix", got)
			}
		})
	}
}

// TestProviderNodePrefixTransportFailureWalksRotation covers the other shape
// the report calls an "upstream error": no HTTP answer at all. A refused dial
// says nothing about the next account, so the request must move on — and the
// failed account must not be parked, because a provider-wide outage is not a
// credential fault.
func TestProviderNodePrefixTransportFailureWalksRotation(t *testing.T) {
	env := newEnv(t)

	dead := env.NewUpstream(t, chatCompletionResponder())
	healthy := env.NewUpstream(t, chatCompletionResponder())
	nodeID := seedPinnedNode(t, env, "pindead", dead, healthy)

	// Closing the listener makes the pinned account refuse the dial
	// deterministically: no upstream response is behind the failure.
	dead.Close()

	res := env.Post(t, "/v1/chat/completions", ChatBody("pindead/deepseek-chat", false))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions through %s = %d, want 200 after the refused dial "+
			"(body: %s)", nodeID, res.Status, truncate(res.Body))
	}
	if got := dead.Count(); got != 0 {
		t.Errorf("dead upstream recorded %d requests, want 0: the listener was closed before the request", got)
	}
	if got := healthy.Count(); got != 1 {
		t.Errorf("healthy upstream received %d requests, want 1: a transport failure must not end the turn", got)
	}
}
