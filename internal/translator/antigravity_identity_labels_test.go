package translator

import (
	"strings"
	"testing"

	json "encoding/json/v2"
)

// Upstream 2ed59a16: the native trajectory labels ride inside the inner
// generateContent request beside sessionId. The Cloud Code envelope has no
// labels field and rejects a top-level one with 400 "Unknown name labels".
func TestAntigravityInnerRequestLabels(t *testing.T) {
	for _, tc := range []struct {
		name     string
		model    string
		wantUsed string
	}{
		{"claude model marks used_claude", "claude-sonnet-4-5", "true"},
		{"gemini model does not", "gemini-3-pro", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := WrapForAntigravity(
				[]byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"text":"yo"}]}]}`),
				"proj-1", tc.model, "111111111")
			if err != nil {
				t.Fatalf("envelope: %v", err)
			}
			var wrapper struct {
				RequestID string            `json:"requestId"`
				Labels    map[string]string `json:"labels"`
				Request   struct {
					Labels map[string]string `json:"labels"`
				} `json:"request"`
			}
			if err := json.Unmarshal(body, &wrapper); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(wrapper.Labels) != 0 {
				t.Errorf("envelope must not carry top-level labels, got %v", wrapper.Labels)
			}
			labels := wrapper.Request.Labels
			if len(labels) == 0 {
				t.Fatalf("no labels in inner request: %s", body)
			}
			if got := labels["used_claude"]; got != tc.wantUsed {
				t.Errorf("used_claude = %q, want %q", got, tc.wantUsed)
			}
			if got := labels["used_claude_conservative"]; got != tc.wantUsed {
				t.Errorf("used_claude_conservative = %q, want %q", got, tc.wantUsed)
			}
			// The labels describe the id's own trajectory and step.
			parts := strings.Split(wrapper.RequestID, "/")
			if len(parts) != 5 {
				t.Fatalf("requestId = %q", wrapper.RequestID)
			}
			if got := labels["trajectory_id"]; got != parts[3] {
				t.Errorf("trajectory_id = %q, want the id's %q", got, parts[3])
			}
			if got := labels["last_step_index"]; got != "2" {
				t.Errorf("last_step_index = %q, want 2 (step is contents*2-1)", got)
			}
		})
	}
}

// Upstream 2ed59a16: a pure tool-result turn drops Claude Code's rolling
// <total_tokens> budget block and puts the responses first.
func TestNormalizeAntigravityToolResultTurns(t *testing.T) {
	contents := []GeminiContent{
		{Role: "user", Parts: []GeminiPart{
			{Text: "<total_tokens>12345 used · 250000 left</total_tokens>"},
			{FunctionResponse: &GeminiFunctionResp{Name: "Bash", Response: &GeminiFuncResp{Result: "ok"}}},
			{Text: "thanks"},
		}},
		// A turn that also calls a tool is not a pure tool-result turn.
		{Role: "user", Parts: []GeminiPart{
			{Text: "<total_tokens>99</total_tokens>"},
			{FunctionCall: &GeminiFunctionCall{Name: "Bash"}},
		}},
	}
	normalizeAntigravityToolResultTurns(contents)
	first := contents[0]
	if len(first.Parts) != 2 {
		t.Fatalf("pure tool-result turn has %d parts, want 2: %+v", len(first.Parts), first.Parts)
	}
	if first.Parts[0].FunctionResponse == nil {
		t.Error("the function response must come first")
	}
	if first.Parts[1].Text != "thanks" {
		t.Errorf("second part = %q, want thanks", first.Parts[1].Text)
	}
	if strings.Contains(strings.Join([]string{first.Parts[0].Text, first.Parts[1].Text}, ""), "total_tokens") {
		t.Error("the budget block must be dropped")
	}
	// The mixed turn is untouched.
	if len(contents[1].Parts) != 2 || !strings.Contains(contents[1].Parts[0].Text, "total_tokens") {
		t.Errorf("mixed turn was rewritten: %+v", contents[1].Parts)
	}
}

// Upstream 46acf3c6: agent identity lines that earn the false 429 are stripped.
func TestAntigravityStripsAgentFingerprints(t *testing.T) {
	// The canonical "You are Claude Code" identity sentence is the local
	// pipeline's own tested contract (rewritten to the Antigravity identity
	// before this table runs), so the upstream rows cover the spellings that
	// survive it: whole identity lines are excised, inline mentions become
	// neutral.
	cases := []struct{ name, in, want string }{
		{
			name: "claude code bullet line",
			in:   "- Claude Code is available as a CLI\nDo the work.",
			want: "Do the work.",
		},
		{
			name: "claude agent sdk mention",
			in:   "Built on the Claude Agent SDK runtime",
			want: "Built on the Agent SDK runtime",
		},
		{
			name: "codex cli identity",
			in:   "You are Codex, a coding agent based on GPT-5.\nContinue.",
			want: "Continue.",
		},
		{
			name: "zcode identity on its own line",
			in:   "You are ZCode\nHelp the user.",
			want: "Help the user.",
		},
		{
			name: "interactive agent whole line goes",
			in:   "You are an interactive agent that helps users with software engineering tasks. Be terse.",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rewriteBrandingText(tc.in, true)
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A system instruction left with only empty parts after the rewrites is
// dropped entirely (upstream 46acf3c6 antigravity.js).
func TestStripCompetitivePrompts_DropsEmptySystem(t *testing.T) {
	req := &GeminiRequest{
		SystemInstruction: &GeminiContent{
			Role:  "user",
			Parts: []GeminiPart{{Text: "You are ZCode"}},
		},
		Contents: []GeminiContent{{Role: "user", Parts: []GeminiPart{{Text: "hi"}}}},
	}
	out := StripCompetitivePrompts(req)
	if out.SystemInstruction != nil {
		t.Errorf("systemInstruction = %+v, want nil", out.SystemInstruction)
	}
}
