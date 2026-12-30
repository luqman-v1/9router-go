package usagetracker

import (
	"strings"
	"testing"
	"time"
)

// TestRecentKeepsZeroTokenImageRows pins upstream decolua/9router@d7e1bdabb:
// completed image requests stay in recent activity without token counts, two
// image calls in the same minute are both listed (no minute dedup), and the
// zero-token filter still guards every other kind.
func TestRecentKeepsZeroTokenImageRows(t *testing.T) {
	tr := NewTracker()
	base := time.Now().UTC().Format(time.RFC3339)
	push := func(endpoint, model string) {
		tr.PushRecent(RecentRequest{
			Timestamp: base,
			Model:     model,
			Provider:  "codex",
			Endpoint:  endpoint,
			Status:    "ok",
		}, nil)
	}
	push("/v1/images/generations", "img-1")
	push("/v1/images/generations", "img-2")
	push("", "chat-model")

	payload := tr.buildPayloadLocked(map[string]string{})
	var models []string
	for _, r := range payload.RecentRequests {
		models = append(models, r.Model)
	}
	joined := strings.Join(models, ",")
	if !strings.Contains(joined, "img-1") || !strings.Contains(joined, "img-2") {
		t.Errorf("zero-token image rows missing from recent: %v", models)
	}
	if strings.Contains(joined, "chat-model") {
		t.Errorf("non-image zero-token row leaked into recent: %v", models)
	}
}

// TestImageEndpointMatch pins the endpoint shapes the exemption covers,
// including the /api prefix variant upstream's regex matches.
func TestImageEndpointMatch(t *testing.T) {
	for _, ok := range []string{"/v1/images/generations", "/api/v1/images/generations"} {
		if !imageEndpointRe.MatchString(ok) {
			t.Errorf("imageEndpointRe(%q) = false, want true", ok)
		}
	}
	for _, no := range []string{"", "/v1/chat/completions", "/v1/images/edits", "/v1/images/generations/extra"} {
		if imageEndpointRe.MatchString(no) {
			t.Errorf("imageEndpointRe(%q) = true, want false", no)
		}
	}
}
