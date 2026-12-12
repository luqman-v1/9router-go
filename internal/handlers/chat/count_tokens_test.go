package chat

import "testing"

// These pins cover the spelling families the estimator handles. The one-pass
// unmarshal must keep every count byte-identical: three parses of the same body
// were pure overhead, not a second opinion.
func TestEstimateAnthropicTokensScoresAnthropicBodies(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "system string",
			body: `{"model":"claude","system":"You are terse.","messages":[{"role":"user","content":"hi"}]}`,
			want: 4,
		},
		{
			name: "system array",
			body: `{"model":"claude","system":[{"type":"text","text":"You are terse."},{"type":"text","text":"Be precise."}],"messages":[{"role":"user","content":[{"type":"text","text":"hello"},{"type":"image","source":{"type":"base64","data":"AAAA"}}]}]}`,
			want: 22,
		},
		{
			name: "anthropic tool result history",
			body: `{"model":"claude","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"output"},{"type":"text","text":"answer"}]}]}`,
			want: 3,
		},
		{
			name: "system and tools",
			body: `{"model":"claude","system":[{"type":"text","text":"sys"}],"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"get_weather","description":"weather"}]}`,
			want: 13,
		},
		{
			name: "no countable fields falls back to body length",
			body: `{"model":"claude","messages":[]}`,
			want: 8,
		},
		{
			name: "invalid json is zero",
			body: `{"model":"claude",`,
			want: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := estimateAnthropicTokens([]byte(tt.body)); got != tt.want {
				t.Errorf("estimateAnthropicTokens() = %d, want %d", got, tt.want)
			}
		})
	}
}
