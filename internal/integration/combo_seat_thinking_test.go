//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"testing"
)

// A suffix on a combo seat is an effort override, not part of the wire model.
func TestComboSeatThinkingSuffixReachesUpstream(t *testing.T) {
	for _, tt := range []struct {
		name, seat, effort string
	}{
		{"max", "deepseek/deepseek-reasoner(max)", "max"},
		{"high", "deepseek/deepseek-reasoner(high)", "high"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env, upstream := newProviderEnv(t)
			env.AddCombo(t, "combo-1", "seat-thinking", []string{tt.seat})

			res := env.Post(t, "/v1/chat/completions", ChatBody("seat-thinking", false))
			if res.Status != http.StatusOK {
				t.Fatalf("POST = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
			}
			if got := upstream.Count(); got != 1 {
				t.Fatalf("upstream requests = %d, want 1", got)
			}
			sent := upstream.Last(t)
			if got := sent.Model(t); got != "deepseek-reasoner" {
				t.Errorf("upstream model = %q, want deepseek-reasoner", got)
			}
			var wire struct {
				ReasoningEffort string `json:"reasoning_effort"`
			}
			if err := json.Unmarshal(sent.Body, &wire); err != nil {
				t.Fatalf("unmarshal upstream body: %v", err)
			}
			if wire.ReasoningEffort != tt.effort {
				t.Errorf("reasoning_effort = %q, want %q; body: %s", wire.ReasoningEffort, tt.effort, truncate(sent.Body))
			}
		})
	}
}
