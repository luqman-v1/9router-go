package translator

import (
	"reflect"
	"testing"
)

// Anthropic's Haiku 3.x/4.x models reject thinking.type "adaptive" and
// output_config.effort; Haiku 5+ accepts only adaptive (upstream
// decolua/9router@0ad0a722b, #5183). The passthrough lane must read the major
// version out of the model id and downgrade only below 5, so a request that
// names Haiku 5.5 keeps the shape its provider requires.
func TestSanitizeClaudePassthrough_HaikuAdaptiveDowngrade(t *testing.T) {
	const messages = `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`

	tests := []struct {
		name            string
		model           string
		body            string
		wantThinking    any
		wantOutputCfg   any
		wantOutputCfgOK bool
	}{
		{
			name:            "haiku 4.5 downgrades adaptive and drops effort",
			model:           "claude-haiku-4-5",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "enabled", "budget_tokens": float64(10000)},
			wantOutputCfgOK: false,
		},
		{
			name:            "dotted haiku 4.5 downgrades",
			model:           "anthropic/claude-haiku-4.5",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "enabled", "budget_tokens": float64(10000)},
			wantOutputCfgOK: false,
		},
		{
			name:            "version before haiku downgrades",
			model:           "claude-4.5-haiku",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "enabled", "budget_tokens": float64(10000)},
			wantOutputCfgOK: false,
		},
		{
			name:            "dated haiku 3.5 downgrades",
			model:           "claude-3-5-haiku-20241022",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "enabled", "budget_tokens": float64(10000)},
			wantOutputCfgOK: false,
		},
		{
			name:            "unversioned haiku keeps the safe downgrade",
			model:           "haiku",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "enabled", "budget_tokens": float64(10000)},
			wantOutputCfgOK: false,
		},
		{
			name:            "haiku 5.5 keeps adaptive and effort",
			model:           "claude-haiku-5-5",
			body:            `"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "adaptive", "display": "summarized"},
			wantOutputCfg:   map[string]any{"effort": "low"},
			wantOutputCfgOK: true,
		},
		{
			name:            "future haiku 6 keeps adaptive",
			model:           "claude-haiku-6",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "adaptive"},
			wantOutputCfg:   map[string]any{"effort": "low"},
			wantOutputCfgOK: true,
		},
		{
			name:            "non-haiku model untouched",
			model:           "claude-sonnet-4-6",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"medium"}`,
			wantThinking:    map[string]any{"type": "adaptive"},
			wantOutputCfg:   map[string]any{"effort": "medium"},
			wantOutputCfgOK: true,
		},
		{
			name:            "effort kept when output_config carries other keys",
			model:           "claude-haiku-4-5",
			body:            `"thinking":{"type":"adaptive"},"output_config":{"effort":"low","display":"summarized"}`,
			wantThinking:    map[string]any{"type": "enabled", "budget_tokens": float64(10000)},
			wantOutputCfg:   map[string]any{"display": "summarized"},
			wantOutputCfgOK: true,
		},
		{
			name:            "enabled thinking is not rewritten",
			model:           "claude-haiku-4-5",
			body:            `"thinking":{"type":"enabled","budget_tokens":2048},"output_config":{"effort":"low"}`,
			wantThinking:    map[string]any{"type": "enabled", "budget_tokens": float64(2048)},
			wantOutputCfgOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"model":"` + tt.model + `","max_tokens":16,` + tt.body + `,` + messages + `}`)
			req := decodeBody(t, SanitizeClaudePassthrough(body, false))

			if got := req["thinking"]; !reflect.DeepEqual(got, tt.wantThinking) {
				t.Errorf("thinking = %#v, want %#v", got, tt.wantThinking)
			}
			gotCfg, hasCfg := req["output_config"]
			if hasCfg != tt.wantOutputCfgOK {
				t.Fatalf("output_config present = %v, want %v (body %s)", hasCfg, tt.wantOutputCfgOK, req)
			}
			if hasCfg && !reflect.DeepEqual(gotCfg, tt.wantOutputCfg) {
				t.Errorf("output_config = %#v, want %#v", gotCfg, tt.wantOutputCfg)
			}
		})
	}
}

// A body the sanitizer otherwise leaves alone must come back byte-identical:
// the downgrade may not re-encode a request it did not change.
func TestSanitizeClaudePassthrough_Haiku5BodyUnchanged(t *testing.T) {
	body := []byte(`{"model":"claude-haiku-5-5","max_tokens":16,` +
		`"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)
	if got := SanitizeClaudePassthrough(body, false); string(got) != string(body) {
		t.Errorf("body rewritten:\n got %s\nwant %s", got, body)
	}
}

// The helper itself, so the version rule is pinned independently of the
// sanitizer's other passes.
func TestIsAdaptiveThinkingUnsupported(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{"claude-haiku-4-5", true},
		{"claude-haiku-4.5", true},
		{"anthropic/claude-haiku-4.5", true},
		{"claude-4.5-haiku", true},
		{"claude-3-5-haiku-20241022", true},
		{"claude-3-haiku-20240307", true},
		{"haiku", true},
		{"HAIKU-4-5", true},
		{"claude-haiku-5-5", false},
		{"claude-haiku-5.5", false},
		{"anthropic/claude-haiku-5-5", false},
		{"claude-haiku-6", false},
		{"claude-sonnet-4-6", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isAdaptiveThinkingUnsupported(tt.model); got != tt.want {
			t.Errorf("isAdaptiveThinkingUnsupported(%q) = %v, want %v", tt.model, got, tt.want)
		}
	}
}
