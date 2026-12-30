package executor

import "testing"

// TestGoogleAiPlanHasAnExecutor pins the registration the issue's gap was
// about: before the Interactions executor existed, a google-ai-plan request
// fell through to the generic passthrough and 404'd at the upstream.
func TestGoogleAiPlanHasAnExecutor(t *testing.T) {
	RegisterAll()
	if Get("google-ai-plan") == nil {
		t.Fatal("google-ai-plan has no executor: a chat request is answered by the upstream (404/403) instead of the Interactions endpoint")
	}
}
